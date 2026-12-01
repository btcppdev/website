package handlers

import (
	"strings"
	"testing"

	"btcpp-web/internal/seasonpass"
)

func TestSeasonPassLandingReflectsCatalogEdits(t *testing.T) {
	catalog := seasonpass.DefaultCatalog()
	catalog.Offers[1].Visible = false
	catalog.Offers[2].Name = "Builder circle"
	catalog.Offers[2].PriceCents = 389900
	catalog.Offers[2].FriendTickets = 12
	p := SeasonPassPage{Offers: catalog.VisiblePlans()}
	view := p.Landing()
	if len(view.Cards) != 2 || !view.ShowUpgrades {
		t.Fatal("hidden tier should be absent from cards and upgrade chart", view)
	}
	card := view.Cards[1]
	if card.Name != "Builder circle" || card.PriceText() != "$3,899" || card.Difference != "$2,700" || card.PreviousName != "Seasonal" {
		t.Fatal("card uses stale catalog data", card)
	}
	if !strings.Contains(strings.Join(card.Benefits, "\n"), "12 × 20%-off +1 Tickets") || !card.Paused {
		t.Fatal("edited allowances or global sales pause missing", card)
	}
}

func TestSeasonPassLandingDoesNotPromiseRemovedBenefits(t *testing.T) {
	catalog := seasonpass.DefaultCatalog()
	catalog.Offers[1].Insider = false
	p := SeasonPassPage{Offers: catalog.VisiblePlans()}
	view := p.Landing()
	card := view.Cards[1]
	if view.ShowUpgrades || card.PreviousName != "" {
		t.Fatal("must not promise all lower-tier benefits or an invalid upgrade", view)
	}
	labels := strings.Join(card.Benefits, "\n")
	if strings.Contains(labels, "Insider") || !strings.Contains(labels, "alerts 50-bundle") {
		t.Fatal("standalone benefit list does not match edited tier", labels)
	}
}
