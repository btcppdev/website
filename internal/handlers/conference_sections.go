package handlers

import (
	"strings"

	"btcpp-web/internal/types"
)

// Intro copy and city maps do not mean a venue has been selected.
func conferenceHasVenue(conf *types.Conf) bool {
	if conf == nil {
		return false
	}
	switch strings.Join(strings.Fields(strings.ToLower(conf.Venue)), " ") {
	case "", "tbd", "tba", "to be determined", "to be announced", "venue tbd", "location tbd":
		return false
	default:
		return true
	}
}

func (p *ConfPage) HasSpeakers() bool {
	return len(p.FeaturedSpeakers) > 0 || len(p.CommunitySpeakers) > 0
}

// Hotel cards require an image. Filter before limiting so an incomplete
// recommendation cannot hide a complete one or leave an empty section.
func (p *ConfPage) VisibleHotels() []*types.Hotel {
	var hotels []*types.Hotel
	for _, hotel := range p.Hotels {
		if hotel != nil && strings.TrimSpace(hotel.Img) != "" {
			hotels = append(hotels, hotel)
			if len(hotels) == 3 {
				break
			}
		}
	}
	return hotels
}
