package handlers

import (
	"btcpp-web/internal/artwork"
	"btcpp-web/internal/config"
	"btcpp-web/internal/imgproc"
)

type seasonPassDestination struct {
	Name, City, Image, Dates string
}

func seasonPassDestinations(app *config.AppContext) []seasonPassDestination {
	// These are the five announced season destinations, not every event that
	// might be redeemable. Antarctica is excluded from this collection.
	art := make(map[string]string)
	dates := make(map[string]string)
	if app.DB != nil {
		if confs, err := cachedConfs(app); err == nil {
			for _, conf := range confs {
				if conf != nil && conf.IsPublished() {
					dates[conf.Tag] = conf.DateDesc
					if image := conferenceArtwork(conf, "leading"); image != artwork.Placeholder {
						art[conf.Tag] = siteSocialCardImageURL(app, image)
					}
				}
			}
		} else if app.Err != nil {
			app.Err.Printf("season pass artwork: %v", err)
		}
	}
	var destinations []seasonPassDestination
	for _, destination := range []struct{ tag, name, city, image, dates string }{
		{"euro27", "Europe", "Eindhoven", "/static/img/ams27/ghibli.png", "April 8–10"},
		{"latam27", "Latin America", "Florianópolis", "/static/img/floripa27/ghibli.png", "April 29–May 1"},
		{"usa27", "USA", "Nashville", "/static/img/na27/ghibli.png", "July 13–15"},
		{"africa27", "Africa", "Nairobi", "/static/img/nairobi27/ghibli.png", "October 28–30"},
		{"asia27", "Asia", "Location TBD", "/static/img/thai27/ghibli.png", "November 18–20 · Tentative"},
	} {
		image := art[destination.tag]
		if image == "" {
			image = destination.image
		}
		date := dates[destination.tag]
		if date == "" {
			date = destination.dates
		}
		destinations = append(destinations, seasonPassDestination{Name: destination.name, City: destination.city, Image: image, Dates: date})
	}
	return destinations
}

func seasonPassSocialCard(app *config.AppContext) imgproc.SiteSocialCard {
	card := imgproc.SiteSocialCard{
		Kind: "passes", Title: "A year at the", TitleSuffix: "frontier.",
		Subtitle: "Five events. One season.", EventDate: "2027",
		AccentColor: "#DB7900", TextColor: "#ffffff",
		Footer: "btcpp.dev/passes",
	}
	for _, destination := range seasonPassDestinations(app) {
		card.Images = append(card.Images, destination.Image)
		card.ImageLabels = append(card.ImageLabels, destination.Name)
		card.ImageSublabels = append(card.ImageSublabels, destination.City)
	}
	return normalizeSiteSocialCard(app, card)
}
