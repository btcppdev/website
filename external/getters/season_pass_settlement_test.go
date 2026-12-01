package getters

import (
	"btcpp-web/internal/seasonpass"
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSeasonOpenNodeSettlement(t *testing.T) {
	app := databaseSmokeContext(t)
	openSeasonTestCatalog(t, app)
	ctx := context.Background()
	person, err := CreateSpeaker(app, SpeakerInput{Name: "Bitcoin pass buyer", Email: "season-bitcoin-" + uuid.NewString() + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.DB.Exec(ctx, `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, person); err != nil {
		t.Fatal(err)
	}
	purchase, err := CreateSeasonPassPurchase(app, person, uuid.NewString(), "seasonal", "opennode", seasonpass.TermsVersion)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := BeginServicePayment(app, person, purchase.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	charge := uuid.NewString()
	status := "processing"
	amount := json.Number("1199.00")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v2/charge/"+charge || r.Header.Get("Authorization") != "local-pass-key" {
			t.Error("charge lookup contract")
		}
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": charge, "order_id": attempt.ID, "status": status, "currency": "USD", "source_fiat_value": amount, "price": 1200000, "fee": 0, "missing_amt": 0, "overpaid_by": 0}})
	}))
	defer server.Close()
	app.Env.OpenNode.Endpoint = server.URL + "/v1"
	app.Env.OpenNode.Key = "local-pass-key"
	if paid, err := reconcileOpenNodeServiceCharge(ctx, app, charge, server.Client()); err != nil || paid {
		t.Fatal("processing charge fulfilled", paid, err)
	}
	if p, err := PersonSeasonPass(app, person); err != nil || p != nil {
		t.Fatal("premature pass", err)
	}
	status = "paid"
	amount = "1198.99"
	if _, err = reconcileOpenNodeServiceCharge(ctx, app, charge, server.Client()); err == nil {
		t.Fatal("incorrect amount accepted")
	}
	amount = "1199.00"
	for i := 0; i < 2; i++ {
		if paid, err := reconcileOpenNodeServiceCharge(ctx, app, charge, server.Client()); err != nil || !paid {
			t.Fatal("paid charge", paid, err)
		}
	}
	credits, err := PersonSeasonTickets(app, person)
	if err != nil || len(credits) != 3 {
		t.Fatal("duplicate Bitcoin fulfillment", credits, err)
	}
	// Automatic merch discounts are checked independently of client-submitted totals.
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	items := []ShopOrderItemInput{{ProductID: uuid.NewString(), UnitPriceCents: 2500, Quantity: 2, DiscountAmountCents: 500, LineTotalCents: 4500}}
	if err = reserveSeasonMerchDiscount(ctx, tx, person, items, 500); err != nil {
		t.Fatal("merch discount", err)
	}
	items[0].DiscountAmountCents = 600
	if err = reserveSeasonMerchDiscount(ctx, tx, person, items, 600); err == nil {
		t.Fatal("altered merch discount")
	}
	if err = reserveSeasonMerchDiscount(ctx, tx, uuid.NewString(), items, 500); err == nil {
		t.Fatal("foreign merch discount")
	}
	tx.Rollback(ctx)
	// An authenticated provider expiry frees an upgrade checkout for a new attempt.
	purchase, err = CreateSeasonPassPurchase(app, person, uuid.NewString(), "all-season", "opennode", seasonpass.TermsVersion)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err = BeginServicePayment(app, person, purchase.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	charge = uuid.NewString()
	status = "expired"
	amount = "600.00"
	if _, err = reconcileOpenNodeServiceCharge(ctx, app, charge, server.Client()); err != nil {
		t.Fatal("expired charge", err)
	}
	if _, err = CreateSeasonPassPurchase(app, person, uuid.NewString(), "all-season", "opennode", seasonpass.TermsVersion); err != nil {
		t.Fatal("expired checkout retry", err)
	}
	_, end := seasonpass.Period()
	if !end.Equal(time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("fixed term changed")
	}
}
