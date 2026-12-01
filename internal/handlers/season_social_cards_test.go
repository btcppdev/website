package handlers

import (
	"bytes"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/imgproc"
	"btcpp-web/internal/types"
)

func TestSeasonPassSocialCardDestinations(t *testing.T) {
	app := antarcticaTestTemplates(t)
	card, err := loadSiteSocialCard(app, "passes", "")
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := imgproc.RenderSiteSocialCardHTML(card)
	if err != nil {
		t.Fatal(err)
	}
	if len(card.Images) != 5 {
		t.Fatalf("want five destinations, got %d", len(card.Images))
	}
	for _, want := range []string{"Europe", "Eindhoven", "Latin America", "Florianópolis", "USA", "Nashville", "Africa", "Nairobi", "Asia", "Location TBD"} {
		if !bytes.Contains(rendered, []byte(want)) {
			t.Fatalf("missing destination: %s", want)
		}
	}
	for _, unwanted := range []string{"$1199", "$1799", "$3499", "All-Season", "Patron", "Antarctica", "season-offers"} {
		if bytes.Contains(rendered, []byte(unwanted)) {
			t.Fatalf("unexpected pricing or destination: %s", unwanted)
		}
	}
}

func TestConferenceSocialCardUsesEditionTagline(t *testing.T) {
	app := &config.AppContext{Env: &types.EnvConfig{Host: "localhost", Port: "8154"}}
	card := conferenceSocialCard(app, &types.Conf{Tag: "euro27", Desc: "bitcoin++ europe", Tagline: "cryptography edition"})
	if card.Title != "europe" || card.TitleSuffix != "cryptography edition" {
		t.Fatalf("event title lost its edition: %q / %q", card.Title, card.TitleSuffix)
	}
}

// Opt-in visual review. These are design fixtures, not published event records.
// Run the local site on port 8154 so bundled illustrations resolve.
func TestSeasonConferenceCardPreviews(t *testing.T) {
	dir := os.Getenv("SEASON_CARD_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set SEASON_CARD_PREVIEW_DIR to render the review gallery")
	}
	t.Chdir(findRepoRoot(t))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	app := &config.AppContext{Env: &types.EnvConfig{Host: "127.0.0.1", Port: "8154"}}
	type preview struct {
		name, label string
		card        imgproc.SiteSocialCard
	}
	previews := []preview{{"season-passes", "2027 season passes", seasonPassSocialCard(app)}}
	for _, conf := range []struct {
		tag, name, edition, dates, location, image, symbol string
		price                                              uint
	}{
		{"euro27", "Europe", "cryptography edition", "April 8–10, 2027", "Eindhoven, The Netherlands", "https://btcpp.nyc3.digitaloceanspaces.com/events/6e5c6ae7-c84b-4ee4-bde5-1cec7a4e808f/leading/ead7c580eb047313e052.png", "€", 295},
		{"latam27", "Latin America", "", "April 29–May 1, 2027", "Florianópolis, Brazil", "/static/img/floripa27/ghibli.png", "$", 199},
		{"usa27", "USA", "", "July 12–15, 2027", "Nashville, Tennessee", "/static/img/na27/ghibli.png", "$", 295},
		{"africa27", "Africa", "", "October 28–30, 2027", "Nairobi, Kenya", "/static/img/nairobi27/ghibli.png", "$", 199},
		{"asia27", "Asia", "", "November 18–20, 2027 (tentative)", "Location TBD", "/static/img/thai27/ghibli.png", "$", 199},
	} {
		c := &types.Conf{Tag: conf.tag, Desc: "bitcoin++ " + conf.name, Tagline: conf.edition, DateDesc: conf.dates, Location: conf.location, LeadingImageURL: conf.image, Tickets: []*types.ConfTicket{{BasePrice: conf.price, Symbol: conf.symbol, Max: 250, SalesEndAt: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)}}}
		card := conferenceSocialCard(app, c)
		// The review runs without Spaces credentials. Use this known public
		// artwork directly, without changing the production image allowlist.
		if conf.tag == "euro27" {
			card.Images = []string{conf.image}
		}
		previews = append(previews, preview{conf.tag, conf.name + " · conference", card})
	}
	long := conferenceSocialCard(app, &types.Conf{Tag: "dev26", Desc: "bitcoin++ A longer conference name, a longer technical edition", DateDesc: "September 23–25, 2027", Location: "A longer city name, Country", Venue: "Conference venue"})
	previews = append(previews, preview{"long-name", "Long title · artwork", long})
	program := conferenceSocialCard(app, &types.Conf{Tag: "berlin26", Desc: "bitcoin++ Berlin, hacking edition", DateDesc: "September 25–26, 2026", Location: "Berlin, Germany"})
	program.SponsorLogos = []string{siteSocialCardImageURL(app, "/static/img/sponsors/nydig_dark.svg"), siteSocialCardImageURL(app, "/static/img/sponsors/vinteum.png"), siteSocialCardImageURL(app, "/static/img/sponsors/unchained.svg")}
	program.SponsorNames = []string{"NYDIG", "Vinteum", "Unchained"}
	previews = append(previews, preview{"conference-sponsors", "Multiple images & sponsor watermarks · layout example", program})
	var index strings.Builder
	index.WriteString(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>bitcoin++ unfurl review</title><style>*{box-sizing:border-box}body{margin:0;background:#f9f6ee;color:#343638;font:16px system-ui,sans-serif;padding:40px}main{max-width:1320px;margin:auto}h1{font-size:38px;letter-spacing:-.04em;margin:0 0 12px}p{max-width:850px;line-height:1.6;color:#696a65}a{color:#965000}.gallery{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:32px;margin-top:36px}.gallery article:first-child{grid-column:1/-1;max-width:1000px}.gallery img{width:100%;height:auto;border:1px solid #dcd6ca;display:block}h2{font-size:19px;font-weight:500;margin:0 0 12px}@media(max-width:750px){body{padding:20px}.gallery{grid-template-columns:1fr}}</style></head><body><main><h1>Season passes &amp; conference unfurls</h1><p>The five destinations of the 2027 season, brought together through their event artwork. Individual conference cards lead with the illustration, event name and location.</p><div class="gallery">`)
	for _, p := range previews {
		body, err := imgproc.RenderSiteSocialCardHTML(p.card)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p.name+".html"), body, 0644); err != nil {
			t.Fatal(err)
		}
		jpeg, err := imgproc.MakeSiteSocialCardJPEG(p.card)
		if err != nil {
			t.Fatalf("%s: %v", p.name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, p.name+".jpg"), jpeg, 0644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&index, `<article><h2>%s</h2><a href="%s.jpg"><img src="%s.jpg?v=%s" width="1200" height="630" alt="%s"></a></article>`, html.EscapeString(p.label), p.name, p.name, imgproc.SiteSocialCardID(p.card), html.EscapeString(p.label))
	}
	index.WriteString(`</div></main></body></html>`)
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(index.String()), 0644); err != nil {
		t.Fatal(err)
	}
}
