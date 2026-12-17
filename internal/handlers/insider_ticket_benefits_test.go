package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
)

func paidTicketMember(t *testing.T, app *config.AppContext, person, product, provider string, recurring bool) (string, *getters.ServicePurchase) {
	t.Helper()
	ctx := context.Background()
	if person == "" {
		person = uuid.NewString()
		if _, err := app.DB.Exec(ctx, `INSERT INTO people(id,name) VALUES($1,'Benefit test member')`, person); err != nil {
			t.Fatal(err)
		}
		if _, err := app.DB.Exec(ctx, `INSERT INTO person_emails(person_id,email,is_primary,verified_at) VALUES($1,$2,true,now())`, person, person+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	if recurring {
		start = time.Now().UTC().Truncate(time.Microsecond)
	}
	end := start.AddDate(1, 0, 0)
	amount := int64(21000)
	if product == "insider.membership.monthly" {
		amount = 2100
		end = start.AddDate(0, 1, 0)
	}
	q := getters.ServiceQuote{ProductCode: product, Name: "Insider membership", Provider: provider, Quantity: 1, UnitCents: amount, TotalCents: amount, ExpiresAt: time.Now().Add(time.Hour), PeriodStart: &start, PeriodEnd: &end, RecurringInvoice: recurring, Fulfillment: json.RawMessage(`{}`)}
	p, err := getters.CreateServicePurchase(app, person, uuid.NewString(), q)
	if err != nil {
		t.Fatal(err)
	}
	a, err := getters.BeginServicePayment(app, person, p.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	ref := "benefit-" + uuid.NewString()
	if err = getters.BindServicePayment(app, a.ID, provider, ref); err != nil {
		t.Fatal(err)
	}
	if err = getters.IssueInsiderTicketBenefit(app, a.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = app.DB.QueryRow(ctx, `SELECT count(*) FROM insider_ticket_benefits WHERE purchase_id=$1`, p.PurchaseID).Scan(&n); err != nil || n != 0 {
		t.Fatal("unpaid benefit issued", err, n)
	}
	if err = getters.RecordServicePayment(app, getters.VerifiedServicePayment{AttemptID: a.ID, Provider: provider, Reference: ref, EventID: uuid.NewString(), Currency: "USD", TotalCents: amount, PaidAt: time.Now().UTC().Truncate(time.Microsecond)}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = getters.IssueInsiderTicketBenefit(app, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	return person, p
}

func TestInsiderTicketBenefitPostgres(t *testing.T) {
	app := wizardTestApp(t)
	ctx := context.Background()
	app.Env.InsiderServiceToken = "benefit-test"
	member, purchase := paidTicketMember(t, app, "", "insider.membership.annual", "stripe", false)
	b, err := getters.InsiderTicketBenefitForPerson(app, member)
	if err != nil || b.Status != "available" || b.Code == "" {
		t.Fatal(b, err)
	}
	initialCode := b.Code
	var confID string
	if err = app.DB.QueryRow(ctx, `INSERT INTO conferences(tag,active,publication_status,description,date_desc,start_date,end_date,timezone,location,venue) VALUES($1,true,'published','Benefit event','Next year',now()+interval '30 days',now()+interval '32 days','UTC','Test','Test') RETURNING id::text`, "benefit-"+uuid.NewString()).Scan(&confID); err != nil {
		t.Fatal(err)
	}
	var ticketID string
	if err = app.DB.QueryRow(ctx, `INSERT INTO conference_tickets(conference_id,ticket_key,tier,btc_price,usd_price,base_price,max_count,currency,card_surcharge_bps,ticket_kind,sales_end_at) VALUES($1,'standard','Standard',399,399,399,100,'USD',500,'genpop',now()+interval '60 days') RETURNING id::text`, confID).Scan(&ticketID); err != nil {
		t.Fatal(err)
	}
	conf, err := getters.GetConfByRef(app, confID)
	if err != nil {
		t.Fatal(err)
	}
	var ticket *types.ConfTicket
	for _, candidate := range conf.Tickets {
		if candidate.ID == ticketID {
			ticket = candidate
		}
	}
	if ticket == nil {
		t.Fatal("missing test ticket")
	}
	buyer := getters.InsiderDiscountBuyer{PersonID: member, StandardTicket: true}
	if _, _, err = getters.CalcDiscount(app, confID, b.Code, 399, 1, buyer); err != nil {
		t.Fatal(err)
	}
	for _, wrong := range []getters.InsiderDiscountBuyer{{}, {PersonID: uuid.NewString(), StandardTicket: true}, {PersonID: member}} {
		if _, _, err = getters.CalcDiscount(app, confID, b.Code, 399, 1, wrong); err == nil {
			t.Fatal("personal code accepted for another buyer/ticket")
		}
	}
	if _, _, err = getters.CalcDiscount(app, confID, b.Code, 399, 2, buyer); err == nil {
		t.Fatal("two discounted tickets accepted")
	}
	// A two-ticket basket discounts only one and prices both providers in cents.
	page := &TixFormPage{PersonID: member, Conf: conf, Tix: ticket, TixSlug: ticketID, Discount: b.Code}
	inventory, err := getters.TicketInventory(app, confID)
	if err != nil {
		t.Fatal(err)
	}
	if err = populateTicketCart(app, page, inventory, map[string]uint{ticketID: 2}); err != nil || page.Err != "" {
		t.Fatal(err, page.Err)
	}
	if page.CartBTC != 59850 || page.CartCard != 62848 {
		t.Fatalf("cart cents btc=%d card=%d", page.CartBTC, page.CartCard)
	}
	var cardReservation string
	for _, method := range []string{"btc", "card"} {
		form := &types.TixForm{Discount: b.Code, PaymentMethod: method, Email: member + "@example.test"}
		values := url.Values{"ticket_" + ticketID: {"2"}, "CartQuote": {page.CartQuote}, "CartHMAC": {page.CartHMAC}}
		lines, err := validateTicketCart(app, conf, ticket, ticketID, values, form, member)
		if err != nil {
			t.Fatal(err)
		}
		if len(lines) != 2 || lines[0].Quantity != 1 || lines[0].DiscountRef == "" || lines[1].DiscountRef != "" {
			t.Fatal("extra ticket incorrectly discounted", lines)
		}
		reservation, err := getters.ReserveTicketCart(app, conf, lines, form.Email, "stripe")
		if err != nil {
			t.Fatal(err)
		}
		// Existing capacity reservations remain; no member-code reservation is created.
		if err = getters.ReserveSeasonDiscounts(app, reservation, "", 2); err != nil {
			t.Fatal(err)
		}
		var holds int
		if err = app.DB.QueryRow(ctx, `SELECT count(*) FROM season_discount_reservations WHERE reservation_id=$1`, reservation).Scan(&holds); err != nil || holds != 0 {
			t.Fatal("unexpected discount hold", holds, err)
		}
		if method == "card" {
			cardReservation = reservation
			continue
		}
		if err = getters.ReleaseTicketReservation(app, reservation, "stripe", ""); err != nil {
			t.Fatal(err)
		}
	}
	// Service authentication and an authenticated reader's ID scope the account API.
	for _, token := range []string{"wrong", "benefit-test"} {
		body, _ := json.Marshal(map[string]string{"person_id": member})
		r := httptest.NewRequest("POST", "/api/internal/insider/ticket-benefit", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		ReadInsiderTicketBenefit(w, r, app)
		if token == "wrong" && w.Code != 401 || token == "benefit-test" && (w.Code != 200 || !strings.Contains(w.Body.String(), initialCode)) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	// Settle through the same transaction as the provider callback and replay it.
	entry := &types.Entry{
		ID: uuid.NewString(), ReservationID: cardReservation, ConfRef: confID,
		Email: member + "@example.test", Currency: "USD", Created: time.Now(),
		Total: int64(page.CartCard), Items: make([]types.Item, 2),
	}
	for i := range 2 {
		if err = getters.AddTickets(app, entry, "stripe"); err != nil || entry.AlreadyFulfilled != (i == 1) {
			t.Fatal("settle benefit checkout", i, err)
		}
	}
	d, err := getters.FindDiscount(app, initialCode)
	if err != nil || d.UsesCount != 1 {
		t.Fatal("settlement usage", d, err)
	}
	if _, _, err = getters.CalcDiscount(app, confID, b.Code, 399, 1, buyer); err == nil {
		t.Fatal("spent code accepted")
	}
	b, err = getters.InsiderTicketBenefitForPerson(app, member)
	if err != nil || b.Status != "used" {
		t.Fatal(b, err)
	}
	// Another verified annual term creates a fresh allowance; monthly never does.
	_, renewal := paidTicketMember(t, app, member, "insider.membership.annual", "stripe", true)
	b, err = getters.InsiderTicketBenefitForPerson(app, member)
	if err != nil || b.Status != "available" || b.Code == initialCode {
		t.Fatal("renewal benefit", b, err)
	}
	renewalCode := b.Code
	if _, err = app.DB.Exec(ctx, `UPDATE shop_orders SET status='refunded' WHERE id=$1`, renewal.OrderID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = getters.CalcDiscount(app, confID, renewalCode, 399, 1, buyer); err == nil {
		t.Fatal("refunded member code accepted")
	}
	monthly, _ := paidTicketMember(t, app, "", "insider.membership.monthly", "stripe", false)
	b, err = getters.InsiderTicketBenefitForPerson(app, monthly)
	if err != nil || b.Status != "none" {
		t.Fatal("monthly benefit", b, err)
	}
	lightning, _ := paidTicketMember(t, app, "", "insider.membership.annual", "opennode", false)
	b, err = getters.InsiderTicketBenefitForPerson(app, lightning)
	if err != nil || b.Status != "available" {
		t.Fatal("Lightning annual benefit", b, err)
	}
	// Existing season-pass ownership excludes the person even with a separate annual payment.
	paidTicketMember(t, app, member, "insider.membership.annual", "stripe", false)
	b, err = getters.InsiderTicketBenefitForPerson(app, member)
	if err != nil || b.Status != "available" {
		t.Fatal(b, err)
	}
	unusedCode := b.Code
	if _, _, err = getters.CalcDiscount(app, confID, unusedCode, 399, 1, buyer); err != nil {
		t.Fatal(err)
	}
	if _, err = app.DB.Exec(ctx, `INSERT INTO season_passes(person_id,season,tier,source_order_id,plan_snapshot) VALUES($1,2027,'seasonal',$2,'{}')`, member, purchase.OrderID); err != nil {
		t.Fatal(err)
	}
	b, err = getters.InsiderTicketBenefitForPerson(app, member)
	if err != nil || b.Status != "excluded" {
		t.Fatal("season exclusion", b, err)
	}
	if _, _, err = getters.CalcDiscount(app, confID, unusedCode, 399, 1, buyer); err == nil {
		t.Fatal("season pass code accepted")
	}
	_, excludedPurchase := paidTicketMember(t, app, member, "insider.membership.annual", "stripe", false)
	var issued int
	if err = app.DB.QueryRow(ctx, `SELECT count(*) FROM insider_ticket_benefits WHERE purchase_id=$1`, excludedPurchase.PurchaseID).Scan(&issued); err != nil || issued != 0 {
		t.Fatal("season holder received new benefit", issued, err)
	}
	// An expired or erased benefit must never become an ordinary transferable code.
	b, err = getters.InsiderTicketBenefitForPerson(app, lightning)
	if err != nil {
		t.Fatal(err)
	}
	lightningCode := b.Code
	if _, err = app.DB.Exec(ctx, `UPDATE insider_ticket_benefits SET ends_at=now()-interval '1 microsecond' WHERE person_id=$1`, lightning); err != nil {
		t.Fatal(err)
	}
	if _, _, err = getters.CalcDiscount(app, confID, lightningCode, 399, 1, getters.InsiderDiscountBuyer{PersonID: lightning, StandardTicket: true}); err == nil {
		t.Fatal("expired code accepted")
	}
	if _, err = app.DB.Exec(ctx, `DELETE FROM insider_ticket_benefits WHERE person_id=$1`, lightning); err != nil {
		t.Fatal(err)
	}
	if _, _, err = getters.CalcDiscount(app, confID, lightningCode, 399, 1); err == nil {
		t.Fatal("orphaned code became public")
	}
}
