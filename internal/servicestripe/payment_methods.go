package servicestripe

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"btcpp-web/internal/servicebilling"

	"github.com/stripe/stripe-go/v86"
)

var ErrCardChange = errors.New("payment settings changed or the card is in use")

// The profile is a live view. Provider IDs and hosted invoice links never go
// into the rendered HTML. A form selects an option from a fresh, owned list.
type Card struct {
	Key, Brand, Last4, Expiry         string
	Reusable, Expired, InvoiceDefault bool
	UsedBy                            []string
	id                                string
}

type Renewal struct {
	Key, Name, Current, Status, Due string
	ChangePending                   bool
	Options                         []Card
	binding                         Binding
	state                           SubscriptionState
	invoiceURL                      string
}

type PaymentMethods struct {
	Cards    []Card
	Renewals []Renewal
}

type PaymentAccount struct {
	CustomerRef
	Person   string
	Bindings []Binding
}

func optionKey(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

// StartCardSetup runs only after explicit consent on the account form. Setup
// attaches the card to this customer without changing any invoice defaults.
func (a PaymentAccount) StartCardSetup(ctx context.Context, client *stripe.Client, request, back string) (string, error) {
	if request == "" {
		return "", ErrCardChange
	}
	if _, err := a.customer(ctx, client); err != nil {
		return "", err
	}
	meta := map[string]string{"account_id": a.Person, "purpose": "profile-card", "consent": "shared-checkout-v1", "request": request}
	p := &stripe.CheckoutSessionCreateParams{
		Mode: stripe.String("setup"), Customer: stripe.String(a.ID),
		PaymentMethodTypes: stripe.StringSlice([]string{"card"}),
		PaymentMethodData:  &stripe.CheckoutSessionCreatePaymentMethodDataParams{AllowRedisplay: stripe.String("always")},
		ClientReferenceID:  stripe.String(request), Metadata: meta,
		SetupIntentData: &stripe.CheckoutSessionCreateSetupIntentDataParams{Metadata: meta},
		CustomText: &stripe.CheckoutSessionCreateCustomTextParams{Submit: &stripe.CheckoutSessionCreateCustomTextSubmitParams{
			Message: stripe.String("Save this card for future bitcoin++ purchases. You’ll confirm each purchase and choose separately whether to use this card for renewals."),
		}},
		SuccessURL: stripe.String(back), CancelURL: stripe.String(back),
	}
	p.SetIdempotencyKey("profile-card:" + a.Person + ":" + request)
	s, err := client.V1CheckoutSessions.Create(ctx, p)
	if err != nil {
		return "", err
	}
	if !a.Matches(s) || s.Mode != "setup" || s.Status != "open" || s.ClientReferenceID != request || s.Metadata["account_id"] != a.Person || !strings.HasPrefix(s.ID, "cs_") || !hostedURL(s.URL, "checkout.stripe.com") {
		return "", ErrCardChange
	}
	return s.URL, nil
}

func hostedURL(raw, host string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host == host && u.User == nil && u.Path != ""
}

func (a PaymentAccount) customer(ctx context.Context, client *stripe.Client) (*stripe.Customer, error) {
	if !customerID.MatchString(a.ID) || a.Person == "" {
		return nil, ErrCardChange
	}
	customer, err := client.V1Customers.Retrieve(ctx, a.ID, nil)
	if err != nil {
		return nil, err
	}
	if customer == nil || customer.Deleted || customer.ID != a.ID || customer.Livemode != a.Live || (customer.Metadata["account_id"] != "" && customer.Metadata["account_id"] != a.Person) {
		return nil, ErrCardChange
	}
	return customer, nil
}

func (a PaymentAccount) Load(ctx context.Context, client *stripe.Client, now time.Time) (*PaymentMethods, error) {
	out := &PaymentMethods{}
	if a.ID == "" && len(a.Bindings) == 0 {
		return out, nil
	}
	customer, err := a.customer(ctx, client)
	if err != nil {
		return nil, err
	}
	var fallback string
	if settings := customer.InvoiceSettings; settings != nil && settings.DefaultPaymentMethod != nil {
		fallback = settings.DefaultPaymentMethod.ID
	}
	list := &stripe.CustomerListPaymentMethodsParams{Customer: stripe.String(a.ID), Type: stripe.String("card")}
	list.Limit = stripe.Int64(100)
	for method, err := range client.V1Customers.ListPaymentMethods(ctx, list).All(ctx) {
		if err != nil {
			return nil, err
		}
		if method == nil || method.Customer == nil || method.Customer.ID != a.ID || method.Livemode != a.Live || method.Type != "card" || !strings.HasPrefix(method.ID, "pm_") || method.Card == nil {
			return nil, ErrCardChange
		}
		c := method.Card
		if len(c.Last4) != 4 || c.ExpMonth < 1 || c.ExpMonth > 12 || c.ExpYear < 2000 || c.ExpYear > 9999 {
			return nil, ErrCardChange
		}
		brand := strings.ToUpper(string(c.Brand))
		switch c.Brand {
		case "visa":
			brand = "Visa"
		case "mastercard":
			brand = "Mastercard"
		case "amex":
			brand = "American Express"
		case "discover":
			brand = "Discover"
		}
		expires := time.Date(int(c.ExpYear), time.Month(c.ExpMonth)+1, 1, 0, 0, 0, 0, time.UTC)
		out.Cards = append(out.Cards, Card{id: method.ID, Key: optionKey(a.Person, a.ID, method.ID), Brand: brand, Last4: c.Last4,
			Expiry: fmt.Sprintf("%02d/%02d", c.ExpMonth, c.ExpYear%100), Expired: !now.Before(expires),
			Reusable: method.AllowRedisplay == "always", InvoiceDefault: method.ID == fallback})
	}
	for _, b := range a.Bindings {
		if b.PersonID != a.Person || b.CustomerID != a.ID || b.Live != a.Live || !strings.HasPrefix(b.SubscriptionID, "sub_") {
			return nil, ErrSubscription
		}
		p := &stripe.SubscriptionRetrieveParams{}
		p.AddExpand("items.data.price.product")
		p.AddExpand("latest_invoice")
		sub, err := client.V1Subscriptions.Retrieve(ctx, b.SubscriptionID, p)
		if err != nil {
			return nil, err
		}
		if err = out.addRenewal(sub, b, fallback); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// A subscription override takes precedence over the customer's invoice
// default. A legacy default_source also takes precedence over that default.
func renewalMethod(s *stripe.Subscription, fallback string) string {
	if s.DefaultPaymentMethod != nil {
		return s.DefaultPaymentMethod.ID
	}
	if s.DefaultSource != nil {
		return ""
	}
	return fallback
}

func (m *PaymentMethods) addRenewal(s *stripe.Subscription, b Binding, fallback string) error {
	state, err := VerifySubscription(s, b)
	if err != nil {
		return err
	}
	if s.Status == "canceled" || s.Status == "incomplete_expired" {
		return nil
	}
	current := renewalMethod(s, fallback)
	r := Renewal{binding: b, state: state, Name: "Insider Edition", Current: "No card on file",
		ChangePending: s.PendingUpdate != nil || s.Schedule != nil,
		Key:           optionKey(b.IntentID, b.SubscriptionID, current, state.LatestInvoice, fmt.Sprint(state.PeriodEnd), state.State)}
	if servicebilling.IsAlertsProduct(b.ProductCode) {
		r.Name = "Alerts"
	}
	if current != "" || s.DefaultSource != nil {
		r.Current = "Other payment method"
	}
	switch state.State {
	case "initial_unpaid", "renewal_unpaid":
		r.Status = "Payment needed"
	case "cancelling":
		r.Status = "Cancellation scheduled"
	case "paused":
		r.Status = "Collection paused"
	default:
		r.Status = "Active"
	}
	for i := range m.Cards {
		card := &m.Cards[i]
		if card.id == current {
			card.UsedBy = append(card.UsedBy, r.Name)
			r.Current = card.Brand + " •••• " + card.Last4
		} else if card.Reusable && !card.Expired && !r.ChangePending && state.State != "cancelling" {
			r.Options = append(r.Options, *card)
		}
	}
	// The hosted invoice page handles payment or bank verification. Returning
	// from it cannot mark an invoice paid or grant access.
	inv := s.LatestInvoice
	if inv != nil && inv.Status == "open" && inv.AmountRemaining > 0 &&
		(s.Status == "past_due" || s.Status == "unpaid" || s.Status == "incomplete") {
		period, err := VerifyInvoiceTerms(inv, s.Items.Data[0].Price, b)
		if err == nil && period.TotalCents == inv.AmountRemaining && inv.AmountPaid == 0 && hostedURL(inv.HostedInvoiceURL, "invoice.stripe.com") {
			r.invoiceURL = inv.HostedInvoiceURL
			r.Due = fmt.Sprintf("$%d.%02d", inv.AmountRemaining/100, inv.AmountRemaining%100)
		}
	}
	m.Renewals = append(m.Renewals, r)
	return nil
}

type CardAction struct {
	Action, Card, Renewal, Request string
}

// Apply is called under the account purchase lock with a newly loaded view.
// Only a card and subscription offered in that view can be selected.
func (a PaymentAccount) Apply(ctx context.Context, client *stripe.Client, in CardAction) (string, error) {
	m, err := a.Load(ctx, client, time.Now())
	if err != nil {
		return "", err
	}
	if in.Request == "" {
		return "", ErrCardChange
	}
	key := "profile-" + in.Action + ":" + a.Person + ":" + in.Request
	if in.Action == "remove" {
		for _, c := range m.Cards {
			if c.Key == in.Card && len(c.UsedBy) == 0 {
				return "", a.removeUnused(ctx, client, c, key)
			}
		}
	}
	for _, r := range m.Renewals {
		if r.Key != in.Renewal {
			continue
		}
		if in.Action == "pay" && r.invoiceURL != "" {
			return r.invoiceURL, nil
		}
		if in.Action != "assign" {
			return "", ErrCardChange
		}
		for _, c := range r.Options {
			if c.Key != in.Card {
				continue
			}
			p := &stripe.SubscriptionUpdateParams{DefaultPaymentMethod: stripe.String(c.id)}
			p.SetIdempotencyKey(key)
			p.AddExpand("items.data.price.product")
			s, err := client.V1Subscriptions.Update(ctx, r.binding.SubscriptionID, p)
			if err != nil {
				return "", err
			}
			after, err := VerifySubscription(s, r.binding)
			if err != nil || s.DefaultPaymentMethod == nil || s.DefaultPaymentMethod.ID != c.id || after.PeriodEnd != r.state.PeriodEnd || after.PeriodStart != r.state.PeriodStart || after.CancelAtPeriodEnd != r.state.CancelAtPeriodEnd || after.CancelAt != r.state.CancelAt {
				return "", ErrCardChange
			}
			return "", nil
		}
	}
	return "", ErrCardChange
}

// Detaching a Stripe method is irreversible. Also check subscriptions that
// have not reached our ledger yet and invoices that could still collect.
func (a PaymentAccount) removeUnused(ctx context.Context, client *stripe.Client, c Card, key string) error {
	var fallback string
	if c.InvoiceDefault {
		fallback = c.id
	}
	for s, err := range client.V1Subscriptions.List(ctx, &stripe.SubscriptionListParams{Customer: stripe.String(a.ID)}).All(ctx) {
		if err != nil {
			return err
		}
		if s == nil || s.Customer == nil || s.Customer.ID != a.ID || s.Livemode != a.Live || renewalMethod(s, fallback) == c.id || s.Schedule != nil || s.PendingUpdate != nil {
			return ErrCardChange
		}
	}
	for _, status := range []string{"open", "draft"} {
		p := &stripe.InvoiceListParams{Customer: stripe.String(a.ID), Status: stripe.String(status)}
		p.Limit = stripe.Int64(1)
		invoices := client.V1Invoices.List(ctx, p)
		if err := invoices.Err(); err != nil {
			return err
		}
		if len(invoices.Data()) > 0 {
			return ErrCardChange
		}
	}
	p := &stripe.PaymentMethodDetachParams{}
	p.SetIdempotencyKey(key)
	detached, err := client.V1PaymentMethods.Detach(ctx, c.id, p)
	if err != nil {
		return err
	}
	if detached == nil || detached.Livemode != a.Live || detached.ID != c.id || detached.Customer != nil {
		return ErrCardChange
	}
	return nil
}
