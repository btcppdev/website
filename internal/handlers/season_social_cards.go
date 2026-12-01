package handlers

import (
	"btcpp-web/internal/artwork"
	"btcpp-web/internal/config"
	"btcpp-web/internal/imgproc"
)

func seasonPassSocialCard(app *config.AppContext) imgproc.SiteSocialCard {
	card := imgproc.SiteSocialCard{
		Kind: "passes", Title: "A year at the", TitleSuffix: "frontier.",
		Subtitle: "Five events. One season.", EventDate: "2027",
		AccentColor: "#DB7900", TextColor: "#ffffff",
		Footer: "btcpp.dev/passes",
	}
	// These are the five announced season destinations, not every event that
	// might be redeemable. In particular, Antarctica is not part of this card.
	art := make(map[string]string)
	if app.DB != nil {
		if confs, err := cachedConfs(app); err == nil {
			for _, conf := range confs {
				if conf != nil && conf.IsPublished() {
					if image := conferenceArtwork(conf, "leading"); image != artwork.Placeholder {
						art[conf.Tag] = siteSocialCardImageURL(app, image)
					}
				}
			}
		} else if app.Err != nil {
			app.Err.Printf("season pass artwork: %v", err)
		}
	}
	for _, destination := range []struct{ tag, name, city, image string }{
		{"euro27", "Europe", "Eindhoven", "/static/img/ams27/ghibli.png"},
		{"latam27", "LatAm", "Florianópolis", "/static/img/floripa27/ghibli.png"},
		{"usa27", "USA", "Nashville", "/static/img/na27/ghibli.png"},
		{"africa27", "Africa", "Nairobi", "/static/img/nairobi27/ghibli.png"},
		{"asia27", "Asia", "Chiang Mai", "/static/img/thai27/ghibli.png"},
	} {
		image := art[destination.tag]
		if image == "" {
			image = destination.image
		}
		card.Images = append(card.Images, image)
		card.ImageLabels = append(card.ImageLabels, destination.name)
		card.ImageSublabels = append(card.ImageSublabels, destination.city)
	}
	return normalizeSiteSocialCard(app, card)
}
