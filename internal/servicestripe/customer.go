package servicestripe

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v86"
)

type CreateCustomer func(*stripe.CustomerParams) (*stripe.Customer, error)

// CustomerRef is the server-selected customer frozen at first submission.
// Existing sessions created with customer_email have no customer snapshot.
type CustomerRef struct {
	ID   string
	Live bool
}

var customerID = regexp.MustCompile(`^cus_[a-zA-Z0-9_-]+$`)

func IsLiveKey(key string) bool {
	return strings.HasPrefix(key, "sk_live_") || strings.HasPrefix(key, "rk_live_")
}

func (ref CustomerRef) Matches(s *stripe.CheckoutSession) bool {
	return ref.ID == "" || (s != nil && s.Livemode == ref.Live && s.Customer != nil && s.Customer.ID == ref.ID)
}

func (ref CustomerRef) Apply(p *stripe.CheckoutSessionParams, email string) error {
	if ref.ID == "" {
		// A pre-profile retry must keep its original Stripe parameters.
		p.CustomerEmail = stripe.String(email)
		return nil
	}
	if !customerID.MatchString(ref.ID) {
		return ErrCheckout
	}
	p.Customer = stripe.String(ref.ID)
	if p.AutomaticTax != nil && stripe.BoolValue(p.AutomaticTax.Enabled) {
		p.CustomerUpdate = &stripe.CheckoutSessionCustomerUpdateParams{Address: stripe.String("auto")}
	}
	// Checkout records the buyer's choice. A card retained for renewals
	// alone has limited redisplay permission and must stay out of this list.
	switch stripe.StringValue(p.Mode) {
	case "subscription", "payment":
		p.SavedPaymentMethodOptions = &stripe.CheckoutSessionSavedPaymentMethodOptionsParams{
			PaymentMethodSave:     stripe.String("enabled"),
			AllowRedisplayFilters: stripe.StringSlice([]string{"always"}),
		}
		message := "Save your card to use it again in bitcoin++ Insider Edition and Alerts. You’ll confirm each new purchase."
		if stripe.StringValue(p.Mode) == "subscription" {
			message = "This card will be used for renewals. You can also save it for future bitcoin++ purchases in Insider Edition and Alerts. You’ll confirm each new purchase."
		}
		p.CustomText = &stripe.CheckoutSessionCustomTextParams{
			Submit: &stripe.CheckoutSessionCustomTextSubmitParams{Message: stripe.String(message)},
		}
	}
	return nil
}

// Create makes the same request after a crash or a lost response. Stripe
// customer metadata is evidence for reconciliation, never an identity lookup.
func (create CreateCustomer) Create(ctx context.Context, request, person, email string, live bool) (CustomerRef, error) {
	if create == nil {
		return CustomerRef{}, ErrCheckout
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	p := &stripe.CustomerParams{
		Email:    stripe.String(email),
		Metadata: map[string]string{"account_id": person, "customer_request": request},
	}
	p.Context = ctx
	p.SetIdempotencyKey("btcpp-customer:" + request)
	c, err := create(p)
	if err != nil {
		return CustomerRef{}, err
	}
	if c == nil || c.Deleted || c.Livemode != live || !customerID.MatchString(c.ID) || c.Metadata["account_id"] != person || c.Metadata["customer_request"] != request {
		return CustomerRef{}, ErrCheckout
	}
	return CustomerRef{ID: c.ID, Live: live}, nil
}
