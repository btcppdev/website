package getters

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"btcpp-web/internal/alertsstripe"
	"btcpp-web/internal/servicebilling"
	"btcpp-web/internal/servicestripe"
	"github.com/google/uuid"
)

func TestAccountPaymentMethodsOwnershipPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	ctx := context.Background()
	person, other := customerPerson(t, app), customerPerson(t, app)
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	customer := "cus_" + person
	b := alertsstripe.Binding{IntentID: uuid.NewString(), PersonID: person, SubscriptionID: "sub_" + person, CustomerID: customer, PriceID: "price_test", ProductID: "prod_test", PaidSlots: 3}
	raw, _ := json.Marshal(b)
	exec(`INSERT INTO service_stripe_checkouts(id,person_id,request_key,product_code,intent,stripe_session_id)
 VALUES($1,$2,$3,$4,'{}',$5)`, b.IntentID, person, b.IntentID, b.Product(), "cs_"+b.IntentID)
	exec(`INSERT INTO service_stripe_subscriptions(checkout_id,subscription_id,binding) VALUES($1,$2,$3)`, b.IntentID, b.SubscriptionID, raw)
	// No profile row yet. Current Alerts bindings use PaidSlots instead of Quantity.
	a, err := paymentAccount(ctx, tx, person, false)
	if err != nil || a.ID != customer || len(a.Bindings) != 1 || a.Bindings[0].Quantity != 3 || a.Bindings[0].TaxCode != servicebilling.AlertsStripeTaxCode {
		t.Fatal(a, err)
	}
	if live, err := paymentAccount(ctx, tx, person, true); err != nil || live.ID != "" || len(live.Bindings) != 0 {
		t.Fatal("cross-mode association", live, err)
	}
	in := servicestripe.Binding{PersonID: person, IntentID: uuid.NewString(), SubscriptionID: "sub_" + uuid.NewString(), CustomerID: customer, ProductCode: servicebilling.InsiderAnnualProduct, Quantity: 1}
	raw, _ = json.Marshal(in)
	exec(`INSERT INTO service_stripe_checkouts(id,person_id,request_key,product_code,intent,stripe_session_id)
 VALUES($1,$2,$3,$4,'{}',$5)`, in.IntentID, person, in.IntentID, in.ProductCode, "cs_"+in.IntentID)
	exec(`INSERT INTO service_stripe_subscriptions(checkout_id,subscription_id,binding) VALUES($1,$2,$3)`, in.IntentID, in.SubscriptionID, raw)
	if a, err = paymentAccount(ctx, tx, person, false); err != nil || len(a.Bindings) != 2 || a.Bindings[1] != in {
		t.Fatal("shared profile", a, err)
	}
	exec(`INSERT INTO service_stripe_customers(person_id,live,customer_id) VALUES($1,false,$2)`, other, customer)
	for _, id := range []string{person, other} {
		if _, err = paymentAccount(ctx, tx, id, false); !errors.Is(err, ErrStripeCustomerReview) {
			t.Fatal("conflicting historical ownership", err)
		}
	}
}
