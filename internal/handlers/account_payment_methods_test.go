package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/servicestripe"
	"btcpp-web/internal/types"
	"github.com/alexedwards/scs/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stripe/stripe-go/v86"
)

func TestDashboardPaymentMethodsRenewals(t *testing.T) {
	t.Chdir("../..")
	app := &config.AppContext{Env: &types.EnvConfig{}}
	if err := loadTemplates(app); err != nil {
		t.Fatal(err)
	}
	old := servicestripe.Card{Key: "in-use", Brand: "Visa", Last4: "4242", Expiry: "01/32", UsedBy: []string{"Alerts", "Insider Edition"}}
	replacement := servicestripe.Card{Key: "replacement", Brand: "Mastercard", Last4: "1234", Expiry: "02/34", Reusable: true}
	p := paymentMethodsPage{CSRF: "csrf-token", Request: "request-id", Methods: &servicestripe.PaymentMethods{
		Cards:    []servicestripe.Card{old, replacement},
		Renewals: []servicestripe.Renewal{{Name: "Alerts", Key: "billing", Current: "Visa •••• 4242", Status: "Payment needed", Due: "$48.00", Options: []servicestripe.Card{replacement}}},
	}}
	p.setOrigin("https://example.org")
	var buf bytes.Buffer
	if err := app.TemplateCache.ExecuteTemplate(&buf, "dashboard_payment_methods.tmpl", p); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Review $48.00 due on Stripe", "Change renewal card", "Use for Alerts", "Used by Alerts and Insider Edition", "Renewals only", `name="renewal" value="billing"`, `option value="replacement"`} {
		if !strings.Contains(buf.String(), text) {
			t.Error("missing", text)
		}
	}
	if strings.Contains(buf.String(), "in-use") || p.BackURL != "" || p.Path != paymentMethodsPath {
		t.Fatal("unsafe action or return URL")
	}
}

func TestDashboardPaymentMethodsPostgres(t *testing.T) {
	if os.Getenv("BTCPP_POSTGRES_SMOKE") != "1" {
		t.Skip("requires isolated migrated database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	app := &config.AppContext{DB: pool, Env: &types.EnvConfig{Host: "localhost", Port: "8888", StripeKey: "sk_test_fixture"}, Session: scs.New(), Err: log.New(io.Discard, "", 0)}
	t.Chdir("../..")
	if err := loadTemplates(app); err != nil {
		t.Fatal(err)
	}
	person, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{person, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO people(id,name) VALUES($1,'Card owner')`, id); err != nil {
			t.Fatal(err)
		}
		defer pool.Exec(ctx, `DELETE FROM people WHERE id=$1`, id)
		if _, err := pool.Exec(ctx, `INSERT INTO person_emails(person_id,email,verified_at,is_primary) VALUES($1,$2,now(),true)`, id, id+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	var calls, detaches atomic.Int32
	var attached, busy, unknownSubscription atomic.Bool
	customer := "cus_" + person
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		write := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/customers":
			if r.PostFormValue("metadata[account_id]") != person {
				t.Error("wrong account")
			}
			write(&stripe.Customer{ID: customer, Metadata: map[string]string{"account_id": person, "customer_request": r.PostFormValue("metadata[customer_request]")}})
		case "GET /v1/customers/" + customer:
			write(&stripe.Customer{ID: customer})
		case "POST /v1/checkout/sessions":
			if r.PostFormValue("customer") != customer || r.PostFormValue("mode") != "setup" || r.PostFormValue("payment_method_data[allow_redisplay]") != "always" || r.PostFormValue("setup_intent_data[metadata][consent]") != "shared-checkout-v1" || r.PostFormValue("success_url") != "http://localhost:8888/dashboard/payment-methods?from=alerts" || r.PostFormValue("cancel_url") != r.PostFormValue("success_url") || r.Header.Get("Idempotency-Key") == "" {
				t.Error("invalid card setup", r.PostForm)
			}
			write(&stripe.CheckoutSession{ID: "cs_setup", Customer: &stripe.Customer{ID: customer}, Mode: "setup", Status: "open", ClientReferenceID: r.PostFormValue("client_reference_id"), Metadata: map[string]string{"account_id": person}, URL: "https://checkout.stripe.com/c/pay/cs_setup"})
		case "GET /v1/customers/" + customer + "/payment_methods":
			if attached.Load() {
				write(&stripe.PaymentMethodList{Data: []*stripe.PaymentMethod{{ID: "pm_card", Type: "card", AllowRedisplay: "always", Customer: &stripe.Customer{ID: customer}, Card: &stripe.PaymentMethodCard{Brand: "visa", Last4: "4242", ExpMonth: 9, ExpYear: 2099}}}})
			} else {
				io.WriteString(w, `{"data":[]}`)
			}
		case "GET /v1/subscriptions":
			if r.URL.Query().Get("customer") != customer {
				t.Error("missing owner filter")
			}
			if unknownSubscription.Load() {
				write(&stripe.SubscriptionList{Data: []*stripe.Subscription{{ID: "sub_pending", Customer: &stripe.Customer{ID: customer}, DefaultPaymentMethod: &stripe.PaymentMethod{ID: "pm_card"}}}})
			} else {
				io.WriteString(w, `{"data":[]}`)
			}
		case "GET /v1/invoices":
			if r.URL.Query().Get("customer") != customer {
				t.Error("missing invoice filter")
			}
			if busy.Load() {
				io.WriteString(w, `{"data":[{"id":"in_due"}]}`)
			} else {
				io.WriteString(w, `{"data":[]}`)
			}
		case "POST /v1/payment_methods/pm_card/detach":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Error("missing removal key")
			}
			detaches.Add(1)
			attached.Store(false)
			write(&stripe.PaymentMethod{ID: "pm_card", Type: "card"})
		default:
			t.Error("unexpected provider call", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	previous := stripe.GetBackend(stripe.APIBackend)
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(provider.URL), HTTPClient: provider.Client()}))
	defer stripe.SetBackend(stripe.APIBackend, previous)
	call := func(id string, form url.Values, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", paymentMethodsPath+"?from=alerts", nil)
		if form != nil {
			req = httptest.NewRequest("POST", paymentMethodsPath+"?from=alerts", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		session, err := app.Session.Load(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(session)
		if id != "" {
			if err := auth.LoginPerson(app, req, id, auth.MethodPassword); err != nil {
				t.Fatal(err)
			}
		}
		app.Session.Put(session, authMethodsCSRFKey, "token")
		w := httptest.NewRecorder()
		DashboardPaymentMethods(w, req, app)
		if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d, want %d, %.200s", w.Code, want, w.Body.String())
		}
		return w
	}
	call("", nil, 303)
	if w := call(person, nil, 200); !strings.Contains(w.Body.String(), "No cards yet") {
		t.Error("missing empty state")
	}
	form := url.Values{"action": {"add"}, "csrf": {"bad"}, "request": {uuid.NewString()}}
	call(person, form, 403)
	form.Set("csrf", "token")
	call(person, form, 400)
	if calls.Load() != 0 {
		t.Fatal("created a customer before consent")
	}
	form.Set("consent", "yes")
	form.Set("customer", "cus_injected")
	form.Set("return_url", "https://example.org")
	if w := call(person, form, 303); w.Header().Get("Location") != "https://checkout.stripe.com/c/pay/cs_setup" {
		t.Fatal("setup URL")
	}
	attached.Store(true)
	page := call(person, nil, 200).Body.String()
	for _, want := range []string{"Visa", "4242", "09/99", "Back to Alerts billing", "Saved for checkout"} {
		if !strings.Contains(page, want) {
			t.Error("missing", want)
		}
	}
	if strings.Contains(page, customer) || strings.Contains(page, "pm_card") {
		t.Error("exposed provider IDs")
	}
	match := regexp.MustCompile(`name="card" value="([a-f0-9]+)"`).FindStringSubmatch(page)
	if match == nil {
		t.Fatal("missing card selector")
	}
	remove := url.Values{"action": {"remove"}, "csrf": {"token"}, "card": {match[1]}, "request": {uuid.NewString()}}
	call(person, remove, 400)
	remove.Set("confirm", "yes")
	call(other, remove, 409)
	unknownSubscription.Store(true)
	call(person, remove, 409)
	unknownSubscription.Store(false)
	busy.Store(true)
	call(person, remove, 409)
	if detaches.Load() != 0 {
		t.Fatal("detached a protected card")
	}
	busy.Store(false)
	if w := call(person, remove, 303); w.Header().Get("Location") != paymentMethodsPath+"?from=alerts" {
		t.Error("unexpected redirect")
	}
	call(person, remove, 409)
	if detaches.Load() != 1 {
		t.Fatal("removal count", detaches.Load())
	}
}
