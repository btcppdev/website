package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/eventplan"
	"btcpp-web/internal/types"
	"github.com/gorilla/mux"
)

func TestEventTrackPublicRendering(t *testing.T) {
	t.Chdir("../..")
	app := &config.AppContext{Env: &types.EnvConfig{}}
	if err := loadTemplates(app); err != nil {
		t.Fatal(err)
	}
	track := &types.EventTrack{ID: "track", ConferenceTag: "event", Slug: "payments", Name: "Payments", Description: "Better payments", Color: "#DB7900", Status: "published", SponsorAvailability: "open"}
	render := func(name string, value any) string {
		t.Helper()
		var b bytes.Buffer
		if err := app.TemplateCache.ExecuteTemplate(&b, name, value); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if body := render("event_track_overview", []*types.EventTrack{}); strings.TrimSpace(body) != "" {
		t.Fatal("event without tracks displays a track section", body)
	}
	if body := render("event_track_select", map[string]any{"Tracks": []*types.EventTrack{}, "Selected": ""}); strings.TrimSpace(body) != "" {
		t.Fatal("event without tracks displays an empty track selector", body)
	}
	if body := render("event_track_select", map[string]any{"Tracks": []*types.EventTrack{}, "Selected": "existing"}); !strings.Contains(body, `value="existing" selected`) {
		t.Fatal("hidden assigned track was lost from the edit form", body)
	}
	body := render("event_track_overview", []*types.EventTrack{track})
	if !strings.Contains(body, "Looking for a sponsor") || !strings.Contains(body, "/sponsor?event=event&amp;track=payments") {
		t.Fatal(body)
	}
	track.ArtworkURL = "/static/img/tracks/security.svg"
	body = render("event_track_overview", []*types.EventTrack{track})
	if !strings.Contains(body, `src="/static/img/tracks/security.svg"`) || strings.Contains(body, `src="/static/img/tracks/payments.svg"`) {
		t.Fatal("track cards ignored artwork override")
	}
	track.Status = "draft"
	if strings.TrimSpace(render("event_track_badge", track)) != "" {
		t.Fatal("draft badge visible")
	}
	track.Status = "published"
	track.SponsorshipID = "pending"
	body = render("event_track_sponsor", track)
	if strings.Contains(body, "Sponsor this track") || !strings.Contains(body, "Sponsorship reserved") {
		t.Fatal(body)
	}
	track.SponsorConfirmed = true
	track.Sponsor = &types.Org{Name: "Example sponsor", LogoLight: "https://example.test/logo.svg"}
	body = render("event_tracks.tmpl", EventTrackPage{Conf: &types.Conf{Tag: "event", Desc: "Test event"}, Track: track, Tracks: []*types.EventTrack{track}})
	if !strings.Contains(body, `src="/static/img/tracks/security.svg"`) {
		t.Fatal("track landing page ignored artwork override")
	}
	if !strings.Contains(body, `alt="Example sponsor"`) || strings.Contains(body, "Looking for a sponsor") || !strings.Contains(body, "Sessions will be announced here") {
		t.Fatal("wrong sponsor page")
	}
}

func TestEventTracksOptional(t *testing.T) {
	app := wizardTestApp(t)
	c := context.Background()
	var key string
	if err := app.DB.QueryRow(c, `SELECT gen_random_uuid()::text`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	tag := "no-tracks-" + key[:8]
	conf, err := getters.CreatePlannedEvent(app, eventplan.Basics{Tag: tag, Name: "Event without tracks", Edition: "global", Timezone: "UTC"}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM conferences WHERE id=$1`, conf) })
	tracks, err := getters.ListEventTracks(app, conf)
	if err != nil || len(tracks) != 0 {
		t.Fatal("new events must start without tracks", tracks, err)
	}
	if _, err := app.DB.Exec(c, `UPDATE conferences SET publication_status='published',active=true WHERE id=$1`, conf); err != nil {
		t.Fatal("event without tracks could not be published", err)
	}
	root := mux.NewRouter()
	registerEventTracks(root, app)
	assertNoPublicTracks := func() {
		t.Helper()
		for _, path := range []string{"/" + tag + "/tracks", "/" + tag + "/tracks/payments"} {
			w := httptest.NewRecorder()
			root.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != http.StatusNotFound {
				t.Fatalf("unexpected public track page at %s: %d", path, w.Code)
			}
		}
	}
	assertNoPublicTracks()
	catalog, err := getters.ListTrackDefinitions(app)
	if err != nil || len(catalog) == 0 {
		t.Fatal("missing track catalog", err)
	}
	_, err = getters.SaveEventTrack(app, conf, getters.EventTrackInput{TrackID: catalog[0].ID, Name: "Optional draft", Color: "#DB7900", Status: "draft", SponsorAvailability: "closed"})
	if err != nil {
		t.Fatal("could not add a track later", err)
	}
	assertNoPublicTracks()
}

func TestEventTracksAccessAndInquiry(t *testing.T) {
	app := wizardTestApp(t)
	c := context.Background()
	var key string
	if err := app.DB.QueryRow(c, `SELECT gen_random_uuid()::text`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	suffix := "tracks-" + key[:8]
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	conf, err := getters.CreatePlannedEvent(app, eventplan.Basics{Tag: suffix, Name: "Track test", Edition: "global", Timezone: "UTC"}, "")
	must(err)
	other, err := getters.CreatePlannedEvent(app, eventplan.Basics{Tag: suffix + "-other", Name: "Other event", Edition: "global", Timezone: "UTC"}, "")
	must(err)
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM conferences WHERE id=$1 OR id=$2`, conf, other) })
	_, err = app.DB.Exec(c, `UPDATE conferences SET publication_status='published',active=true,start_date=now()+interval '60 days',end_date=now()+interval '62 days' WHERE id=$1`, conf)
	must(err)
	admin, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Track admin", Email: suffix + "-admin@example.test"})
	must(err)
	staff, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Track staff", Email: suffix + "-staff@example.test"})
	must(err)
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM people WHERE id=$1 OR id=$2`, admin, staff) })
	_, err = app.DB.Exec(c, `INSERT INTO people_roles(person_id,scope,position) VALUES($1,$3,'admin'),($2,$3,'staff')`, admin, staff, suffix)
	must(err)
	catalog, err := getters.ListTrackDefinitions(app)
	must(err)
	in := getters.EventTrackInput{TrackID: catalog[0].ID, Name: "Public track", Color: "#DB7900", Status: "published", SponsorAvailability: "open"}
	trackID, err := getters.SaveEventTrack(app, conf, in)
	must(err)
	in.TrackID = catalog[1].ID
	in.Name = "Secret draft track"
	in.Status = "draft"
	_, err = getters.SaveEventTrack(app, conf, in)
	must(err)
	root := mux.NewRouter()
	registerEventTracks(root, app)
	request := func(person, path, body, csrf string) *httptest.ResponseRecorder {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		app.Session.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if person != "" {
				must(auth.LoginPerson(app, r, person, auth.MethodEmailLink))
			}
			app.Session.Put(r.Context(), authMethodsCSRFKey, "test-token")
			root.ServeHTTP(w, r)
		})).ServeHTTP(w, req)
		return w
	}
	path := "/" + suffix + "/admin/tracks"
	if w := request("", path, "", ""); w.Code != 303 {
		t.Fatal("anonymous admin read", w.Code)
	}
	if w := request(staff, path, `{"action":"assign"}`, "test-token"); w.Code != 403 {
		t.Fatal("staff wrote tracks", w.Code)
	}
	if w := request(admin, path, `{"action":"save"}`, "wrong"); w.Code != 403 {
		t.Fatal("missing csrf accepted", w.Code)
	}
	if w := request(admin, path, fmt.Sprintf(`{"action":"sponsor-events","conference_ids":[%q]}`, other), "test-token"); w.Code != 403 {
		t.Fatal("batch bypassed other-event permission", w.Code, w.Body.String())
	}
	if w := request(admin, path, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Secret draft track") {
		t.Fatal("admin cannot see drafts", w.Code, w.Body.String())
	}
	if w := request("", "/"+suffix+"/tracks", "", ""); w.Code != 200 || strings.Contains(w.Body.String(), "Secret draft track") || !strings.Contains(w.Body.String(), "Looking for a sponsor") {
		t.Fatal("public track listing", w.Code, w.Body.String())
	}
	if w := request("", "/"+suffix+"/tracks/"+catalog[1].Slug, "", ""); w.Code != 404 {
		t.Fatal("draft track accessible", w.Code)
	}
	if w := request("", "/"+suffix+"-other/tracks", "", ""); w.Code != 404 {
		t.Fatal("draft event accessible", w.Code)
	}
	track, err := sponsorInquiryTrack(app, suffix, catalog[0].Slug)
	must(err)
	if track == nil || track.ID != trackID {
		t.Fatal("wrong inquiry context")
	}
	if _, err = sponsorInquiryTrack(app, suffix, catalog[1].Slug); err == nil {
		t.Fatal("draft accepted inquiry")
	}
	in.ID = trackID
	in.TrackID = catalog[0].ID
	in.Revision = 1
	in.Name = "Public track"
	in.Status = "published"
	in.SponsorAvailability = "reserved"
	body, _ := json.Marshal(map[string]any{"action": "save", "track": in})
	if w := request(admin, path, string(body), "test-token"); w.Code != 200 {
		t.Fatal("admin save", w.Code, w.Body.String())
	}
	if _, err = sponsorInquiryTrack(app, suffix, catalog[0].Slug); err == nil {
		t.Fatal("reserved track accepted inquiry")
	}
	in.Revision = 2
	in.SponsorAvailability = "open"
	_, err = getters.SaveEventTrack(app, conf, in)
	must(err)
	_, err = app.DB.Exec(c, `UPDATE conferences SET start_date=now()-interval '3 days',end_date=now()-interval '1 day' WHERE id=$1`, conf)
	must(err)
	if _, err = sponsorInquiryTrack(app, suffix, catalog[0].Slug); err == nil {
		t.Fatal("past event accepted inquiry")
	}
	if w := request("", "/"+suffix+"/tracks", "", ""); strings.Contains(w.Body.String(), "Sponsor this track") {
		t.Fatal("past event advertises sponsorship")
	}
}
