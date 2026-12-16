package paymenthealth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type commerceFixture struct {
	t   *testing.T
	db  *pgxpool.Pool
	now time.Time
}

func fixture(t *testing.T) commerceFixture {
	return commerceFixture{t, newTestDatabase(t), time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
}
func (f commerceFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f commerceFixture) order(kind, provider, status, reference string, age time.Duration) string {
	f.t.Helper()
	id := uuid.NewString()
	var paid any
	if status == "paid" || status == "refunded" {
		paid = f.now.Add(-age)
	}
	f.exec(`INSERT INTO shop_orders(id,checkout_kind,status,payment_provider,payment_provider_id,created_at,updated_at,paid_at,checkout_expires_at) VALUES($1,$2,$3,$4,$5,$6,$6,$7,$8)`, id, kind, status, provider, reference, f.now.Add(-age), paid, f.now.Add(-age+30*time.Minute))
	return id
}
func (f commerceFixture) purchase(product, order, key, job string, paid bool) (string, string) {
	f.t.Helper()
	purchase, attempt := uuid.NewString(), uuid.NewString()
	f.exec(`INSERT INTO service_purchase_requests SELECT $1,id,$2,jsonb_build_object('product_code',$3::text,'private_email','sensitive@example.invalid'),created_at FROM shop_orders WHERE id=$4`, purchase, key, product, order)
	f.exec(`INSERT INTO service_payment_attempts SELECT $1,$2,payment_provider,nullif(payment_provider_id,''),CASE WHEN $3 THEN created_at ELSE NULL END FROM shop_orders WHERE id=$4`, attempt, purchase, paid, order)
	if job != "" {
		f.exec(`INSERT INTO service_fulfillment_jobs VALUES($1,$2)`, attempt, job)
	}
	return purchase, attempt
}
func (f commerceFixture) load(product string) *Report {
	f.t.Helper()
	report, err := Load(context.Background(), f.db, f.now, 24*time.Hour, product)
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}
func flow(t *testing.T, r *Report, product, kind, provider string) Flow {
	t.Helper()
	for _, v := range r.Flows {
		if v.Product == product && v.Kind == kind && v.Provider == provider {
			return v
		}
	}
	t.Fatalf("missing flow %s/%s/%s: %+v", product, kind, provider, r.Flows)
	return Flow{}
}
func reasons(r *Report) map[string]int {
	out := map[string]int{}
	for _, v := range r.Reviews {
		out[v.Reason]++
	}
	return out
}

func TestAllProductsAndMixedCartOwnership(t *testing.T) {
	f := fixture(t)
	f.order("merch", "stripe", "paid", "merch-paid", time.Hour)
	f.order("merch", "opennode", "pending", "merch-overdue", time.Hour)
	f.order("merch", "stripe", "pending", "merch-new", time.Minute)
	f.order("merch", "cash", "paid", "cash-sale", time.Hour)
	conf := uuid.NewString()
	f.exec(`INSERT INTO conferences VALUES($1,'test-event')`, conf)
	mixed := f.order("mixed", "stripe", "paid", "mixed-paid", time.Hour)
	f.exec(`INSERT INTO ticket_reservations VALUES($1,$2,'fulfilled','stripe','mixed-paid',$3,$3,'private@example.invalid')`, uuid.NewString(), conf, f.now.Add(-time.Hour))
	for range 2 {
		f.exec(`INSERT INTO registrations VALUES($1,'Stripe',300,'mixed-paid',$2,$2,$2)`, uuid.NewString(), f.now.Add(-time.Hour))
	}
	for range 2 {
		f.exec(`INSERT INTO registrations VALUES($1,'OpenNode',300,'historic-untracked',$2,$2,$2)`, uuid.NewString(), f.now.Add(-time.Hour))
	}
	f.exec(`INSERT INTO registrations VALUES($1,'manual',0,'free-ticket',$2,$2,$2)`, uuid.NewString(), f.now.Add(-time.Hour))
	insider := f.order("service", "stripe", "paid", "private-provider-reference", time.Hour)
	f.purchase("insider.article.gifts", insider, "article-gifts", "pending", true)
	alerts := f.order("service", "opennode", "paid", "alerts-prepaid", time.Hour)
	p, _ := f.purchase("alerts.repository-slots", alerts, "prepaid", "", true)
	f.exec(`INSERT INTO service_entitlements VALUES($1)`, p)
	season := f.order("service", "stripe", "paid", "season-paid", time.Hour)
	f.purchase("seasonpass.2027", season, "season", "accepted", true)
	future := f.order("service", "opennode", "pending", "future-product", time.Hour)
	f.purchase("future.product", future, "future", "", false)
	r := f.load("all")
	if r.CoverageVersion != 2 || len(r.Products) != 9 {
		t.Fatal("coverage contract missing")
	}
	if c := flow(t, r, "mixed", "checkout", "stripe"); c.Records != 1 || c.Paid != 1 {
		t.Fatalf("mixed cart double counted: %+v", c)
	}
	if c := flow(t, r, "shop", "checkout", "stripe"); c.Records != 2 || c.Completion.Eligible != 1 || *c.Completion.Percent != 100 {
		t.Fatalf("young checkout included in denominator: %+v", c)
	}
	if c := flow(t, r, "tickets", "recorded_receipt", "opennode"); c.Records != 1 || c.Completion.Percent != nil {
		t.Fatalf("legacy attendees counted as payment attempts: %+v", c)
	}
	if c := flow(t, r, "insider", "purchase", "stripe"); c.Paid != 1 || c.ReviewTotal != 1 {
		t.Fatalf("paid but unfulfilled hidden: %+v", c)
	}
	if c := flow(t, r, "season_pass", "purchase", "stripe"); c.Paid != 1 || c.ReviewTotal != 0 {
		t.Fatal(c)
	}
	if c := flow(t, r, "alerts", "purchase", "opennode"); c.Paid != 1 || c.ReviewTotal != 0 {
		t.Fatal(c)
	}
	if c := flow(t, r, "other", "purchase", "opennode"); c.Pending != 1 {
		t.Fatal("new product silently omitted")
	}
	raw, _ := json.Marshal(r)
	for _, secret := range []string{"sensitive@example.invalid", "private@example.invalid", "private-provider-reference"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("private payload leaked")
		}
	}
	// A second side of a mixed checkout can be stuck after payment; still one payment.
	f.exec(`UPDATE ticket_reservations SET status='pending' WHERE provider_id='mixed-paid'`)
	if reasons(f.load("mixed"))["mixed_fulfillment_pending"] != 1 {
		t.Fatal("mixed fulfillment mismatch hidden", mixed)
	}
	filtered := f.load("insider")
	for _, c := range filtered.Flows {
		if c.Product != "insider" {
			t.Fatal("filter mixed products")
		}
	}
	for _, i := range filtered.Reviews {
		if i.Product != "insider" {
			t.Fatal("review filter mixed products")
		}
	}
}

func TestAntarcticaUsesDueDatesAndRetainsPaidEvidence(t *testing.T) {
	f := fixture(t)
	booking := uuid.NewString()
	f.exec(`INSERT INTO expedition_reservations VALUES($1,'opennode','confirmed',$2,$2,$3)`, booking, f.now.Add(-48*time.Hour), f.now.Add(-47*time.Hour))
	f.exec(`INSERT INTO expedition_installments VALUES($1,1,$2,'old-paid-order'),($1,2,$3,NULL),($1,3,$4,NULL)`, booking, f.now.Add(-48*time.Hour), f.now.Add(-time.Hour), f.now.Add(24*time.Hour))
	r := f.load("antarctica")
	c := flow(t, r, "antarctica", "installment", "opennode")
	if c.Records != 1 || c.Pending != 1 || c.Completion.Eligible != 1 || reasons(r)["installment_overdue"] != 1 {
		t.Fatalf("wrong due cohort: %+v %+v", c, r.Reviews)
	}
	order := f.order("service", "opennode", "paid", "installment-paid", 3*time.Minute)
	f.purchase("expedition.antarctica2028.passage", order, "expedition:"+booking+":2", "pending", true)
	r = f.load("antarctica")
	c = flow(t, r, "antarctica", "installment", "opennode")
	if c.Records != 1 || c.Paid != 1 || reasons(r)["fulfillment_pending"] != 1 || reasons(r)["installment_overdue"] != 0 {
		t.Fatal("settled installment counted twice or still unpaid", r)
	}
	f.exec(`UPDATE expedition_reservations SET state='review' WHERE id=$1`, booking)
	r = f.load("antarctica")
	for _, i := range r.Reviews {
		if strings.HasSuffix(i.ID, ":3") {
			t.Fatal("future installment treated as a hang")
		}
	}
	// Released future obligations do not become overdue payments.
	f.exec(`UPDATE expedition_reservations SET state='cancelled' WHERE id=$1`, booking)
	r = f.load("antarctica")
	c = flow(t, r, "antarctica", "installment", "opennode")
	if c.Paid != 1 || c.Records != 1 {
		t.Fatal("cancellation erased settled installment")
	}
}

func TestSubscriptionsRenewalsUpgradesAndRecovery(t *testing.T) {
	f := fixture(t)
	sub := func(product string) string {
		id := uuid.NewString()
		f.exec(`INSERT INTO service_stripe_checkouts VALUES($1,$2,'cs_private',$3,NULL)`, id, product, f.now.Add(-32*24*time.Hour))
		f.exec(`INSERT INTO service_stripe_subscriptions VALUES($1)`, id)
		f.exec(`INSERT INTO service_stripe_subscription_state VALUES($1,'{"state":"active","latestInvoice":"in_paid"}',$2)`, id, f.now)
		return id
	}
	invoice := func(checkout, product, reference string, age time.Duration) {
		order := f.order("service", "stripe", "paid", reference, age)
		p, _ := f.purchase(product, order, "invoice:"+reference, "accepted", true)
		f.exec(`INSERT INTO service_entitlements VALUES($1)`, p)
		f.exec(`INSERT INTO service_stripe_invoices VALUES($1,$2,$3,$4,$4)`, reference, checkout, order, f.now.Add(-age))
	}
	alerts, insider := sub("alerts.repository-slots"), sub("insider.membership.monthly")
	invoice(alerts, "alerts.repository-slots", "in_initial_alerts", 32*24*time.Hour)
	invoice(insider, "insider.membership.monthly", "in_initial_insider", 32*24*time.Hour)
	invoice(alerts, "alerts.repository-slots", "in_paid", time.Hour)
	invoice(insider, "insider.membership.monthly", "in_paid_insider", time.Hour)
	f.exec(`INSERT INTO alerts_stripe_renewals VALUES('in_paid',$1,'failed',$2,$2),('in_failed',$1,'failed',$2,$2)`, alerts, f.now.Add(-time.Hour))
	f.exec(`UPDATE service_stripe_subscription_state SET snapshot='{"state":"renewal_unpaid","latestInvoice":"in_unverified"}' WHERE checkout_id=$1`, insider)
	// A new subscription binding/session is not a paid invoice; its two-hour expiry still applies.
	young := uuid.NewString()
	f.exec(`INSERT INTO service_stripe_checkouts VALUES($1,'insider.membership.annual','cs_new',$2,NULL)`, young, f.now.Add(-time.Hour))
	upgrade := uuid.NewString()
	f.exec(`INSERT INTO alerts_stripe_increase_quotes VALUES($1,$2)`, upgrade, f.now.Add(-time.Minute))
	f.exec(`INSERT INTO alerts_stripe_increases VALUES($1,$2,'applied',$3,$3)`, upgrade, alerts, f.now.Add(-time.Hour))
	order := f.order("service", "stripe", "paid", "upgrade-paid", time.Hour)
	p, _ := f.purchase("alerts.repository-slots", order, "upgrade", "", true)
	f.exec(`INSERT INTO service_entitlements VALUES($1)`, p)
	f.exec(`INSERT INTO alerts_stripe_increase_payments VALUES($1,'in_upgrade',$2)`, upgrade, order)
	r := f.load("all")
	if c := flow(t, r, "alerts", "renewal", "stripe"); c.Records != 2 || c.Paid != 1 || c.Failed != 1 || c.Completion.Percent != nil {
		t.Fatalf("renewal recovery/dedup/rate wrong: %+v", c)
	}
	if c := flow(t, r, "insider", "subscription_start", "stripe"); c.Records != 1 || c.Paid != 0 || c.Completion.Eligible != 0 || c.ReviewTotal != 0 {
		t.Fatalf("subscription binding counted as payment or expired too soon: %+v", c)
	}
	if c := flow(t, r, "alerts", "upgrade", "stripe"); c.Records != 1 || c.Paid != 1 {
		t.Fatal("upgrade double counted")
	}
	if reasons(r)["verified_renewal_failure"] != 1 || reasons(r)["renewal_unpaid_observation"] != 1 {
		t.Fatal("lost failure evidence distinction", r.Reviews)
	}
	for _, c := range r.Flows {
		if c.Kind == "purchase" || c.Product == "shop" {
			t.Fatal("subscription order counted again", c)
		}
	}
	if r.Reviews[0].Reason != "verified_renewal_failure" {
		t.Fatal("verified failures buried below review candidates")
	}
	// Recovered settlement removes the failure even if the old observation remains.
	invoice(alerts, "alerts.repository-slots", "in_failed", 30*time.Minute)
	if reasons(f.load("alerts"))["verified_renewal_failure"] != 0 {
		t.Fatal("settled renewal still fails")
	}
}

func TestRefundsAndFilteredReviewCap(t *testing.T) {
	f := fixture(t)
	order := f.order("service", "stripe", "paid", "original-payment", time.Hour)
	_, attempt := f.purchase("insider.article", order, "article", "accepted", true)
	f.exec(`INSERT INTO refunds VALUES($1,$2,'stripe','re_same','succeeded',$3,$3)`, uuid.NewString(), order, f.now.Add(-time.Minute))
	f.exec(`INSERT INTO service_payment_refunds VALUES('stripe','re_same',$1,$2,$2)`, attempt, f.now.Add(-time.Minute))
	for range 55 {
		f.order("merch", "opennode", "pending", "", time.Hour)
	}
	f.order("service", "stripe", "pending", "", time.Hour) // Unclassified service orders remain visible.
	r := f.load("all")
	if c := flow(t, r, "insider", "refund", "stripe"); c.Records != 1 || c.Paid != 1 {
		t.Fatal("refund duplicated")
	}
	if c := flow(t, r, "insider", "purchase", "stripe"); c.Paid != 1 || c.Refunded != 1 {
		t.Fatal("refund erased payment")
	}
	if len(r.Reviews) != IssueLimit || !r.ReviewsTruncated || r.ReviewsTotal != 56 {
		t.Fatalf("review bounds wrong: %d %d", len(r.Reviews), r.ReviewsTotal)
	}
	filtered := f.load("other")
	if len(filtered.Reviews) != 1 || filtered.ReviewsTotal != 1 || filtered.ReviewsTruncated {
		t.Fatal("filter applied after truncation")
	}
}
