package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/servicestripe"
	"github.com/stripe/stripe-go/v86"
)

// Assert on the serialized Stripe API request from both product adapters.
func checkSavedCardOptions(t *testing.T, form url.Values) {
	t.Helper()
	if form.Get("saved_payment_method_options[payment_method_save]") != "enabled" ||
		!strings.Contains(form.Get("custom_text[submit][message]"), "Insider Edition and Alerts") {
		t.Error("missing the hosted save option or cross-service explanation")
	}
	var filters []string
	for key, values := range form {
		if strings.HasPrefix(key, "saved_payment_method_options[allow_redisplay_filters]") {
			filters = append(filters, values...)
		}
		if strings.Contains(key, "setup_future_usage") || strings.Contains(key, "[allow_redisplay]") ||
			strings.Contains(key, "payment_method_remove") {
			t.Errorf("unexpected payment method override %q", key)
		}
	}
	if len(filters) != 1 || filters[0] != "always" {
		t.Errorf("unexpected card redisplay filters %v", filters)
	}
}

func TestInsiderOneOffSavedCardCheckout(t *testing.T) {
	attempt := &getters.ServicePaymentAttempt{ID: "attempt", TotalCents: 500, CanCreateCharge: true, Customer: servicestripe.CustomerRef{ID: "cus_reader"}}
	quote := getters.ServiceQuote{Provider: "stripe", TotalCents: 500, Name: "Article", ExpiresAt: time.Now().Add(45 * time.Minute)}
	req := insiderCheckoutRequest{SuccessURL: "https://insider.btcpp.dev/success", CancelURL: "https://insider.btcpp.dev/cancel"}
	purchase := &getters.ServicePurchase{OrderID: "order", BuyerEmail: "reader@example.test"}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/checkout/sessions" || r.Header.Get("Idempotency-Key") != attempt.ID {
			t.Error("unexpected Stripe request", r.Method, r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if r.Form.Get("mode") != "payment" || r.Form.Get("customer") != "cus_reader" || r.Form.Has("customer_email") {
			t.Error("missing shared customer on Insider payment")
		}
		checkSavedCardOptions(t, r.Form)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "cs_article", "mode": "payment", "status": "open", "currency": "usd", "amount_total": 500,
			"url": "https://checkout.stripe.com/c/pay/cs_article", "customer": r.Form.Get("customer"),
			"metadata": map[string]string{
				"checkout-kind":      r.Form.Get("metadata[checkout-kind]"),
				"service-attempt-id": r.Form.Get("metadata[service-attempt-id]"),
				"service-order-id":   r.Form.Get("metadata[service-order-id]"),
			},
		})
	}))
	defer provider.Close()
	backend, key := stripe.GetBackend(stripe.APIBackend), stripe.Key
	stripe.SetBackend(stripe.APIBackend, stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(provider.URL), HTTPClient: provider.Client()}))
	stripe.Key = "sk_test_local_fixture"
	defer func() { stripe.SetBackend(stripe.APIBackend, backend); stripe.Key = key }()
	dest, id, err := startInsiderProviderCheckout(nil, req, quote, purchase, attempt)
	if err != nil || id != "cs_article" || dest != "https://checkout.stripe.com/c/pay/cs_article" {
		t.Fatal("one-time checkout failed", err)
	}
}

func TestInsiderStripeDestinationCustomer(t *testing.T) {
	attempt := &getters.ServicePaymentAttempt{ID: "attempt", TotalCents: 500, Customer: servicestripe.CustomerRef{ID: "cus_reader", Live: true}}
	for _, tc := range []string{"valid", "no customer", "other customer", "different mode", "other order", "other attempt", "other amount", "other URL", "other session"} {
		t.Run(tc, func(t *testing.T) {
			s := &stripe.CheckoutSession{ID: "cs_article", Mode: "payment", Status: "open", Currency: "usd", AmountTotal: 500, URL: "https://checkout.stripe.com/c/pay/cs_article", Livemode: true, Customer: &stripe.Customer{ID: "cus_reader"}, Metadata: map[string]string{"checkout-kind": "service", "service-attempt-id": "attempt", "service-order-id": "order"}}
			a := *attempt
			switch tc {
			case "no customer":
				s.Customer = nil
			case "other customer":
				s.Customer.ID = "cus_other"
			case "different mode":
				s.Livemode = false
			case "other order":
				s.Metadata["service-order-id"] = "other"
			case "other attempt":
				s.Metadata["service-attempt-id"] = "other"
			case "other amount":
				s.AmountTotal++
			case "other URL":
				s.URL = "https://example.test/"
			case "other session":
				a.Reference = "cs_other"
			}
			url, id, err := insiderStripeDestination(s, &a, "order")
			if tc == "valid" {
				if err != nil || url != s.URL || id != s.ID {
					t.Error("valid checkout", err)
				}
			} else if err == nil || url != "" || id != "" {
				t.Error("mismatched checkout returned")
			}
		})
	}
}
