package handlers

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/types"
)

func TestShopCheckoutDetailsFromRequestPreservesAndNormalizesValues(t *testing.T) {
	form := url.Values{
		"name":                       {"  Satoshi Nakamoto  "},
		"email":                      {"  SATOSHI@EXAMPLE.COM "},
		"fulfillment":                {"pickup"},
		"address1":                   {"  1 Genesis Block "},
		"postal_code":                {" 12345 "},
		"country":                    {" us "},
		"payment_method":             {"card"},
		"shipping_rate_id":           {" service-123 "},
		"shipping_rate_amount_cents": {" 725 "},
		"pickup_conf_id":             {" conference-123 "},
	}
	r := httptest.NewRequest("POST", "/shop/checkout", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	details := shopCheckoutDetailsFromRequest(r, "fallback@example.com")
	if details.Name != "Satoshi Nakamoto" || details.Email != "satoshi@example.com" {
		t.Fatalf("contact details = %#v", details)
	}
	if details.Fulfillment != "pickup" || details.PaymentMethod != "card" {
		t.Fatalf("checkout choices = %#v", details)
	}
	if details.ShippingRateID != "service-123" {
		t.Fatalf("shipping rate = %q", details.ShippingRateID)
	}
	if details.ShippingRateAmountCents != 725 {
		t.Fatalf("shipping rate amount = %d", details.ShippingRateAmountCents)
	}
	if details.PickupConferenceID != "conference-123" {
		t.Fatalf("pickup conference = %q", details.PickupConferenceID)
	}
	if details.Address1 != "1 Genesis Block" || details.PostalCode != "12345" || details.Country != "US" {
		t.Fatalf("shipping details = %#v", details)
	}
}

func TestShopEventPickupClosesWithTicketSales(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.October, 1, 11, 0, 0, 0, loc)
	cutoff := time.Date(2026, time.October, 10, 5, 0, 0, 0, loc)
	conf := &types.Conf{Ref: "berlin", PublicationStatus: "published", StartDate: start,
		Tickets: types.ConfTickets{
			{SalesEndAt: cutoff}, nil, {SalesEndAt: start.AddDate(0, -1, 0)}, {},
		},
	}
	for _, at := range []time.Time{start.AddDate(0, 0, -1), start, cutoff.Add(-time.Second).UTC()} {
		if !shopEventPickupOpenAt(conf, at) {
			t.Fatalf("pickup closed before final ticket deadline: %v", at)
		}
	}
	for _, at := range []time.Time{cutoff, cutoff.Add(time.Second)} {
		if shopEventPickupOpenAt(conf, at) {
			t.Fatalf("pickup open after ticket deadline: %v", at)
		}
	}
	conf.PublicationStatus = "draft"
	if shopEventPickupOpenAt(conf, start) {
		t.Fatal("draft event allows pickup")
	}
	conf.PublicationStatus = "published"
	conf.Tickets = types.ConfTickets{nil, {}}
	if shopEventPickupOpenAt(conf, start) {
		t.Fatal("missing ticket deadlines allow pickup")
	}
	if shopEventPickupOpenAt(nil, start) {
		t.Fatal("nil conference allows pickup")
	}
}

func TestValidateShopPickupSelectionRejectsStaleConference(t *testing.T) {
	conf := &types.Conf{Ref: "current-conference"}
	options := shopDeliveryOptions{PickupConfs: []*types.Conf{conf}}
	if _, err := options.resolve(types.ShopFulfillmentEventPickup, "old-conference"); err == nil {
		t.Fatal("expected stale pickup conference to be rejected")
	}
	if _, err := options.resolve(types.ShopFulfillmentEventPickup, conf.Ref); err != nil {
		t.Fatalf("current pickup conference rejected: %v", err)
	}
}

func TestShopCheckoutDetailsFromRequestUsesSafeDefaults(t *testing.T) {
	r := httptest.NewRequest("POST", "/shop/checkout", nil)
	details := shopCheckoutDetailsFromRequest(r, " Buyer@Example.com ")

	if details.Email != "" || details.Fulfillment != "ship" || details.Country != "US" || details.PaymentMethod != "btc" {
		t.Fatalf("defaults = %#v", details)
	}
}
