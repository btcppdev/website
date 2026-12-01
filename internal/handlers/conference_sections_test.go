package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/gorilla/mux"
)

func TestConferenceOptionalSections(t *testing.T) {
	t.Chdir(findRepoRoot(t))
	app := &config.AppContext{Env: &types.EnvConfig{}}
	if err := loadTemplates(app); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                               string
		populate                           func(*ConfPage)
		venue, speakers, hotels, committee bool
	}{
		{name: "empty"},
		{name: "venue placeholder", populate: func(p *ConfPage) { p.Conf.Venue = " To Be Determined " }},
		{name: "venue tbd", populate: func(p *ConfPage) { p.Conf.Venue = "TBD" }},
		{name: "venue tba", populate: func(p *ConfPage) { p.Conf.Venue = "TBA" }},
		{name: "venue selected", venue: true, populate: func(p *ConfPage) { p.Conf.Venue = "Community House -- Masil" }},
		{name: "featured speaker", speakers: true, populate: func(p *ConfPage) {
			p.FeaturedSpeakers = []*types.Speaker{{Name: "Ada", Photo: "ada.avif"}}
		}},
		{name: "community speaker", speakers: true, populate: func(p *ConfPage) {
			p.CommunitySpeakers = []*types.Speaker{{Name: "Sam", Photo: "sam.avif"}}
		}},
		{name: "incomplete hotel", populate: func(p *ConfPage) {
			p.Hotels = []*types.Hotel{nil, {Name: "Hotel without artwork"}, {Name: "Blank artwork", Img: " "}}
		}},
		{name: "hotel without venue", hotels: true, populate: func(p *ConfPage) {
			p.Hotels = []*types.Hotel{nil, {}, {}, {Name: "Recommended hotel", Img: "hotel.avif", URL: "https://example.test/hotel"}}
		}},
		{name: "committee without speakers", committee: true, populate: func(p *ConfPage) {
			p.SteeringCommittee = []*types.ConferenceCommitteeMember{{Speaker: &types.Speaker{Name: "Committee member", Photo: "member.avif"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := &ConfPage{Conf: &types.Conf{
				Tag: "seoul", Desc: "Seoul", Location: "Seoul, South Korea",
				StartDate:  time.Now().AddDate(1, 0, 0),
				VenueTitle: "Venue", VenueBody: "Venue announcement coming soon.",
				MapEmbedURL: "https://www.google.com/maps?q=Seoul&output=embed",
			}}
			if tc.populate != nil {
				tc.populate(page)
			}
			for _, lang := range []string{"en", "ko"} {
				request := mux.SetURLVars(httptest.NewRequest("GET", "/seoul", nil), map[string]string{"locale": lang})
				out := httptest.NewRecorder()
				if err := renderLocalizedConference(out, request, app, "conf/generic.tmpl", page); err != nil {
					t.Fatal(err)
				}
				body := out.Body.String()
				for _, check := range []struct {
					marker string
					want   bool
				}{
					{`id="venue"`, tc.venue}, {`href="#venue"`, tc.venue}, {`seoul#venue"`, tc.venue},
					{`id="speakers"`, tc.speakers}, {`seoul#speakers"`, tc.speakers}, {`href="/seoul/speakers"`, tc.speakers},
					{`id="hotels"`, tc.hotels}, {`id="steering-committee"`, tc.committee},
				} {
					if got := strings.Contains(body, check.marker); got != check.want {
						t.Errorf("%s %s present=%v, want %v", lang, check.marker, got, check.want)
					}
				}
				if !tc.venue && strings.Contains(body, `class="rebrand-map"`) {
					t.Error("city map created a venue section")
				}
				if tc.hotels && !strings.Contains(body, "Recommended hotel") {
					t.Error("incomplete hotels hid a complete recommendation")
				}
			}
		})
	}
}
