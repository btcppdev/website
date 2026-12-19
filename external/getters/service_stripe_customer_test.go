package getters

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"btcpp-web/internal/alertsstripe"
	"btcpp-web/internal/config"
	"btcpp-web/internal/servicestripe"
	"github.com/google/uuid"
	"github.com/stripe/stripe-go/v86"
)

func testStripeCustomer(p *stripe.CustomerParams) (*stripe.Customer, error) {
	return &stripe.Customer{ID: "cus_" + p.Metadata["account_id"], Metadata: p.Metadata}, nil
}

func customerPerson(t *testing.T, app *config.AppContext) string {
	t.Helper()
	person := uuid.NewString()
	ctx := context.Background()
	if _, err := app.DB.Exec(ctx, `INSERT INTO people(id,name) VALUES($1,'Stripe customer test')`, person); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := app.DB.Exec(ctx, `DELETE FROM people WHERE id=$1`, person); err != nil {
			t.Error(err)
		}
	})
	if _, err := app.DB.Exec(ctx, `INSERT INTO person_emails(person_id,email,is_primary,verified_at) VALUES($1,$2,true,now())`, person, person+"@example.test"); err != nil {
		t.Fatal(err)
	}
	return person
}

func TestSharedStripeCustomerPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	person := customerPerson(t, app)
	ctx := context.Background()
	terms := servicestripe.CheckoutIntent{ProductCode: "insider.membership.monthly", Quantity: 1, TaxCode: "txcd_test", ReturnOrigin: "https://insider.btcpp.dev", SuccessURL: "https://insider.btcpp.dev/success", CancelURL: "https://insider.btcpp.dev/cancel"}
	insider, err := ReserveServiceStripeCheckout(app, person, uuid.NewString(), terms)
	if err != nil {
		t.Fatal(err)
	}
	alerts, err := ReserveAlertsStripeCheckout(app, person, uuid.NewString(), 1, "https://btcpp.dev")
	if err != nil {
		t.Fatal(err)
	}
	var creates atomic.Int32
	customer := func(p *stripe.CustomerParams) (*stripe.Customer, error) {
		creates.Add(1)
		if stripe.StringValue(p.Email) != person+"@example.test" || p.Metadata["account_id"] != person || p.IdempotencyKey == nil {
			return nil, errors.New("customer identity")
		}
		time.Sleep(80 * time.Millisecond)
		return testStripeCustomer(p)
	}
	checkout := func(p *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		if stripe.StringValue(p.Customer) != "cus_"+person || p.CustomerEmail != nil || p.CustomerUpdate == nil || stripe.StringValue(p.CustomerUpdate.Address) != "auto" {
			return nil, errors.New("checkout customer or address mismatch")
		}
		opts := p.SavedPaymentMethodOptions
		if opts == nil || stripe.StringValue(opts.PaymentMethodSave) != "enabled" ||
			len(opts.AllowRedisplayFilters) != 1 || stripe.StringValue(opts.AllowRedisplayFilters[0]) != "always" {
			return nil, errors.New("missing card opt-in or unsafe redisplay policy")
		}
		id := "cs_" + *p.ClientReferenceID
		return &stripe.CheckoutSession{ID: id, Customer: &stripe.Customer{ID: *p.Customer}, ClientReferenceID: *p.ClientReferenceID, Metadata: p.Metadata, URL: "https://checkout.stripe.com/c/pay/" + id, Mode: "subscription", ExpiresAt: time.Now().Add(time.Hour).Unix(), Status: "open"}, nil
	}
	done := make(chan error, 2)
	go func() {
		_, e := OpenServiceStripeCheckout(ctx, app, person, insider.Intent.ID, terms.ProductCode, servicestripe.CheckoutClient{CreateCustomer: customer, Create: checkout})
		done <- e
	}()
	go func() {
		_, e := OpenAlertsStripeCheckout(ctx, app, person, alerts.Intent.ID, alertsstripe.Client{CreateCustomer: customer, Create: checkout})
		done <- e
	}()
	for i := 0; i < 2; i++ {
		if e := <-done; e != nil {
			t.Error(e)
		}
	}
	if creates.Load() != 1 {
		t.Fatalf("customer creates: %d", creates.Load())
	}
	in, err := ServiceStripeCheckoutForPerson(app, person, insider.Intent.ID, terms.ProductCode)
	if err != nil || in.Intent.Customer.ID != "cus_"+person {
		t.Fatal("insider snapshot", err)
	}
	al, err := AlertsStripeCheckoutForPerson(app, person, alerts.Intent.ID)
	if err != nil || al.Intent.Customer != in.Intent.Customer {
		t.Fatal("alerts snapshot", err)
	}
	if _, err = app.DB.Exec(ctx, `UPDATE service_stripe_checkouts SET stripe_customer_id='cus_other' WHERE id=$1`, insider.Intent.ID); err == nil {
		t.Fatal("customer snapshot could be rewritten")
	}
	live, err := resolveStripeCustomer(ctx, app, person, true, func(p *stripe.CustomerParams) (*stripe.Customer, error) {
		return &stripe.Customer{ID: "cus_live_" + person, Metadata: p.Metadata, Livemode: true}, nil
	})
	if err != nil || !live.Live || live.ID != "cus_live_"+person {
		t.Fatal("live customer", live, err)
	}
}

func TestStripeCustomerRetryPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	ctx := context.Background()
	person := customerPerson(t, app)
	var first *stripe.CustomerParams
	_, err := resolveStripeCustomer(ctx, app, person, false, func(p *stripe.CustomerParams) (*stripe.Customer, error) {
		first = p
		return nil, context.DeadlineExceeded
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err = app.DB.Exec(ctx, `UPDATE person_emails SET email=$2 WHERE person_id=$1`, person, person+"-new@example.test"); err != nil {
		t.Fatal(err)
	}
	ref, err := resolveStripeCustomer(ctx, app, person, false, func(p *stripe.CustomerParams) (*stripe.Customer, error) {
		if *first.Email != *p.Email || *first.IdempotencyKey != *p.IdempotencyKey || first.Metadata["customer_request"] != p.Metadata["customer_request"] {
			t.Fatal("retry changed customer request")
		}
		return testStripeCustomer(p)
	})
	if err != nil || ref.ID != "cus_"+person {
		t.Fatal(ref, err)
	}
	other := customerPerson(t, app)
	if _, err = app.DB.Exec(ctx, `INSERT INTO service_stripe_customers(person_id,live,pending_email,created_at) VALUES ($1,false,'buyer@example.test',now()-interval '25 hours')`, other); err != nil {
		t.Fatal(err)
	}
	if _, err = resolveStripeCustomer(ctx, app, other, false, testStripeCustomer); !errors.Is(err, ErrStripeCustomerReview) {
		t.Fatal("stale claim", err)
	}
}

func TestHistoricalStripeCustomerPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	ctx := context.Background()
	bind := func(person, customer, product string, live bool) {
		t.Helper()
		id := uuid.NewString()
		_, err := app.DB.Exec(ctx, `WITH c AS (
   INSERT INTO service_stripe_checkouts(id,person_id,request_key,product_code,intent,stripe_session_id,closed_at)
   VALUES($1,$2,$3,$4,'{}',$5,now()) RETURNING id,person_id)
   INSERT INTO service_stripe_subscriptions(checkout_id,subscription_id,binding)
   SELECT id,$6,jsonb_build_object('PersonID',person_id,'IntentID',id,'SubscriptionID',$6::text,'CustomerID',$7::text,'Live',$8::boolean) FROM c`, id, person, id, product, "cs_"+id, "sub_"+id, customer, live)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []string{"repeated same customer", "multiple customers", "multiple owners", "deleted owner", "different mode"} {
		t.Run(tc, func(t *testing.T) {
			person := customerPerson(t, app)
			id := "cus_" + person
			bind(person, id, "alerts.repository-slots", false)
			review := false
			switch tc {
			case "repeated same customer":
				bind(person, id, "insider.membership.monthly", false)
			case "multiple customers":
				bind(person, id+"_other", "insider.membership.monthly", false)
				review = true
			case "multiple owners", "deleted owner":
				other := customerPerson(t, app)
				bind(other, id, "insider.membership.monthly", false)
				if tc == "deleted owner" {
					if _, err := app.DB.Exec(ctx, `DELETE FROM people WHERE id=$1`, other); err != nil {
						t.Fatal(err)
					}
				}
				review = true
			case "different mode":
				bind(person, id+"_live", "insider.membership.annual", true)
			}
			ref, err := resolveStripeCustomer(ctx, app, person, false, nil)
			if review {
				if !errors.Is(err, ErrStripeCustomerReview) {
					t.Fatalf("expected review, got %v %v", ref, err)
				}
				var count int
				if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_stripe_customers WHERE person_id=$1`, person).Scan(&count); err != nil || count != 0 {
					t.Fatal("ambiguous profile was saved", count, err)
				}
			} else if err != nil || ref.ID != id || ref.Live {
				t.Fatal("wrong customer", ref, err)
			}
		})
	}
}

func TestOneOffStripeCustomerPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	ctx := context.Background()
	person := customerPerson(t, app)
	profile, err := resolveStripeCustomer(ctx, app, person, false, testStripeCustomer)
	if err != nil {
		t.Fatal(err)
	}
	quote := ServiceQuote{ProductCode: "insider.article", ResourceID: "article-test", Name: "Article access", Provider: "stripe", Quantity: 1, UnitCents: 500, TotalCents: 500, TaxCents: 20, ExpiresAt: time.Now().Add(time.Hour)}
	purchase, err := CreateServicePurchase(app, person, uuid.NewString(), quote)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		attempt, e := BeginInsiderPayment(ctx, app, person, purchase.OrderID, false, nil)
		if e != nil || attempt.Customer != profile {
			t.Fatal("missing one-off customer", e)
		}
		loaded, e := GetServicePaymentContext(app, attempt.ID)
		if e != nil || loaded.Customer != profile {
			t.Fatal("missing customer in payment verification", e)
		}
		if i == 0 {
			if e = BindServicePayment(app, attempt.ID, "stripe", "cs_"+attempt.ID); e != nil {
				t.Fatal(e)
			}
		}
	}
	if _, err = BeginInsiderPayment(ctx, app, person, purchase.OrderID, true, nil); !errors.Is(err, ErrServicePayment) {
		t.Fatal("cross-mode retry", err)
	}
	if _, err = app.DB.Exec(ctx, `DELETE FROM people WHERE id=$1`, person); err != nil {
		t.Fatal(err)
	}
	var remains bool
	if err = app.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM service_stripe_customers WHERE person_id=$1)`, person).Scan(&remains); err != nil || remains {
		t.Fatal("deleted profile", err)
	}
}

func TestLegacyCustomerEmailRetryPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	person := customerPerson(t, app)
	ctx := context.Background()
	a, err := ReserveAlertsStripeCheckout(app, person, uuid.NewString(), 1, "https://btcpp.dev")
	if err != nil {
		t.Fatal(err)
	}
	if err = markServiceStripeCheckoutStarted(ctx, app, person, a.Intent.ID, a.Intent.Product(), servicestripe.CustomerRef{}); err != nil {
		t.Fatal(err)
	}
	if _, err = resolveStripeCustomer(ctx, app, person, false, testStripeCustomer); err != nil {
		t.Fatal(err)
	}
	_, err = OpenAlertsStripeCheckout(ctx, app, person, a.Intent.ID, alertsstripe.Client{Create: func(p *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		if p.Customer != nil || p.CustomerUpdate != nil || p.SavedPaymentMethodOptions != nil || p.CustomText != nil || stripe.StringValue(p.CustomerEmail) != a.Intent.Email {
			t.Fatal("legacy checkout parameters changed")
		}
		return nil, context.DeadlineExceeded
	}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
