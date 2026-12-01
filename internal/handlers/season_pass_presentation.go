package handlers

import (
	"net/http"
	"net/url"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
)

func prepareSeasonCheckoutPresentation(app *config.AppContext, r *http.Request, page *TixFormPage) {
	page.SeasonOffers = nil
	page.HasSeasonPass = false
	if app == nil || app.DB == nil || page.Conf == nil || page.SponsorCheckout || page.Conf.Tag == "antarctica" || page.Conf.StartDate.Year() != seasonpass.Year {
		return
	}
	if app.Session != nil {
		if id, err := auth.Resolve(r, app); err == nil && id != nil && id.PersonID != "" {
			if pass, err := getters.PersonSeasonPass(app, id.PersonID); err == nil && pass != nil {
				page.HasSeasonPass = true
				return
			}
		}
	}
	page.SeasonOffers = seasonCheckoutOffers(app)
}

func seasonCheckoutOffers(app *config.AppContext) []seasonLandingCard {
	if app == nil || app.DB == nil {
		return nil
	}
	catalog, err := getters.LoadSeasonCatalog(app)
	if err != nil {
		return nil
	}
	var offers []seasonpass.Offer
	for _, o := range catalog.Published.VisiblePlans() {
		if !o.Paused {
			offers = append(offers, o)
		}
	}
	page := SeasonPassPage{Offers: offers}
	return page.Landing().Cards
}

func seasonWalletArtwork(app *config.AppContext) []seasonPassDestination {
	art := seasonPassDestinations(app)
	return []seasonPassDestination{art[0], art[2], art[4]}
}

func homeSeasonPassDestinations(app *config.AppContext) []seasonPassDestination {
	if app == nil || app.DB == nil {
		return nil
	}
	catalog, err := getters.LoadSeasonCatalog(app)
	if err != nil || len(catalog.Published.VisiblePlans()) == 0 {
		return nil
	}
	// A paused catalog can still be explored; hiding every tier removes the ad.
	return seasonPassDestinations(app)
}

func seasonTicketDots(remaining, total int) []bool {
	// Keep very large custom allowances compact; the exact count is always text.
	if total > 20 {
		return nil
	}
	var dots []bool
	for i := 0; i < total; i++ {
		dots = append(dots, i < remaining)
	}
	return dots
}

func seasonPresentationUpgrades(app *config.AppContext, pass *getters.SeasonPass) []SeasonUpgrade {
	if pass == nil {
		return nil
	}
	var upgrades []SeasonUpgrade
	for _, offer := range seasonCheckoutOffers(app) {
		if price, err := seasonpass.UpgradePrice(&pass.Plan, offer.Plan, "opennode"); err == nil {
			upgrades = append(upgrades, SeasonUpgrade{offer.Key, offer.Name, price / 100})
		}
	}
	return upgrades
}

func (p SeasonUpgrade) PriceText() string { return seasonDollars(p.Dollars) }

func (p *SeasonPassPage) CheckoutHref(key string) string {
	q := url.Values{"tier": {key}}
	if p.CheckoutEvent != nil {
		q.Set("event", p.CheckoutEvent.Tag)
	}
	return "/passes/checkout?" + q.Encode()
}

type seasonCheckoutChoice struct {
	Key, Name, Price      string
	Tickets, GuestTickets int
}

func (p *SeasonPassPage) CheckoutChoices() []seasonCheckoutChoice {
	var from *seasonpass.Plan
	if p.Pass != nil {
		from = &p.Pass.Plan
	}
	var choices []seasonCheckoutChoice
	for _, offer := range p.Offers {
		price, err := seasonpass.UpgradePrice(from, offer.Plan, "opennode")
		if offer.Paused || !offer.Visible || err != nil {
			continue
		}
		choices = append(choices, seasonCheckoutChoice{offer.Key, offer.Name, seasonDollars(price / 100), offer.Tickets, offer.GuestTickets})
	}
	return choices
}

func (p *SeasonPassPage) NextCheckoutOffer() *seasonLandingCard {
	for _, offer := range p.Offers {
		if _, err := seasonpass.UpgradePrice(&p.Plan, offer.Plan, "opennode"); offer.Paused || !offer.Visible || err != nil {
			continue
		}
		comparison := SeasonPassPage{Offers: []seasonpass.Offer{{Plan: p.Plan, Visible: true}, offer}}
		card := comparison.Landing().Cards[1]
		return &card
	}
	return nil
}
