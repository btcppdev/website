package getters

import (
	"context"
	"errors"
	"testing"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
)

func accountingCode(t *testing.T, app *config.AppContext) (string, string, string) {
	t.Helper()
	c := context.Background()
	ref, code := uuid.NewString(), "affiliate-"+uuid.NewString()
	email := code + "@example.test"
	if _, err := app.DB.Exec(c, `INSERT INTO discounts(id,code_name,discount_expr,affiliate_email) VALUES($1,$2,'%10',$3)`, ref, code, email); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		app.DB.Exec(c, `DELETE FROM affiliate_usages WHERE code_name_snapshot=$1`, code)
		app.DB.Exec(c, `DELETE FROM ticket_discount_quotes WHERE discount_ref=$1`, ref)
		app.DB.Exec(c, `DELETE FROM discounts WHERE id=$1`, ref)
	})
	return ref, code, email
}

func TestAffiliateAtomicTicketSettlement(t *testing.T) {
	for _, provider := range []string{"opennode", "stripe"} {
		t.Run(provider, func(t *testing.T) {
			app, conf, _ := evergreenFixture(t)
			c := context.Background()
			ref, code, email := accountingCode(t, app)
			early, student, support := ticketNamed(t, conf, "Early"), ticketNamed(t, conf, "Student"), ticketNamed(t, conf, "Supporter")
			lines := []types.TicketCartLine{
				{Ticket: early, TicketID: early.ID, Title: "Early", Quantity: 2, OriginalCents: 20000, BaseCents: 18000, UnitCents: 18000, Currency: "EUR", DiscountRef: ref},
				{Ticket: support, TicketID: support.ID, Title: "Supporter", Quantity: 1, OriginalCents: 50000, BaseCents: 45000, UnitCents: 45000, Currency: "EUR", DiscountRef: ref},
				{Ticket: student, TicketID: student.ID, Title: "Student", Quantity: 1, OriginalCents: 5000, BaseCents: 5000, UnitCents: 5000, Currency: "EUR"},
			}
			total := int64(86000)
			if provider == "stripe" {
				for i := range lines {
					lines[i].UnitCents = lines[i].BaseCents * 11 / 10
				}
				total = 94600
			}
			buyer := "buyer@example.test"
			reserve := func(rate float64) (string, error) {
				return reserveTicketCartAtRate(app, conf, early, 4, buyer, provider, lines, rate)
			}
			if _, err := reserve(0); !errors.Is(err, errTicketRateRequired) {
				t.Fatalf("missing FX: %v", err)
			}
			if inventory, err := TicketInventory(app, conf.Ref); err != nil || inventory.Held != 0 {
				t.Fatal("unpriced checkout held seats", inventory, err)
			}
			reservation, err := reserve(80000)
			if err != nil {
				t.Fatal(err)
			}
			payment := uuid.NewString()
			t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM registrations WHERE checkout_id=$1`, payment) })
			entry := func() *types.Entry {
				return &types.Entry{ID: payment, ConfRef: conf.Ref, ReservationID: reservation, Email: buyer, Currency: "eur", Total: total, Created: time.Now(), Items: make([]types.Item, 4)}
			}
			// A later owner/code edit must not redirect this sale.
			if _, err = app.DB.Exec(c, `UPDATE discounts SET affiliate_email='other@example.test', code_name=code_name||'-edited' WHERE id=$1`, ref); err != nil {
				t.Fatal(err)
			}
			// Force the unique ledger insertion to fail after the counter change.
			if _, err = app.DB.Exec(c, `INSERT INTO affiliate_usages(ticket_discount_quote_id,code_name_snapshot,affiliate_email)
                SELECT id,code_name_snapshot,affiliate_email FROM ticket_discount_quotes WHERE reservation_id=$1`, reservation); err != nil {
				t.Fatal(err)
			}
			if err = AddTickets(app, entry(), provider); err == nil {
				t.Fatal("issued tickets without a fresh ledger entry")
			}
			var clean bool
			if err = app.DB.QueryRow(c, `SELECT r.status='pending' AND q.checkout_id IS NULL AND d.uses_count=0
                AND NOT EXISTS(SELECT 1 FROM registrations WHERE checkout_id=$2)
                FROM ticket_reservations r JOIN ticket_discount_quotes q ON q.reservation_id=r.id
                JOIN discounts d ON d.id=q.discount_ref WHERE r.id=$1`, reservation, payment).Scan(&clean); err != nil || !clean {
				t.Fatal("partial accounting persisted", err)
			}
			if _, err = app.DB.Exec(c, `DELETE FROM affiliate_usages WHERE code_name_snapshot=$1`, code); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 6)
			for i := 0; i < cap(results); i++ {
				go func() { results <- AddTickets(app, entry(), provider) }()
			}
			for i := 0; i < cap(results); i++ {
				if err = <-results; err != nil {
					t.Fatal(err)
				}
			}
			replay := entry()
			if err = AddTickets(app, replay, provider); err != nil || !replay.AlreadyFulfilled {
				t.Fatal("replay", err)
			}
			var ok bool
			if err = app.DB.QueryRow(c, `SELECT d.uses_count=3 AND q.tickets_count=3 AND q.original_cents=90000
                AND q.discounted_cents=81000 AND q.btc_price=80000 AND q.rate_source='coingecko_checkout'
                AND q.earned_cents=9000 AND u.tickets_count=3 AND u.earned_sats=112500 AND u.saved_sats=112500
                AND u.affiliate_email=$2 AND u.code_name_snapshot=$3 AND u.conference_id=$4
                AND (SELECT count(*) FROM registrations WHERE checkout_id=$1)=4
                AND (SELECT count(*) FROM affiliate_usages WHERE discount_id=d.id)=1
                FROM ticket_discount_quotes q JOIN affiliate_usages u ON u.ticket_discount_quote_id=q.id
                JOIN discounts d ON d.id=q.discount_ref WHERE q.checkout_id=$1`, payment, email, code, conf.Ref).Scan(&ok); err != nil || !ok {
				t.Fatal("incorrect split or attribution", err)
			}
		})
	}
}

func TestAffiliateLegacyPaymentReplay(t *testing.T) {
	app := databaseSmokeContext(t)
	conf, _ := insertSmokeConference(t, app)
	c := context.Background()
	ref, _, email := accountingCode(t, app)
	payment := uuid.NewString()
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM registrations WHERE checkout_id=$1`, payment) })
	entry := &types.Entry{ID: payment, ConfRef: conf, Email: "buyer@example.test", DiscountRef: ref, Currency: "EUR", Total: 28300,
		Created: time.Now(), Items: []types.Item{{BaseCents: 28300, Total: 28300}}}
	if err := addTicketsAtRate(app, entry, "opennode", 61404); err == nil {
		t.Fatal("invalid pricing accepted")
	}
	entry.Items[0].OriginalCents = 31500
	if err := addTicketsAtRate(app, entry, "opennode", 61404); err != nil {
		t.Fatal(err)
	}
	if err := AddTickets(app, entry, "opennode"); err != nil || !entry.AlreadyFulfilled {
		t.Fatal("legacy replay", err)
	}
	var ok bool
	if err := app.DB.QueryRow(c, `SELECT d.uses_count=1 AND u.affiliate_email=$2 AND q.saved_cents=3200 AND q.earned_cents=3100
        AND q.rate_source='coingecko_legacy_callback' AND u.saved_sats+u.earned_sats=round(6300000000::numeric/61404)
        FROM ticket_discount_quotes q JOIN affiliate_usages u ON u.ticket_discount_quote_id=q.id
        JOIN discounts d ON d.id=q.discount_ref WHERE q.checkout_id=$1`, payment, email).Scan(&ok); err != nil || !ok {
		t.Fatal("legacy accounting", err)
	}
}

func TestAffiliateDeletedCodeKeepsBuyerSavings(t *testing.T) {
	app, conf, _ := evergreenFixture(t)
	c := context.Background()
	ref, code, email := accountingCode(t, app)
	early := ticketNamed(t, conf, "Early")
	buyer := "buyer@example.test"
	if _, err := app.DB.Exec(c, `UPDATE discounts SET discount_expr='%20' WHERE id=$1`, ref); err != nil {
		t.Fatal(err)
	}
	lines := []types.TicketCartLine{{Ticket: early, TicketID: early.ID, Title: "Early", Quantity: 1, OriginalCents: 20000, BaseCents: 16000, UnitCents: 16000, Currency: "EUR", DiscountRef: ref}}
	reservation, err := reserveTicketCartAtRate(app, conf, early, 1, buyer, "opennode", lines, 80000)
	if err != nil {
		t.Fatal(err)
	}
	if err = DeleteAffiliateCode(app, ref); err != nil {
		t.Fatal(err)
	}
	payment := uuid.NewString()
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM registrations WHERE checkout_id=$1`, payment) })
	entry := &types.Entry{ID: payment, ConfRef: conf.Ref, Email: buyer, ReservationID: reservation, Total: 16000, Currency: "EUR", Created: time.Now(), Items: make([]types.Item, 1)}
	if err = AddTickets(app, entry, "opennode"); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err = app.DB.QueryRow(c, `SELECT u.discount_id IS NULL AND u.affiliate_email=$2 AND u.code_name_snapshot=$3
		AND u.tickets_count=1 AND u.earned_sats=0 AND u.saved_sats=50000 AND q.discount_ref=$4
		FROM ticket_discount_quotes q JOIN affiliate_usages u ON u.ticket_discount_quote_id=q.id
		WHERE q.checkout_id=$1`, payment, email, code, ref).Scan(&ok); err != nil || !ok {
		t.Fatal("deleted discount lost its snapshot", err)
	}
}
