package servicestripe

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"btcpp-web/internal/servicebilling"
	"github.com/stripe/stripe-go/v86"
)

func TestSavedCardCheckoutOptions(t *testing.T) {
	for _, mode := range []string{"payment", "subscription", "setup"} {
		for _, id := range []string{"", "cus_returning"} {
			t.Run(mode+"/"+id, func(t *testing.T) {
				ref := CustomerRef{ID: id}
				p := &stripe.CheckoutSessionParams{Mode: stripe.String(mode)}
				if err := ref.Apply(p, "reader@example.test"); err != nil {
					t.Fatal(err)
				}
				if id == "" || mode == "setup" {
					if p.SavedPaymentMethodOptions != nil || p.CustomText != nil {
						t.Fatal("added an offer to a legacy checkout or a subscription card update")
					}
					return
				}
				opts := p.SavedPaymentMethodOptions
				if opts == nil || stripe.StringValue(opts.PaymentMethodSave) != "enabled" ||
					!reflect.DeepEqual(opts.AllowRedisplayFilters, stripe.StringSlice([]string{"always"})) ||
					opts.PaymentMethodRemove != nil {
					t.Fatal("missing opt-in or unsafe redisplay policy")
				}
				if p.CustomerEmail != nil || stripe.StringValue(p.Customer) != id || p.PaymentIntentData != nil || p.PaymentMethodData != nil {
					t.Fatal("customer or payment method override")
				}
				if p.CustomText == nil || p.CustomText.Submit == nil {
					t.Fatal("missing saved-card explanation")
				}
				msg := stripe.StringValue(p.CustomText.Submit.Message)
				if !strings.Contains(msg, "Insider Edition") || !strings.Contains(msg, "Alerts") ||
					strings.Contains(msg, "renewals") != (mode == "subscription") {
					t.Fatal("wrong saved-card explanation", msg)
				}
			})
		}
	}
}

func TestStripeCustomerCreationEvidence(t *testing.T) {
	for _, tc := range []string{"valid", "test customer", "unrelated", "wrong request", "deleted", "invalid id"} {
		t.Run(tc, func(t *testing.T) {
			create := CreateCustomer(func(p *stripe.CustomerParams) (*stripe.Customer, error) {
				if stripe.StringValue(p.IdempotencyKey) != "btcpp-customer:request" || stripe.StringValue(p.Email) != "reader@example.test" {
					t.Fatal("not using frozen customer request")
				}
				c := &stripe.Customer{ID: "cus_test", Livemode: true, Metadata: p.Metadata}
				switch tc {
				case "test customer":
					c.Livemode = false
				case "unrelated":
					c.Metadata["account_id"] = "other"
				case "wrong request":
					c.Metadata["customer_request"] = "other"
				case "deleted":
					c.Deleted = true
				case "invalid id":
					c.ID = "pm_card"
				}
				return c, nil
			})
			ref, err := create.Create(context.Background(), "request", "person", "reader@example.test", true)
			if (err == nil) != (tc == "valid") {
				t.Fatal(ref, err)
			}
		})
	}
}

func TestStripeCustomerSessionMismatch(t *testing.T) {
	in := insiderIntent(servicebilling.InsiderAnnualProduct)
	in.Customer = CustomerRef{ID: "cus_person"}
	ctx := context.Background()
	s := &stripe.CheckoutSession{ID: "cs_test", Mode: "subscription", Status: "open", ClientReferenceID: in.ID, Metadata: map[string]string{"checkout_intent": in.ID, "account_id": in.PersonID, "product": in.ProductCode}, Customer: &stripe.Customer{ID: "cus_other"}, Created: in.CreatedAt.Unix(), URL: "https://checkout.stripe.com/c/pay/cs_test", ExpiresAt: in.CreatedAt.Unix() + 3600}
	c := CheckoutClient{
		Create:   func(*stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) { return s, nil },
		Retrieve: func(string, *stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) { return s, nil },
		List: func(*stripe.CheckoutSessionListParams) (*stripe.CheckoutSessionList, error) {
			return &stripe.CheckoutSessionList{Data: []*stripe.CheckoutSession{s}}, nil
		},
	}
	for _, ref := range []string{"", s.ID} {
		if id, url, err := c.Open(ctx, in, ref, in.CreatedAt); err != ErrCheckout || id != "" || url != "" {
			t.Fatal("customer mismatch returned a link", err)
		}
	}
	if _, err := c.FindExistingCheckout(ctx, in); err != ErrCheckout {
		t.Fatal("recovered a different customer's checkout", err)
	}
	c.Live = true
	c.Create = func(*stripe.CheckoutSessionParams) (*stripe.CheckoutSession, error) {
		t.Fatal("cross-mode provider call")
		return nil, nil
	}
	if _, _, err := c.Open(ctx, in, "", in.CreatedAt); err != ErrCheckout {
		t.Fatal("mode mismatch", err)
	}
}
