package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/types"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/gorilla/mux"
	"net/http"
)

func registerEventTracks(r *mux.Router, app *config.AppContext) {
	r.HandleFunc("/{conf}/admin/tracks", func(w http.ResponseWriter, r *http.Request) { eventTracksAdmin(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/{conf}/admin/tracks/artwork", func(w http.ResponseWriter, r *http.Request) { eventTrackArtworkUpload(w, r, app, uploadTrackArtwork) }).Methods("POST")
	r.HandleFunc("/{conf}/tracks", func(w http.ResponseWriter, r *http.Request) { eventTracksPublic(w, r, app) }).Methods("GET")
	r.HandleFunc("/{conf}/tracks/{track}", func(w http.ResponseWriter, r *http.Request) { eventTracksPublic(w, r, app) }).Methods("GET")
}

type trackContentItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Status  string `json:"status"`
	TrackID string `json:"track_id"`
}

func eventTracksAdmin(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	id, conf, edit := wizardIdentity(w, r, app)
	if id == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == "POST" {
		limitRequestBody(w, r, 256<<10)
		if !wizardCSRF(w, r, app) {
			return
		}
		var in struct {
			Action        string                  `json:"action"`
			Track         getters.EventTrackInput `json:"track"`
			TrackID       string                  `json:"track_id"`
			Kind          string                  `json:"kind"`
			IDs           []string                `json:"ids"`
			SponsorshipID string                  `json:"sponsorship_id"`
			ConferenceIDs []string                `json:"conference_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			wizardError(w, fmt.Errorf("invalid track details"))
			return
		}
		var err error
		switch in.Action {
		case "save":
			_, err = getters.SaveEventTrack(app, conf.Ref, in.Track)
		case "assign":
			err = getters.AssignEventTrack(app, conf.Ref, in.TrackID, in.Kind, in.IDs)
		case "sponsor-events":
			// Authorization is checked independently for every event in the batch.
			confs, e := getters.ListConfs(app)
			if e != nil {
				wizardError(w, e)
				return
			}
			allowed := map[string]bool{}
			for _, c := range confs {
				if id.HasRoleForConf(c.Tag, auth.RoleAdmin) {
					allowed[c.Ref] = true
				}
			}
			for _, c := range in.ConferenceIDs {
				if !allowed[c] {
					http.Error(w, "Event administrator access required for every selected event", 403)
					return
				}
			}
			err = getters.AssignTrackSponsorAcrossEvents(app, in.TrackID, in.SponsorshipID, in.ConferenceIDs)
		default:
			err = fmt.Errorf("unknown track action")
		}
		if err != nil {
			wizardError(w, err)
			return
		}
		invalidateConferenceCache(app)
		wizardJSON(w, 200, map[string]bool{"saved": true})
		return
	}
	tracks, err := getters.ListEventTracks(app, conf.Ref)
	if err != nil {
		wizardError(w, err)
		return
	}
	catalog, err := getters.ListTrackDefinitions(app)
	if err != nil {
		wizardError(w, err)
		return
	}
	team, err := getters.ListEventTeam(app, conf.Ref)
	if err != nil {
		wizardError(w, err)
		return
	}
	sponsors, err := getters.ListSponsorships(app, conf.Ref)
	if err != nil {
		wizardError(w, err)
		return
	}
	proposals, err := getters.ListProposalsForConf(app, conf.Ref)
	if err != nil {
		wizardError(w, err)
		return
	}
	sessions := []trackContentItem{}
	for _, p := range proposals {
		sessions = append(sessions, trackContentItem{p.ID, p.Title, p.Status, p.EventTrackID})
	}
	challenges := []trackContentItem{}
	competition, err := getters.GetCompetitionByConferenceID(app, conf.Ref)
	if err != nil {
		wizardError(w, err)
		return
	}
	if competition != nil {
		awards, e := getters.ListAwardsForCompetition(app, competition.ID)
		if e != nil {
			wizardError(w, e)
			return
		}
		for _, a := range awards {
			t := ""
			if a.Track != nil {
				t = a.Track.ID
			}
			challenges = append(challenges, trackContentItem{a.ID, a.Title, a.Status, t})
		}
	}
	sponsorOptions := []map[string]any{}
	for _, s := range sponsors {
		if s.Org == nil {
			continue
		}
		events := []map[string]string{}
		for _, c := range s.Confs {
			if id.HasRoleForConf(c.Tag, auth.RoleAdmin) {
				events = append(events, map[string]string{"id": c.Ref, "name": c.Desc})
			}
		}
		sponsorOptions = append(sponsorOptions, map[string]any{"id": s.Ref, "name": s.Org.Name, "status": s.Status, "events": events})
	}
	artwork := map[string]*types.TrackArtwork{}
	defaults := map[string]*types.TrackArtwork{}
	for _, t := range tracks {
		artwork[t.ID] = t.Artwork()
	}
	for _, t := range catalog {
		defaults[t.ID] = (&types.EventTrack{Slug: t.Slug}).DefaultArtwork()
	}
	wizardJSON(w, 200, map[string]any{"artwork": artwork, "default_artwork": defaults, "tracks": tracks, "catalog": catalog, "team": team, "sponsors": sponsorOptions, "sessions": sessions, "challenges": challenges, "can_edit": edit})
}
func publicEventTracks(app *config.AppContext, conf *types.Conf) []*types.EventTrack {
	if conf == nil || app == nil || app.DB == nil {
		return nil
	}
	tracks, err := getters.ListEventTracks(app, conf.Ref)
	if err != nil {
		app.Err.Printf("event tracks: %v", err)
		return nil
	}
	out := []*types.EventTrack{}
	for _, t := range tracks {
		if t.Public() {
			if conf.HasEnded() {
				t.SponsorAvailability = "closed"
			}
			out = append(out, t)
		}
	}
	return out
}

type EventTrackPage struct {
	Conf       *types.Conf
	Tracks     []*types.EventTrack
	Track      *types.EventTrack
	Committee  []*types.ConferenceCommitteeMember
	Sessions   []*types.Talk
	Challenges []*types.Award
	Year       uint
}

func eventTracksPublic(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	conf, err := getters.GetConfByTag(app, mux.Vars(r)["conf"])
	if err != nil || conf == nil || !conf.IsPublished() {
		http.NotFound(w, r)
		return
	}
	page := EventTrackPage{Conf: conf, Tracks: publicEventTracks(app, conf), Year: helpers.CurrentYear()}
	if len(page.Tracks) == 0 {
		http.NotFound(w, r)
		return
	}
	slug := mux.Vars(r)["track"]
	if slug != "" {
		for _, t := range page.Tracks {
			if t.Slug == slug {
				page.Track = t
				break
			}
		}
		if page.Track == nil {
			http.NotFound(w, r)
			return
		}
		committee := conferenceCommittee(app, conf)
		for _, m := range committee {
			for _, t := range m.Tracks {
				if t.ID == page.Track.ID {
					page.Committee = append(page.Committee, m)
					break
				}
			}
		}
		talks, e := getters.ListTalksForConf(app, conf.Tag)
		if e != nil {
			http.Error(w, "Unable to load sessions", 500)
			return
		}
		for _, t := range talks {
			if t.Track != nil && t.Track.ID == page.Track.ID && (t.Status == StatusAccepted || t.Status == StatusScheduled) {
				page.Sessions = append(page.Sessions, t)
			}
		}
		competition, e := getters.GetCompetitionByConferenceID(app, conf.Ref)
		if e != nil {
			http.Error(w, "Unable to load challenges", 500)
			return
		}
		if competition != nil && competition.Visibility == getters.CompetitionVisibilityPublic {
			awards, _, _, _, e := loadPublicHackathonAwards(app, competition.ID, competition.ResultsFinalizedAt != nil)
			if e != nil {
				http.Error(w, "Unable to load challenges", 500)
				return
			}
			for _, a := range awards {
				if a.Track != nil && a.Track.ID == page.Track.ID {
					page.Challenges = append(page.Challenges, a)
				}
			}
		}
	}
	var body bytes.Buffer
	if err = app.TemplateCache.ExecuteTemplate(&body, "event_tracks.tmpl", &page); err != nil {
		app.Err.Printf("track page: %v", err)
		http.Error(w, "Unable to load this track", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(body.Bytes())
}

func optionalTrackFormValue(r *http.Request) *string {
	if _, ok := r.Form["EventTrackID"]; !ok {
		return nil
	}
	v := r.FormValue("EventTrackID")
	return &v
}
func sponsorInquiryTrack(app *config.AppContext, event, slug string) (*types.EventTrack, error) {
	if slug == "" {
		return nil, nil
	}
	if event == "" {
		return nil, fmt.Errorf("choose an event for this track")
	}
	conf, err := getters.GetConfByTag(app, event)
	if err != nil || conf == nil || !conf.IsPublished() || conf.HasEnded() {
		return nil, fmt.Errorf("this event is not accepting track inquiries")
	}
	tracks, err := getters.ListEventTracks(app, conf.Ref)
	if err != nil {
		return nil, err
	}
	for _, t := range tracks {
		if t.Slug == slug && t.OpenForSponsor() {
			return t, nil
		}
	}
	return nil, fmt.Errorf("this track is no longer available for sponsorship; contact sponsor@btcpp.dev")
}
