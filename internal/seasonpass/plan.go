// Package seasonpass owns the published season-pass contract. Prices and
// allowances come from this catalog, never from checkout fields.
package seasonpass

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

const ProductCode = "seasonpass.2027"
const Year = 2027
const TermsVersion = "2027-season-pass-v2"

var ErrPlan = errors.New("choose an available season pass")

type Plan struct {
	Key, Name                                           string
	PriceCents                                          int64
	Tickets, FriendTickets, GuestTickets                int
	Merch, Recognition, EarlyRecordings, VIP, Challenge bool
	Insider, Alerts, Canvas, MerchDiscount, Antarctica  bool
}

func Plans() []Plan {
	return []Plan{
		{Key: "seasonal", Name: "Seasonal", PriceCents: 119900, Tickets: 3, Insider: true, Alerts: true, Canvas: true, MerchDiscount: true},
		{Key: "all-season", Name: "All-Season", PriceCents: 179900, Tickets: 5, Insider: true, Alerts: true, Canvas: true, MerchDiscount: true, FriendTickets: 5, Merch: true, Recognition: true, EarlyRecordings: true},
		{Key: "patron", Name: "Patron", PriceCents: 349900, Tickets: 5, Insider: true, Alerts: true, Canvas: true, MerchDiscount: true, FriendTickets: 8, GuestTickets: 5, Merch: true, Recognition: true, EarlyRecordings: true, VIP: true, Challenge: true, Antarctica: true},
	}
}
func Lookup(key string) (Plan, error) {
	for _, p := range Plans() {
		if p.Key == key {
			return p, nil
		}
	}
	return Plan{}, ErrPlan
}
func Rank(key string) int {
	for i, p := range Plans() {
		if p.Key == key {
			return i + 1
		}
	}
	return 0
}
func Price(from, to, provider string) (int64, error) {
	p, e := Lookup(to)
	if e != nil {
		return 0, e
	}
	amount := p.PriceCents
	if from != "" {
		f, e := Lookup(from)
		if e != nil || Rank(from) >= Rank(to) {
			return 0, ErrPlan
		}
		amount -= f.PriceCents
	}
	switch provider {
	case "stripe":
		return (amount*105 + 99) / 100, nil
	case "opennode":
		return amount, nil
	default:
		return 0, ErrPlan
	}
}
func Period() (time.Time, time.Time) {
	return time.Date(Year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(Year+1, 1, 1, 0, 0, 0, 0, time.UTC)
}

//go:embed catalog_terms.txt
var Terms string

func (p Plan) PriceDollars() int64 { return p.PriceCents / 100 }

// Offer visibility and sales state are independent of purchased benefits.
type Offer struct {
	Plan
	Visible bool
	Paused  bool
}
type Catalog struct {
	Paused bool
	Offers []Offer
}

func DefaultCatalog() Catalog {
	c := Catalog{Paused: true}
	for _, p := range Plans() {
		c.Offers = append(c.Offers, Offer{Plan: p, Visible: true})
	}
	return c
}
func (c Catalog) Offer(key string) (Offer, error) {
	for _, o := range c.Offers {
		if o.Key == key {
			return o, nil
		}
	}
	return Offer{}, ErrPlan
}
func (c Catalog) Available(key string) (Plan, error) {
	o, e := c.Offer(key)
	if e != nil || c.Paused || o.Paused || !o.Visible {
		return Plan{}, ErrPlan
	}
	return o.Plan, nil
}
func (c Catalog) VisiblePlans() []Offer {
	out := []Offer{}
	for _, o := range c.Offers {
		if o.Visible {
			o.Paused = o.Paused || c.Paused
			out = append(out, o)
		}
	}
	return out
}
func (c Catalog) HasSales() bool {
	for _, o := range c.Offers {
		if _, e := c.Available(o.Key); e == nil {
			return true
		}
	}
	return false
}
func (c Catalog) Validate() error {
	if len(c.Offers) != 3 {
		return fmt.Errorf("keep all three season-pass tiers")
	}
	for i, o := range c.Offers {
		if o.Key != Plans()[i].Key || strings.TrimSpace(o.Name) == "" || len([]rune(o.Name)) > 60 || o.PriceCents < 100 || o.PriceCents > 10000000 || o.PriceCents%100 != 0 || o.Tickets < 1 || o.Tickets > 100 || o.FriendTickets < 0 || o.FriendTickets > 100 || o.GuestTickets < 0 || o.GuestTickets > o.Tickets {
			return fmt.Errorf("check tier names, whole-dollar prices and ticket counts (1–100)")
		}
		if i > 0 && o.PriceCents <= c.Offers[i-1].PriceCents {
			return fmt.Errorf("each higher tier must have a higher price")
		}
	}
	return nil
}
func UpgradePrice(from *Plan, to Plan, provider string) (int64, error) {
	amount := to.PriceCents
	if from != nil {
		if Rank(from.Key) >= Rank(to.Key) || !to.Includes(*from) {
			return 0, ErrPlan
		}
		amount -= from.PriceCents
	}
	if amount <= 0 {
		return 0, ErrPlan
	}
	switch provider {
	case "stripe":
		return (amount*105 + 99) / 100, nil
	case "opennode":
		return amount, nil
	}
	return 0, ErrPlan
}

// An upgrade may add benefits, but cannot take away the buyer's earlier contract.
func (p Plan) Includes(old Plan) bool {
	return p.Tickets >= old.Tickets && p.FriendTickets >= old.FriendTickets && p.GuestTickets >= old.GuestTickets &&
		(!old.Insider || p.Insider) && (!old.Alerts || p.Alerts) && (!old.Canvas || p.Canvas) && (!old.MerchDiscount || p.MerchDiscount) &&
		(!old.Merch || p.Merch) && (!old.Recognition || p.Recognition) && (!old.EarlyRecordings || p.EarlyRecordings) &&
		(!old.VIP || p.VIP) && (!old.Challenge || p.Challenge) && (!old.Antarctica || p.Antarctica)
}
func (p Plan) Benefit(key string) bool {
	switch key {
	case "canvas":
		return p.Canvas
	case "merch-discount":
		return p.MerchDiscount
	case "exclusive-merch", "merch":
		return p.Merch
	case "recognition":
		return p.Recognition
	case "early-recordings":
		return p.EarlyRecordings
	case "vip-dinner":
		return p.VIP
	case "hackathon-challenge":
		return p.Challenge
	case "antarctica":
		return p.Antarctica
	}
	return false
}

// Valuations follow the published comparison's average standard ticket price.
func (p Plan) ValueCents(benefit string) int64 {
	switch benefit {
	case "tickets":
		return int64(p.Tickets) * 46060
	case "insider":
		if p.Insider {
			return 21000
		}
	case "alerts":
		if p.Alerts {
			return 18000
		}
	case "canvas":
		if p.Canvas {
			return int64(p.Tickets) * 4900
		}
	case "friends":
		return int64(p.FriendTickets) * 9212
	case "guests":
		return int64(p.GuestTickets) * 46060
	case "vip":
		if p.VIP {
			return 50000
		}
	case "antarctica":
		if p.Antarctica {
			return 50100
		}
	case "total":
		var total int64
		for _, k := range []string{"tickets", "insider", "alerts", "canvas", "friends", "guests", "vip", "antarctica"} {
			total += p.ValueCents(k)
		}
		return total
	}
	return 0
}
func (p Plan) ValueDollars(key string) int64 { return (p.ValueCents(key) + 99) / 100 }

func (p Plan) BenefitLabels() []string {
	out := []string{}
	for _, b := range []struct {
		yes   bool
		label string
	}{{p.Insider, "2027 Insider Edition subscription"}, {p.Alerts, "2027 bitcoin++ alerts 50-bundle"}, {p.Canvas, "Exclusive Event Canvas"}, {p.MerchDiscount, "10% merch discount"}, {p.Merch, "Exclusive Season Pass Merch"}, {p.Recognition, "Booklet and website recognition"}, {p.EarlyRecordings, "Early recording premieres"}, {p.VIP, "VIP Dinner Invitations"}, {p.Challenge, "One hackathon challenge (prize paid separately)"}, {p.Antarctica, "3% off Antarctica bunks"}} {
		if b.yes {
			out = append(out, b.label)
		}
	}
	if p.FriendTickets > 0 {
		out = append(out, fmt.Sprintf("%d × 20%%-off +1 tickets", p.FriendTickets))
	}
	if p.GuestTickets > 0 {
		out = append(out, fmt.Sprintf("%d included +1 passes", p.GuestTickets))
	}
	return out
}
