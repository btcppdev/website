package getters

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"context"
	"errors"
	"github.com/google/uuid"
	"testing"
	"time"
)

func openSeasonTestCatalog(t *testing.T, app *config.AppContext) {
	t.Helper()
	old, e := LoadSeasonCatalog(app)
	if e != nil {
		t.Fatal(e)
	}
	c := seasonpass.DefaultCatalog()
	c.Paused = false
	if e = SaveSeasonCatalog(app, "", old.Revision, c, true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		cur, e := LoadSeasonCatalog(app)
		if e == nil {
			_ = SaveSeasonCatalog(app, "", cur.Revision, old.Published, true)
			cur, _ = LoadSeasonCatalog(app)
			_ = SaveSeasonCatalog(app, "", cur.Revision, old.Draft, false)
		}
	})
}
func TestSeasonCatalogSnapshotLifecycle(t *testing.T) {
	app := databaseSmokeContext(t)
	openSeasonTestCatalog(t, app)
	ctx := context.Background()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	buyer, e := CreateSpeaker(app, SpeakerInput{Name: "Catalog buyer", Email: uuid.NewString() + "@example.test"})
	must(e)
	_, e = app.DB.Exec(ctx, `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, buyer)
	must(e)
	purchase, e := CreateSeasonPassPurchase(app, buyer, uuid.NewString(), "patron", "stripe", seasonpass.TermsVersion)
	must(e)
	attempt, e := BeginServicePayment(app, buyer, purchase.OrderID)
	must(e)
	ref := "cs_catalog_" + uuid.NewString()
	must(BindServicePayment(app, attempt.ID, "stripe", ref))
	order, e := ServiceOrderForPerson(ctx, app, buyer, purchase.PublicID)
	must(e)
	c, e := LoadSeasonCatalog(app)
	must(e)
	draft := c.Draft
	draft.Offers[2].Name = "Updated Patron"
	draft.Offers[2].PriceCents = 359900
	draft.Offers[2].Tickets = 4
	draft.Offers[2].GuestTickets = 4
	draft.Offers[2].VIP = false
	draft.Offers[2].Alerts = false
	draft.Offers[2].Insider = false
	must(SaveSeasonCatalog(app, "", c.Revision, draft, false))
	if e = SaveSeasonCatalog(app, "", c.Revision, draft, true); !errors.Is(e, ErrSeasonCatalogConflict) {
		t.Fatal("stale draft accepted", e)
	}
	c, e = LoadSeasonCatalog(app)
	must(e)
	if c.Published.Offers[2].Name != "Patron" {
		t.Fatal("draft leaked publicly")
	}
	must(SaveSeasonCatalog(app, "", c.Revision, draft, true))
	other, e := CreateSpeaker(app, SpeakerInput{Name: "New catalog buyer", Email: uuid.NewString() + "@example.test"})
	must(e)
	_, e = app.DB.Exec(ctx, `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, other)
	must(e)
	fresh, e := CreateSeasonPassPurchase(app, other, uuid.NewString(), "patron", "opennode", seasonpass.TermsVersion)
	must(e)
	freshOrder, e := ServiceOrderForPerson(ctx, app, other, fresh.PublicID)
	must(e)
	if freshOrder.TotalCents != 359900 {
		t.Fatal("new purchase did not use new price")
	}
	c, e = LoadSeasonCatalog(app)
	must(e)
	draft.Paused = true
	must(SaveSeasonCatalog(app, "", c.Revision, draft, true))
	if _, e = BeginServicePayment(app, other, fresh.OrderID); e == nil {
		t.Fatal("paused catalog started a payment")
	}
	if _, e = CreateSeasonPassPurchase(app, other, uuid.NewString(), "seasonal", "stripe", seasonpass.TermsVersion); e == nil {
		t.Fatal("paused catalog created new checkout")
	}
	// An already-issued provider payment settles to its original immutable contract.
	must(RecordServicePayment(app, VerifiedServicePayment{AttemptID: attempt.ID, Provider: "stripe", Reference: ref, EventID: "evt_catalog_" + uuid.NewString(), Currency: "USD", TotalCents: order.TotalCents, PaidAt: time.Now().UTC().Truncate(time.Second)}))
	must(FulfillSeasonPassPurchase(app, purchase.OrderID))
	must(FulfillSeasonPassPurchase(app, purchase.OrderID))
	pass, e := PersonSeasonPass(app, buyer)
	must(e)
	original, _ := seasonpass.Lookup("patron")
	if pass.Plan != original || pass.Remaining != 5 {
		t.Fatal("existing buyer contract changed", pass)
	}
	ok, e := HasSeasonBenefit(app, buyer, "vip-dinner", time.Now())
	must(e)
	if !ok {
		t.Fatal("existing VIP benefit removed")
	}
	access, e := ActiveServiceEntitlements(app, buyer, time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC))
	must(e)
	if len(access) != 1 || access[0].ProductCode != "alerts.projects-50.annual" {
		t.Fatal("existing alerts benefit removed", access)
	}
	// Hiding a single tier blocks direct purchase, without pausing other tiers.
	c, e = LoadSeasonCatalog(app)
	must(e)
	draft.Paused = false
	draft.Offers[0].Visible = false
	must(SaveSeasonCatalog(app, "", c.Revision, draft, true))
	if _, e = CreateSeasonPassPurchase(app, other, uuid.NewString(), "seasonal", "opennode", seasonpass.TermsVersion); e == nil {
		t.Fatal("hidden tier accepted")
	}
	if !SeasonPassSalesAvailable(app) {
		t.Fatal("other visible tiers unexpectedly paused")
	}
}
