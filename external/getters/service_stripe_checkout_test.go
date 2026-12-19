package getters

import (
	"btcpp-web/internal/servicestripe"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stripe/stripe-go/v86"
	"sync"
	"testing"
	"time"
)

func TestServiceStripeCheckoutPostgres(t *testing.T) {
	app := databaseSmokeContext(t)
	ctx := context.Background()
	var person string
	if err := app.DB.QueryRow(ctx, `INSERT INTO people(name) VALUES('Shared checkout test') RETURNING id::text`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := app.DB.Exec(ctx, `DELETE FROM people WHERE id=$1`, person); err != nil {
			t.Error(err)
		}
	})
	terms := servicestripe.CheckoutIntent{ProductCode: "insider.membership.monthly", Quantity: 1, TaxCode: "txcd_test", ReturnOrigin: "https://insider.btcpp.dev", SuccessURL: "https://insider.btcpp.dev/account/success", CancelURL: "https://insider.btcpp.dev/account/cancel"}
	terms.ContributionPublicationID = uuid.NewString()
	if _, err := ReserveServiceStripeCheckout(app, person, "shared-checkout-test-001", terms); !errors.Is(err, ErrServiceBuyer) {
		t.Fatal("unverified buyer", err)
	}
	email := "shared-" + person + "@example.test"
	if _, err := app.DB.Exec(ctx, `INSERT INTO person_emails(person_id,email,is_primary,verified_at) VALUES($1,$2,true,now())`, person, email); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan *ServiceStripeCheckout, 5)
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := ReserveServiceStripeCheckout(app, person, "shared-checkout-test-001", terms)
			results <- out
			errs <- err
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first *ServiceStripeCheckout
	for out := range results {
		if first != nil && first.Intent.ID != out.Intent.ID {
			t.Fatal("duplicate reservation")
		}
		first = out
	}
	if first.Intent.Email != email {
		t.Fatal("email not loaded from account")
	}
	changedArticle := terms
	changedArticle.ContributionPublicationID = uuid.NewString()
	if _, err := ReserveServiceStripeCheckout(app, person, "shared-checkout-test-001", changedArticle); !errors.Is(err, ErrServiceStripeCheckoutConflict) {
		t.Fatal("checkout retry moved funding to another article", err)
	}
	changed := terms
	changed.ProductCode = "insider.membership.annual"
	if _, err := ReserveServiceStripeCheckout(app, person, "another-checkout-test-001", changed); !errors.Is(err, ErrServiceStripeCheckoutConflict) {
		t.Fatal("overlapping membership", err)
	}
	for _, scope := range [][2]string{{"00000000-0000-0000-0000-000000000000", terms.ProductCode}, {person, "insider.membership.annual"}, {person, "alerts.repository-slots"}} {
		if _, err := ServiceStripeCheckoutForPerson(app, scope[0], first.Intent.ID, scope[1]); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal("scope leak", err)
		}
	}
	if _, err := ReserveAlertsStripeCheckout(app, person, "shared-checkout-test-001", 1, "https://btcpp.dev"); err != nil {
		t.Fatal("independent Alerts checkout", err)
	}
	start := time.Now().UTC()
	end := start.AddDate(1, 0, 0)
	quote := ServiceQuote{ProductCode: "insider.membership.annual", Name: "Insider", Provider: "opennode", Quantity: 1, UnitCents: 21000, TotalCents: 21000, PeriodStart: &start, PeriodEnd: &end, ExpiresAt: start.Add(time.Hour)}
	if _, err := CreateServicePurchase(app, person, "conflicting-prepaid-test", quote); !errors.Is(err, ErrServiceStripeCheckoutConflict) {
		t.Fatal("prepaid overlaps recurring", err)
	}
	created, retrieved := 0, 0
	session := &stripe.CheckoutSession{Customer: &stripe.Customer{ID: "cus_" + person}, ID: "cs_test_" + first.Intent.ID, Status: "open", Mode: "subscription", ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientReferenceID: first.Intent.ID, Metadata: map[string]string{"account_id": person, "product": terms.ProductCode, "checkout_intent": first.Intent.ID}}
	session.URL = "https://checkout.stripe.com/c/pay/" + session.ID
	client := servicestripe.CheckoutClient{CreateCustomer: testStripeCustomer, Create: func(p *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		created++
		if *p.IdempotencyKey != "service-checkout:"+first.Intent.ID {
			t.Fatal("idempotency")
		}
		return session, nil
	}, Retrieve: func(id string, p *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		retrieved++
		if id != session.ID {
			t.Fatal(id)
		}
		return session, nil
	}}
	for i := 0; i < 2; i++ {
		if url, err := OpenServiceStripeCheckout(ctx, app, person, first.Intent.ID, terms.ProductCode, client); err != nil || url != session.URL {
			t.Fatal(url, err)
		}
	}
	if created != 1 || retrieved != 1 {
		t.Fatal("session not reused", created, retrieved)
	}
	session.Status = "complete"
	if _, err := OpenServiceStripeCheckout(ctx, app, person, first.Intent.ID, terms.ProductCode, client); !errors.Is(err, servicestripe.ErrReconcile) {
		t.Fatal("completed session replaced", err)
	}

	session.Customer = &stripe.Customer{ID: "cus_" + person}
	session.Subscription = &stripe.Subscription{ID: "sub_" + first.Intent.ID}
	price := &stripe.Price{ID: "price_" + first.Intent.ID, Currency: "usd", UnitAmount: 2100, TaxBehavior: "exclusive", Type: "recurring", Recurring: &stripe.PriceRecurring{Interval: "month", IntervalCount: 1}, Product: &stripe.Product{ID: "prod_" + first.Intent.ID, TaxCode: &stripe.TaxCode{ID: terms.TaxCode}}}
	session.LineItems = &stripe.LineItemList{Data: []*stripe.LineItem{{Quantity: 1, Price: price}}}
	for i := 0; i < 2; i++ {
		bound, err := ResolveServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, client)
		if err != nil || bound.SubscriptionID != session.Subscription.ID {
			t.Fatal("subscription binding", bound, err)
		}
	}
	var count int
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_stripe_subscriptions WHERE checkout_id=$1`, first.Intent.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("binding not deduplicated", count, err)
	}
	grants, err := ActiveServiceEntitlements(app, person, time.Now())
	if err != nil || len(grants) != 0 {
		t.Fatal("binding granted access", grants, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	start = now.Add(-24 * time.Hour)
	end = start.AddDate(0, 1, 0)
	inv := &stripe.Invoice{ID: "in_" + first.Intent.ID, Status: "paid", Currency: "usd", Customer: session.Customer, BillingReason: "subscription_create", Total: 2310, AmountPaid: 2310, AutomaticTax: &stripe.InvoiceAutomaticTax{Enabled: true, Status: "complete"}, StatusTransitions: &stripe.InvoiceStatusTransitions{PaidAt: now.Unix()}, Parent: &stripe.InvoiceParent{Type: "subscription_details", SubscriptionDetails: &stripe.InvoiceParentSubscriptionDetails{Subscription: session.Subscription, Metadata: session.Metadata}}, TotalTaxes: []*stripe.InvoiceTotalTax{{Amount: 210, TaxBehavior: "exclusive"}}, Lines: &stripe.InvoiceLineItemList{Data: []*stripe.InvoiceLineItem{{Currency: "usd", Amount: 2100, Quantity: 1, Period: &stripe.Period{Start: start.Unix(), End: end.Unix()}, Parent: &stripe.InvoiceLineItemParent{Type: "subscription_item_details", SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{Subscription: session.Subscription.ID}}, Pricing: &stripe.InvoiceLineItemPricing{PriceDetails: &stripe.InvoiceLineItemPricingPriceDetails{Price: price, Product: price.Product.ID}}}}}}
	invoices := servicestripe.InvoiceClient{Invoice: func(string, *stripe.InvoiceParams) (*stripe.Invoice, error) { return inv, nil }, Price: func(string, *stripe.PriceParams) (*stripe.Price, error) { return price, nil }}
	var orderID string
	for i := 0; i < 2; i++ {
		purchase, err := ReconcileServiceStripeInvoice(ctx, app, person, first.Intent.ID, terms.ProductCode, inv.ID, invoices)
		if err != nil {
			t.Fatal("invoice recording", err)
		}
		if i > 0 && purchase.OrderID != orderID {
			t.Fatal("duplicate invoice order")
		}
		orderID = purchase.OrderID
	}
	var attemptID string
	if err := app.DB.QueryRow(ctx, `SELECT a.id::text FROM service_payment_attempts a JOIN service_purchase_requests r ON r.id=a.purchase_id WHERE r.order_id=$1`, orderID).Scan(&attemptID); err != nil {
		t.Fatal(err)
	}
	ready, err := GetFulfillableServicePaymentContext(app, attemptID)
	if err != nil || !ready.Quote.RecurringInvoice || !ready.Quote.PeriodStart.Equal(start) || ready.Quote.TotalCents != 2310 || ready.Quote.TaxCents != 210 {
		t.Fatal("fulfillment evidence", ready, err)
	}
	var fulfillment map[string]string
	if err := json.Unmarshal(ready.Quote.Fulfillment, &fulfillment); err != nil || fulfillment["contribution_publication_id"] != terms.ContributionPublicationID {
		t.Fatal("signup invoice lost article funding", fulfillment, err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_fulfillment_jobs WHERE attempt_id=$1 AND state='pending'`, attemptID).Scan(&count); err != nil || count != 1 {
		t.Fatal("missing/duplicate delivery", count, err)
	}
	grants, err = ActiveServiceEntitlements(app, person, time.Now())
	if err != nil || len(grants) != 0 {
		t.Fatal("Insider invoice created central access", grants, err)
	}
	inv.ID = "in_overlap_" + first.Intent.ID
	if _, err := ReconcileServiceStripeInvoice(ctx, app, person, first.Intent.ID, terms.ProductCode, inv.ID, invoices); err == nil {
		t.Fatal("overlapping invoice accepted")
	}
	inv.Lines.Data[0].Period.Start = end.Unix()
	inv.Lines.Data[0].Period.End = end.AddDate(0, 1, 0).Unix()
	inv.BillingReason = "subscription_cycle"
	sub := &stripe.Subscription{ID: session.Subscription.ID, Customer: session.Customer, Status: "active", Metadata: session.Metadata, Items: &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Quantity: 1, Price: price, CurrentPeriodStart: start.Unix(), CurrentPeriodEnd: end.Unix()}}}}
	subscriptions := servicestripe.SubscriptionClient{Subscription: func(string, *stripe.SubscriptionParams) (*stripe.Subscription, error) { return sub, nil }}
	pages := 0
	invoices.ListInvoices = func(p *stripe.InvoiceListParams) (*stripe.InvoiceList, error) {
		pages++
		if p.StartingAfter == nil {
			return &stripe.InvoiceList{ListMeta: stripe.ListMeta{HasMore: true}, Data: []*stripe.Invoice{{ID: "in_" + first.Intent.ID, Status: "paid", Customer: session.Customer}}}, nil
		}
		if *p.StartingAfter != "in_"+first.Intent.ID {
			t.Fatal("incorrect recovery cursor")
		}
		return &stripe.InvoiceList{Data: []*stripe.Invoice{inv}}, nil
	}
	if err := RecoverServiceStripePayments(ctx, app, person, first.Intent.ID, terms.ProductCode, client, invoices, subscriptions); err != nil {
		t.Fatal("missed renewal recovery", err)
	}
	if pages != 2 {
		t.Fatal("recovery pagination", pages)
	}
	if err := RecoverServiceStripePayments(ctx, app, person, first.Intent.ID, terms.ProductCode, client, invoices, subscriptions); err != nil {
		t.Fatal("repeated recovery", err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_stripe_invoices WHERE checkout_id=$1`, first.Intent.ID).Scan(&count); err != nil || count != 2 {
		t.Fatal("recovery duplicate or missing invoices", count, err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_stripe_invoices i JOIN service_purchase_requests r ON r.order_id=i.order_id WHERE i.checkout_id=$1 AND r.quote_snapshot->'fulfillment'->>'contribution_publication_id'=$2`, first.Intent.ID, terms.ContributionPublicationID).Scan(&count); err != nil || count != 1 {
		t.Fatal("renewal credited the signup article again", count, err)
	}

	for i := 0; i < 2; i++ {
		if err := RefreshServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, subscriptions); err != nil {
			t.Fatal(err)
		}
	}
	var revision int64
	var state string
	if err := app.DB.QueryRow(ctx, `SELECT revision,snapshot->>'state' FROM service_stripe_subscription_state WHERE checkout_id=$1`, first.Intent.ID).Scan(&revision, &state); err != nil || revision != 1 || state != "active" {
		t.Fatal("unchanged state revision", revision, state, err)
	}
	sub.CancelAtPeriodEnd = true
	var originalEvent []byte
	if err := app.DB.QueryRow(ctx, `SELECT event FROM service_lifecycle_jobs WHERE checkout_id=$1 AND revision=1`, first.Intent.ID).Scan(&originalEvent); err != nil {
		t.Fatal("missing lifecycle event", err)
	}
	var event ServiceLifecycleEvent
	if err := json.Unmarshal(originalEvent, &event); err != nil || event.PersonID != person || event.BuyerEmail != email || event.ProductCode != terms.ProductCode || event.Revision != 1 || event.Subscription.State != "active" {
		t.Fatal("incorrect lifecycle identity or state", event, err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_lifecycle_jobs WHERE checkout_id=$1`, first.Intent.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal("unchanged observations duplicated lifecycle events", count, err)
	}
	if err := RefreshServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, subscriptions); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT revision,snapshot->>'state' FROM service_stripe_subscription_state WHERE checkout_id=$1`, first.Intent.ID).Scan(&revision, &state); err != nil || revision != 2 || state != "cancelling" {
		t.Fatal("cancellation state", revision, state, err)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM alerts_stripe_subscription_state WHERE checkout_id=$1`, first.Intent.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("Insider visible to Alerts lifecycle", count, err)
	}
	sub.CancelAtPeriodEnd = false
	if err := RefreshServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, subscriptions); err != nil {
		t.Fatal(err)
	}
	if _, err := ReserveServiceStripeCancellation(ctx, app, person, first.Intent.ID, terms.ProductCode, uuid.NewString(), 2, end.Unix()); err == nil {
		t.Fatal("stale cancellation review accepted")
	}
	cancelID := uuid.NewString()
	reservedCancel, err := ReserveServiceStripeCancellation(ctx, app, person, first.Intent.ID, terms.ProductCode, cancelID, 3, end.Unix())
	if err != nil {
		t.Fatal("cancellation reservation", err)
	}
	other, err := ReserveServiceStripeCancellation(ctx, app, person, first.Intent.ID, terms.ProductCode, uuid.NewString(), 3, end.Unix())
	if err != nil || other.Intent.ID != reservedCancel.Intent.ID {
		t.Fatal("second tab replaced cancellation", err)
	}
	updates := 0
	subscriptions.UpdateSubscription = func(id string, p *stripe.SubscriptionParams) (*stripe.Subscription, error) {
		updates++
		sub.CancelAtPeriodEnd = true
		return nil, errors.New("lost provider response")
	}
	if _, err := ProcessServiceStripeCancellation(ctx, app, person, cancelID, terms.ProductCode, subscriptions); err == nil {
		t.Fatal("ambiguous mutation reported success")
	}
	var cancellationState string
	if err := app.DB.QueryRow(ctx, `SELECT state FROM service_stripe_cancellations WHERE id=$1`, cancelID).Scan(&cancellationState); err != nil || cancellationState != "pending" {
		t.Fatal("lost retry instruction", cancellationState, err)
	}
	if result, err := ProcessServiceStripeCancellation(ctx, app, person, cancelID, terms.ProductCode, subscriptions); err != nil || result != "confirmed" {
		t.Fatal("cancellation recovery", result, err)
	}
	if updates != 1 {
		t.Fatal("cancellation repeated provider mutation", updates)
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM service_lifecycle_jobs WHERE checkout_id=$1`, first.Intent.ID).Scan(&count); err != nil || count != 4 {
		t.Fatal("verified transitions did not enqueue once each", count, err)
	}
	var confirmedEvent []byte
	if err := app.DB.QueryRow(ctx, `SELECT event FROM service_lifecycle_jobs WHERE checkout_id=$1 AND revision=4`, first.Intent.ID).Scan(&confirmedEvent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(confirmedEvent, &event); err != nil || event.Subscription.State != "cancelling" || !event.Subscription.CancelAtPeriodEnd || event.Revision != 4 {
		t.Fatal("recovered cancellation not enqueued", event, err)
	}
	var preserved []byte
	if err := app.DB.QueryRow(ctx, `SELECT event FROM service_lifecycle_jobs WHERE checkout_id=$1 AND revision=1`, first.Intent.ID).Scan(&preserved); err != nil || string(preserved) != string(originalEvent) {
		t.Fatal("original lifecycle evidence changed", err)
	}
	if _, err := app.DB.Exec(ctx, `UPDATE service_lifecycle_jobs SET event='{}' WHERE checkout_id=$1 AND revision=1`, first.Intent.ID); err == nil {
		t.Fatal("lifecycle evidence rewrite allowed")
	}
	if _, err := app.DB.Exec(ctx, `DELETE FROM service_lifecycle_jobs WHERE checkout_id=$1 AND revision=1`, first.Intent.ID); err == nil {
		t.Fatal("lifecycle evidence deletion allowed")
	}
	if err := app.DB.QueryRow(ctx, `SELECT count(*) FROM alerts_stripe_cancellations WHERE id=$1`, cancelID).Scan(&count); err != nil || count != 0 {
		t.Fatal("Insider cancellation visible to Alerts", count, err)
	}

	sub.Customer = &stripe.Customer{ID: "cus_other"}
	if err := RefreshServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, subscriptions); err == nil {
		t.Fatal("foreign subscription persisted")
	}
	if err := app.DB.QueryRow(ctx, `SELECT revision FROM service_stripe_subscription_state WHERE checkout_id=$1`, first.Intent.ID).Scan(&revision); err != nil || revision != 4 {
		t.Fatal("failed verification changed state", revision, err)
	}

	session.Subscription.ID = "sub_replaced"
	if _, err := ResolveServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, client); err == nil {
		t.Fatal("binding overwritten")
	}

	// Lost workers cannot acknowledge a lease reclaimed by another worker, and
	// later revisions cannot pass an earlier unacknowledged event.
	now = time.Now().Add(time.Second)
	job, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now)
	if err != nil || job.Revision != 1 || job.Attempt != 1 {
		t.Fatal("first lifecycle claim", job, err)
	}
	if exists, err := ServiceLifecycleAccountExists(ctx, app, job); err != nil || !exists {
		t.Fatal("owned lifecycle account missing", exists, err)
	}
	if _, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("later revision passed active lease", err)
	}
	reclaimed, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now.Add(2*time.Minute))
	if err != nil || reclaimed.Revision != 1 || reclaimed.Attempt != 2 || string(reclaimed.Payload) != string(job.Payload) {
		t.Fatal("reclaimed event changed", reclaimed, err)
	}
	if changed, err := FinishServiceLifecycle(ctx, app, job, "accepted", now); err != nil || changed {
		t.Fatal("stale worker acknowledged event", changed, err)
	}
	if changed, err := FinishServiceLifecycle(ctx, app, reclaimed, "retry", now.Add(2*time.Minute)); err != nil || !changed {
		t.Fatal("retry failed", changed, err)
	}
	if _, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now.Add(3*time.Minute)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("retry backoff or ordering bypassed", err)
	}
	retried, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now.Add(4*time.Minute))
	if err != nil || retried.Revision != 1 || retried.Attempt != 3 {
		t.Fatal("retry claim", retried, err)
	}
	if changed, err := FinishServiceLifecycle(ctx, app, retried, "accepted", now.Add(4*time.Minute)); err != nil || !changed {
		t.Fatal("acknowledgment failed", changed, err)
	}
	next, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now.Add(4*time.Minute))
	if err != nil || next.Revision != 2 {
		t.Fatal("next revision missing", next, err)
	}
	if _, err := FinishServiceLifecycle(ctx, app, next, "review", now); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimServiceLifecycle(ctx, app, first.Intent.ID, now.Add(24*time.Hour)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("later revision bypassed review", err)
	}
	if _, err := app.DB.Exec(ctx, `UPDATE service_lifecycle_jobs SET state='pending' WHERE checkout_id=$1 AND revision=1`, first.Intent.ID); err == nil {
		t.Fatal("accepted event reopened")
	}

	sub.Customer = session.Customer
	assertClosureRenewal(t, app, person, first.Intent.ID, terms.ProductCode, sub, &subscriptions.UpdateSubscription,
		func() error {
			return RefreshServiceStripeSubscription(ctx, app, person, first.Intent.ID, terms.ProductCode, subscriptions)
		},
		func(request string) (string, error) {
			return ProcessServiceStripeCancellation(ctx, app, person, request, terms.ProductCode, subscriptions)
		})

}
