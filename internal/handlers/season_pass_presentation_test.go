package handlers

import (
	"testing"

	"btcpp-web/external/getters"
	"btcpp-web/internal/seasonpass"
)

func TestSeasonCheckoutChoicesPreservePurchasedCredit(t *testing.T) {
	catalog := seasonpass.DefaultCatalog()
	catalog.Paused = false
	owned := catalog.Offers[0].Plan
	owned.PriceCents = 100000 // A purchased snapshot predating the current price.
	p := &SeasonPassPage{Pass: &getters.SeasonPass{Plan: owned}, Offers: catalog.VisiblePlans()}
	choices := p.CheckoutChoices()
	if len(choices) != 2 || choices[0].Key != "all-season" || choices[0].Price != "$799" {
		t.Fatalf("expected upgrade credit from the purchased snapshot: %+v", choices)
	}
	p.Offers[1].Paused = true
	p.Offers[2].Visible = false
	if choices = p.CheckoutChoices(); len(choices) != 0 {
		t.Fatalf("paused or hidden options offered: %+v", choices)
	}
}

func TestSeasonCheckoutUpsellRequiresSuperset(t *testing.T) {
	catalog := seasonpass.DefaultCatalog()
	catalog.Paused = false
	p := &SeasonPassPage{Plan: catalog.Offers[0].Plan, Offers: catalog.VisiblePlans()}
	if next := p.NextCheckoutOffer(); next == nil || next.Key != "all-season" || next.Difference != "$600" {
		t.Fatalf("unexpected upgrade suggestion: %+v", next)
	}
	// Admins can remove benefits. Do not describe a change as an upgrade if
	// the newly selected tier would lose something the buyer is choosing.
	p.Offers[1].Canvas = false
	p.Offers[2].Paused = true
	if next := p.NextCheckoutOffer(); next != nil {
		t.Fatalf("suggested a tier that loses benefits: %+v", next)
	}
}
