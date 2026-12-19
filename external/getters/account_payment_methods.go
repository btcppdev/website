package getters

import (
	"context"
	"encoding/json"
	"time"

	"btcpp-web/internal/alertsstripe"
	"btcpp-web/internal/config"
	"btcpp-web/internal/servicebilling"
	"btcpp-web/internal/servicestripe"
	"github.com/jackc/pgx/v5"
	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/customer"
)

// Reading a profile never creates a Stripe customer. Before the first shared
// checkout an unambiguous historical subscription is sufficient evidence.
func paymentAccount(ctx context.Context, tx pgx.Tx, person string, live bool) (servicestripe.PaymentAccount, error) {
	a := servicestripe.PaymentAccount{Person: person, CustomerRef: servicestripe.CustomerRef{Live: live}}
	var historical string
	var review bool
	if err := tx.QueryRow(ctx, historicalStripeCustomerSQL, person, live).Scan(&historical, &review); err != nil {
		return a, err
	}
	if review {
		return a, ErrStripeCustomerReview
	}
	var pending bool
	err := tx.QueryRow(ctx, `SELECT coalesce(c.customer_id,''),c.person_id IS NOT NULL AND c.customer_id IS NULL
 FROM people p LEFT JOIN service_stripe_customers c ON c.person_id=p.id AND c.live=$2
 WHERE p.id=$1 AND NOT p.is_deleted_account`, person, live).Scan(&a.ID, &pending)
	if err != nil {
		return a, err
	}
	if historical != "" && (pending || (a.ID != "" && historical != a.ID)) {
		return a, ErrStripeCustomerReview
	}
	if a.ID == "" {
		a.ID = historical
	}
	// The current Alerts binding includes any settled quantity changes.
	rows, err := tx.Query(ctx, `SELECT c.id::text,c.product_code,s.subscription_id,
 CASE WHEN c.product_family='alerts' THEN updated.binding ELSE s.binding END
 FROM service_stripe_checkouts c JOIN service_stripe_subscriptions s ON s.checkout_id=c.id
 LEFT JOIN alerts_stripe_current_subscriptions updated ON updated.checkout_id=c.id
 WHERE c.person_id=$1 AND c.closed_at IS NULL AND s.binding->'Live'=to_jsonb($2::boolean)
 ORDER BY c.product_family,c.id`, person, live)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, product, sub string
		var raw []byte
		if err := rows.Scan(&id, &product, &sub, &raw); err != nil {
			return a, err
		}
		var b servicestripe.Binding
		if servicebilling.IsAlertsProduct(product) {
			var alert alertsstripe.Binding
			if json.Unmarshal(raw, &alert) != nil {
				return a, ErrStripeCustomerReview
			}
			b = alert.ServiceBinding()
		} else if json.Unmarshal(raw, &b) != nil {
			return a, ErrStripeCustomerReview
		}
		if b.PersonID != person || b.IntentID != id || b.CustomerID != a.ID || b.Live != live || b.SubscriptionID != sub || b.ProductCode != product {
			return a, ErrStripeCustomerReview
		}
		a.Bindings = append(a.Bindings, b)
	}
	return a, rows.Err()
}

func AccountPaymentMethods(ctx context.Context, app *config.AppContext, person string) (*servicestripe.PaymentMethods, error) {
	tx, err := app.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	a, err := paymentAccount(ctx, tx, person, servicestripe.IsLiveKey(app.Env.StripeKey))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return a.Load(ctx, stripe.NewClient(app.Env.StripeKey), time.Now())
}

func ChangeAccountPaymentMethod(ctx context.Context, app *config.AppContext, person string, in servicestripe.CardAction, back string) (string, error) {
	live := servicestripe.IsLiveKey(app.Env.StripeKey)
	if in.Action == "add" {
		// Share the checkout creation lease, including its retry parameters.
		create := customer.Client{B: stripe.GetBackend(stripe.APIBackend), Key: app.Env.StripeKey}
		if _, err := resolveStripeCustomer(ctx, app, person, live, create.New); err != nil {
			return "", err
		}
	}
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "service-purchase:"+person); err != nil {
		return "", err
	}
	a, err := paymentAccount(ctx, tx, person, live)
	if err != nil {
		return "", err
	}
	client := stripe.NewClient(app.Env.StripeKey)
	var next string
	if in.Action == "add" {
		next, err = a.StartCardSetup(ctx, client, in.Request, back)
	} else {
		next, err = a.Apply(ctx, client, in)
	}
	if err != nil {
		return "", err
	}
	return next, tx.Commit(ctx)
}
