package servicestripe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v86"
)

func profileSubscription(b Binding, price *stripe.Price, inv *stripe.Invoice) *stripe.Subscription {
	return &stripe.Subscription{
		ID: b.SubscriptionID, Customer: &stripe.Customer{ID: b.CustomerID}, Status: "active",
		Metadata:      map[string]string{"account_id": b.PersonID, "checkout_intent": b.IntentID, "product": b.ProductCode},
		Items:         &stripe.SubscriptionItemList{Data: []*stripe.SubscriptionItem{{Price: price, Quantity: b.Quantity, CurrentPeriodStart: inv.Lines.Data[0].Period.Start, CurrentPeriodEnd: inv.Lines.Data[0].Period.End}}},
		LatestInvoice: inv,
	}
}

func TestProfileCardInvoiceRecovery(t *testing.T) {
	for _, tc := range []string{"past due", "unpaid", "initial", "paid", "incorrect amount", "another subscription", "other customer", "different mode", "unsafe link", "user info", "proration", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			inv, price, b := insiderInvoice(t, "insider.membership.monthly")
			inv.Status = "open"
			inv.AmountPaid = 0
			inv.AmountRemaining = inv.Total
			inv.HostedInvoiceURL = "https://invoice.stripe.com/i/abc"
			s := profileSubscription(b, price, inv)
			s.Status = "past_due"
			switch tc {
			case "unpaid":
				s.Status = "unpaid"
			case "initial":
				s.Status = "incomplete"
				inv.BillingReason = "subscription_create"
			case "paid":
				inv.Status = "paid"
			case "incorrect amount":
				inv.AmountRemaining++
			case "another subscription":
				inv.Parent.SubscriptionDetails.Subscription.ID = "sub_other"
			case "other customer":
				inv.Customer.ID = "cus_other"
			case "different mode":
				inv.Livemode = true
			case "unsafe link":
				inv.HostedInvoiceURL = "https://invoice.stripe.com.example.org/invoice"
			case "user info":
				inv.HostedInvoiceURL = "https://example.org@invoice.stripe.com/invoice"
			case "proration":
				inv.Lines.Data[0].Parent.SubscriptionItemDetails.Proration = true
			case "canceled":
				s.Status = "canceled"
			}
			m := &PaymentMethods{}
			if err := m.addRenewal(s, b, ""); err != nil {
				t.Fatal(err)
			}
			valid := tc == "past due" || tc == "unpaid" || tc == "initial"
			got := len(m.Renewals) == 1 && m.Renewals[0].Due == "$23.10" && m.Renewals[0].invoiceURL == "https://invoice.stripe.com/i/abc"
			if got != valid {
				t.Fatal("incorrect recovery action", m.Renewals)
			}
		})
	}
}

func TestProfileCardAssignment(t *testing.T) {
	ctx := context.Background()
	inv, p, b := invoiceFixture(t)
	alerts := profileSubscription(b, p, inv)
	alerts.Status = "past_due"
	inv.Status, inv.AmountPaid, inv.AmountRemaining = "open", 0, inv.Total
	inv.HostedInvoiceURL = "https://invoice.stripe.com/i/alerts"
	inv2, p2, b2 := insiderInvoice(t, "insider.membership.monthly")
	b2.SubscriptionID = "sub_two"
	b2.IntentID = "intent_two"
	insider := profileSubscription(b2, p2, inv2)
	insider.DefaultPaymentMethod = &stripe.PaymentMethod{ID: "pm_old"}
	account := PaymentAccount{CustomerRef: CustomerRef{ID: b.CustomerID}, Person: b.PersonID, Bindings: []Binding{b, b2}}
	var updated, wrongOwner, wrongMode atomic.Bool
	var changes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/customers/cus_test":
			write(&stripe.Customer{ID: b.CustomerID, Livemode: wrongMode.Load(), InvoiceSettings: &stripe.CustomerInvoiceSettings{DefaultPaymentMethod: &stripe.PaymentMethod{ID: "pm_old"}}})
		case "GET /v1/customers/cus_test/payment_methods":
			if r.URL.Query().Get("type") != "card" {
				t.Error("unfiltered listing")
			}
			cards := []*stripe.PaymentMethod{}
			for _, id := range []string{"pm_old", "pm_new", "pm_expired", "pm_limited"} {
				c := &stripe.PaymentMethod{ID: id, Customer: &stripe.Customer{ID: b.CustomerID}, Type: "card", AllowRedisplay: "always", Card: &stripe.PaymentMethodCard{Brand: "visa", Last4: "4242", ExpMonth: 5, ExpYear: 2099}}
				if id == "pm_expired" {
					c.Card.ExpYear = 2020
				}
				if id == "pm_limited" {
					c.AllowRedisplay = "limited"
				}
				if wrongOwner.Load() {
					c.Customer.ID = "cus_foreign"
				}
				cards = append(cards, c)
			}
			write(&stripe.PaymentMethodList{Data: cards})
		case "GET /v1/subscriptions/sub_two":
			write(insider)
		case "POST /v1/subscriptions/sub_test", "GET /v1/subscriptions/sub_test":
			if r.Method == "POST" {
				if r.PostFormValue("default_payment_method") != "pm_new" || r.Header.Get("Idempotency-Key") == "" {
					t.Error("wrong assignment")
				}
				for field := range r.PostForm {
					if field != "default_payment_method" && !strings.HasPrefix(field, "expand") {
						t.Error("unexpected subscription edit", field)
					}
				}
				changes.Add(1)
				updated.Store(true)
			}
			s := *alerts
			if updated.Load() {
				s.DefaultPaymentMethod = &stripe.PaymentMethod{ID: "pm_new"}
			}
			write(&s)
		default:
			t.Error("unexpected request", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := stripe.NewClient("sk_test_mock", stripe.WithBackends(&stripe.Backends{API: stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{URL: stripe.String(server.URL), HTTPClient: server.Client()})}))
	load := func() *PaymentMethods {
		m, err := account.Load(ctx, client, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := load()
	if len(m.Cards) != 4 || len(m.Cards[0].UsedBy) != 2 || len(m.Renewals) != 2 || len(m.Renewals[0].Options) != 1 || m.Renewals[0].Options[0].Key != m.Cards[1].Key {
		t.Fatal("renewal and card permissions", m)
	}
	pay := CardAction{Action: "pay", Renewal: m.Renewals[0].Key, Request: "pay-1"}
	if next, err := account.Apply(ctx, client, pay); err != nil || next != inv.HostedInvoiceURL || changes.Load() != 0 {
		t.Fatal("expected verified hosted invoice without a charge", err)
	}
	change := CardAction{Action: "assign", Card: m.Cards[1].Key, Renewal: m.Renewals[0].Key, Request: "assign-1"}
	for _, bad := range []CardAction{
		{Action: "pay", Renewal: m.Renewals[1].Key, Request: "paid"},
		{Action: "remove", Card: m.Cards[0].Key, Request: "remove"},
		{Action: "assign", Renewal: change.Renewal, Card: m.Cards[2].Key, Request: "expired"},
		{Action: "assign", Renewal: change.Renewal, Card: m.Cards[3].Key, Request: "limited"},
		{Action: "assign", Renewal: change.Renewal, Card: "pm_new", Request: "raw-id"},
		{Action: "assign", Renewal: "other", Card: change.Card, Request: "other"},
	} {
		if _, err := account.Apply(ctx, client, bad); err != ErrCardChange {
			t.Fatal("accepted invalid change", bad, err)
		}
	}
	if _, err := account.Apply(ctx, client, change); err != nil {
		t.Fatal(err)
	}
	if _, err := account.Apply(ctx, client, change); err != ErrCardChange || changes.Load() != 1 {
		t.Fatal("stale form applied again", err)
	}
	m = load()
	if len(m.Cards[0].UsedBy) != 1 || m.Cards[0].UsedBy[0] != "Insider Edition" || len(m.Cards[1].UsedBy) != 1 || m.Cards[1].UsedBy[0] != "Alerts" {
		t.Fatal("other subscription changed", m.Cards)
	}
	wrongOwner.Store(true)
	if _, err := account.Load(ctx, client, time.Now()); err == nil {
		t.Fatal("foreign card")
	}
	wrongOwner.Store(false)
	wrongMode.Store(true)
	if _, err := account.Load(ctx, client, time.Now()); err == nil {
		t.Fatal("cross-mode customer")
	}
}
