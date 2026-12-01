package handlers

import (
	"fmt"
	"strconv"

	"btcpp-web/internal/seasonpass"
)

type seasonLandingCard struct {
	seasonpass.Offer
	PreviousName, Description, Difference string
	Benefits                              []string
	AntarcticaCallout                     bool
}

type seasonLanding struct {
	Cards        []seasonLandingCard
	ShowUpgrades bool
}

func seasonDollars(dollars int64) string {
	s := strconv.FormatInt(dollars, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "$" + s
}

func (c seasonLandingCard) PriceText() string { return seasonDollars(c.PriceDollars()) }
func (c seasonLandingCard) ValueText(key string) string {
	return seasonDollars(c.ValueDollars(key))
}

// Only describe a tier as including the previous tier when the current catalog
// actually guarantees that. Admins may edit each tier's benefits independently.
func (p *SeasonPassPage) Landing() seasonLanding {
	v := seasonLanding{ShowUpgrades: len(p.Offers) > 1}
	for i, offer := range p.Offers {
		card := seasonLandingCard{Offer: offer, Description: "A year of possibilities."}
		switch offer.Key {
		case "all-season":
			card.Description = "Stay close to what’s being built."
		case "patron":
			card.Description = "Bring someone. Back the builders."
		}
		previous := seasonpass.Plan{}
		if i > 0 {
			prior := p.Offers[i-1].Plan
			if amount, err := seasonpass.UpgradePrice(&prior, offer.Plan, "opennode"); err == nil {
				previous = prior
				card.PreviousName = prior.Name
				card.Difference = seasonDollars(amount / 100)
			} else {
				v.ShowUpgrades = false
			}
		}
		add := func(include bool, label string) {
			if include {
				card.Benefits = append(card.Benefits, label)
			}
		}
		add(offer.Insider && !previous.Insider, "1 year bitcoin++ Insider Edition Sub")
		add(offer.Alerts && !previous.Alerts, "bitcoin++ alerts 50-bundle")
		add(offer.MerchDiscount && !previous.MerchDiscount, "10% off merch")
		add(offer.Canvas && !previous.Canvas, "Exclusive Event Canvas · Event pickup")
		add(offer.Merch && !previous.Merch, "Exclusive Season Pass Merch · Event pickup")
		add(offer.GuestTickets > previous.GuestTickets, fmt.Sprintf("+1 Passes · %d guest tickets total, one per event", offer.GuestTickets))
		add(offer.VIP && !previous.VIP, "VIP Dinner Invitations")
		friendLabel := fmt.Sprintf("%d × 20%%-off +1 Tickets", offer.FriendTickets)
		if previous.FriendTickets > 0 {
			friendLabel += " total"
		}
		add(offer.FriendTickets > previous.FriendTickets, friendLabel)
		add(offer.EarlyRecordings && !previous.EarlyRecordings, "Early premieres of event recordings")
		add(offer.Recognition && !previous.Recognition, "Your name in event booklets + recognition on the website")
		add(offer.Challenge && !previous.Challenge, "Create one hackathon challenge · Prize funded separately")
		card.AntarcticaCallout = offer.Antarctica && !previous.Antarctica
		v.Cards = append(v.Cards, card)
	}
	return v
}
