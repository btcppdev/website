package getters

import (
	"context"
	"errors"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/servicestripe"
	"github.com/jackc/pgx/v5"
)

var ErrStripeCustomerReview = errors.New("Stripe customer association needs review")

// BeginInsiderPayment pins the customer for a new one-time card purchase.
// Pre-migration attempts must replay their original customer_email parameters.
func BeginInsiderPayment(ctx context.Context, app *config.AppContext, person, order string, live bool, create servicestripe.CreateCustomer) (*ServicePaymentAttempt, error) {
	attempt, err := BeginServicePayment(app, person, order)
	if err != nil || !attempt.useStripeCustomer {
		return attempt, err
	}
	if attempt.Customer.ID != "" {
		if attempt.Customer.Live != live {
			return nil, ErrServicePayment
		}
		return attempt, nil
	}
	if !attempt.CanCreateCharge {
		return nil, ErrServicePayment
	}
	ref, err := resolveStripeCustomer(ctx, app, person, live, create)
	if err != nil {
		return nil, err
	}
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if err = requireServiceSales(ctx, tx, attempt.ProductCode); err != nil {
		return nil, err
	}
	result, err := tx.Exec(ctx, `UPDATE service_payment_attempts a SET stripe_customer_id=$2,stripe_customer_live=$3
 FROM service_purchase_requests p JOIN shop_orders o ON o.id=p.order_id
 JOIN service_stripe_customers c ON c.person_id=p.person_id
 WHERE a.id=$1 AND a.purchase_id=p.id AND p.person_id=$4 AND p.order_id=$5 AND c.customer_id=$2 AND c.live=$3
 AND a.use_stripe_customer AND a.provider_reference IS NULL AND o.status='pending' AND o.checkout_expires_at>now()
 AND (a.stripe_customer_id IS NULL OR (a.stripe_customer_id=$2 AND a.stripe_customer_live=$3))`, attempt.ID, ref.ID, ref.Live, person, order)
	if err != nil {
		return nil, err
	}
	if result.RowsAffected() != 1 {
		return nil, ErrServicePayment
	}
	attempt.Customer = ref
	return attempt, tx.Commit(ctx)
}

// Only authenticated service subscription bindings establish a historical
// association. Include closed subscriptions and check other owners, including
// deleted accounts. Do not select by email or pick the most recent card.
const historicalStripeCustomerSQL = `
WITH links AS (
 SELECT c.person_id, s.binding->>'PersonID' AS owner, s.binding->>'CustomerID' AS customer,
        s.binding->'Live' AS live,
        s.binding->>'SubscriptionID'=s.subscription_id AND s.binding->>'IntentID'=c.id::text AS verified
 FROM service_stripe_checkouts c JOIN service_stripe_subscriptions s ON s.checkout_id=c.id
 WHERE s.binding->'Live' = to_jsonb($2::boolean) OR jsonb_typeof(s.binding->'Live') IS DISTINCT FROM 'boolean'
), mine AS (
 SELECT * FROM links WHERE person_id=$1 OR owner=$1::uuid::text
 OR customer IN (SELECT customer_id FROM service_stripe_customers WHERE person_id=$1 AND live=$2)
)
SELECT coalesce(min(customer),''),
 count(DISTINCT customer)>1 OR EXISTS (
  SELECT 1 FROM mine m WHERE m.owner IS DISTINCT FROM $1::uuid::text OR m.person_id IS DISTINCT FROM $1
  OR m.verified IS NOT TRUE OR m.live IS DISTINCT FROM to_jsonb($2::boolean)
  OR m.customer IS NULL OR m.customer !~ '^cus_[a-zA-Z0-9_-]+$'
  OR EXISTS (SELECT 1 FROM service_stripe_customers c
    WHERE c.live=$2 AND c.customer_id=m.customer AND c.person_id<>$1)
  OR EXISTS (SELECT 1 FROM links l WHERE l.customer=m.customer
      AND (l.person_id IS DISTINCT FROM $1 OR l.owner IS DISTINCT FROM $1::uuid::text))
 ) FROM mine`

type stripeCustomerClaim struct {
	request, email, id string
	leased             bool
}

// Call only for an authorized checkout or an explicit profile card setup. The
// purchase lock serializes setup with subscription binding across both apps.
// A short lease lets other requests wait without holding a DB connection.
func claimStripeCustomer(ctx context.Context, app *config.AppContext, person string, live bool) (stripeCustomerClaim, error) {
	var c stripeCustomerClaim
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "service-purchase:"+person); err != nil {
		return c, err
	}
	var expired bool
	err = tx.QueryRow(ctx, `SELECT request_id::text,coalesce(customer_id,''),coalesce(pending_email,''),created_at<=now()-interval '23 hours'
 FROM service_stripe_customers WHERE person_id=$1 AND live=$2 FOR UPDATE`, person, live).Scan(&c.request, &c.id, &c.email, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		var review bool
		if err = tx.QueryRow(ctx, historicalStripeCustomerSQL, person, live).Scan(&c.id, &review); err != nil {
			return c, err
		}
		if review {
			return c, ErrStripeCustomerReview
		}
		err = tx.QueryRow(ctx, `INSERT INTO service_stripe_customers(person_id,live,customer_id,pending_email)
 SELECT person_id,$2,nullif($3,''),CASE WHEN $3='' THEN email::text END FROM person_emails
 WHERE person_id=$1 AND verified_at IS NOT NULL ORDER BY is_primary DESC,email LIMIT 1
 RETURNING request_id::text,coalesce(pending_email,'')`, person, live, c.id).Scan(&c.request, &c.email)
		if errors.Is(err, pgx.ErrNoRows) {
			return c, ErrServiceBuyer
		}
	}
	if err != nil {
		return c, err
	}
	if c.id == "" {
		// Stripe can prune idempotency keys at 24 hours. Never blindly create
		// another Customer after a possibly successful but unrecorded attempt.
		if expired {
			return c, ErrStripeCustomerReview
		}
		result, err := tx.Exec(ctx, `UPDATE service_stripe_customers SET lease_until=now()+interval '30 seconds'
 WHERE request_id=$1 AND (lease_until IS NULL OR lease_until<=now())`, c.request)
		if err != nil {
			return c, err
		}
		c.leased = result.RowsAffected() == 1
	}
	return c, tx.Commit(ctx)
}

func resolveStripeCustomer(ctx context.Context, app *config.AppContext, person string, live bool, create servicestripe.CreateCustomer) (servicestripe.CustomerRef, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		claim, err := claimStripeCustomer(ctx, app, person, live)
		if err != nil {
			return servicestripe.CustomerRef{}, err
		}
		if claim.id != "" {
			return servicestripe.CustomerRef{ID: claim.id, Live: live}, nil
		}
		if !claim.leased {
			select {
			case <-ctx.Done():
				return servicestripe.CustomerRef{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		ref, err := create.Create(ctx, claim.request, person, claim.email, live)
		if err != nil {
			// Release for a retry with the same frozen parameters. A crash or
			// cancelled context also recovers through the lease timeout.
			_, _ = app.DB.Exec(ctx, `UPDATE service_stripe_customers SET lease_until=NULL WHERE request_id=$1 AND customer_id IS NULL`, claim.request)
			return servicestripe.CustomerRef{}, err
		}
		result, err := app.DB.Exec(ctx, `UPDATE service_stripe_customers SET customer_id=$2,pending_email=NULL,lease_until=NULL
 WHERE request_id=$1 AND person_id=$3 AND live=$4 AND (customer_id IS NULL OR customer_id=$2)`, claim.request, ref.ID, person, live)
		if err != nil {
			return servicestripe.CustomerRef{}, err
		}
		if result.RowsAffected() != 1 {
			return servicestripe.CustomerRef{}, ErrStripeCustomerReview
		}
		return ref, nil
	}
}
