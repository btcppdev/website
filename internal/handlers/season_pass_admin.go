package handlers

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/external/spaces"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/types"
	"github.com/gorilla/mux"
)

type seasonRosterPage struct {
	Conf        *types.Conf
	Rows        []getters.SeasonPickup
	CSRF, Error string
	Year        uint
}

func AdminSeasonPasses(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	tag := mux.Vars(r)["conf"]
	id := auth.RequireRole(w, r, app, auth.Spec{Conf: tag, Role: "admin"})
	if id == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	conf, e := getters.GetConfByTag(app, tag)
	if e != nil || conf == nil {
		http.NotFound(w, r)
		return
	}
	p := &seasonRosterPage{Conf: conf, Year: helpers.CurrentYear()}
	p.CSRF, e = ensureAuthMethodsCSRF(app, r)
	if e != nil {
		http.Error(w, "Unable to prepare this form", 500)
		return
	}
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		if e = getters.RecordSeasonPickup(app, id.PersonID, r.PostForm.Get("pass"), conf.Ref, r.PostForm.Get("benefit")); e != nil {
			p.Error = "Unable to record this benefit. Check the pass and event eligibility."
		} else {
			http.Redirect(w, r, r.URL.Path, 303)
			return
		}
	}
	p.Rows, e = getters.SeasonPassEventRoster(app, conf.Ref)
	if e != nil {
		app.Err.Printf("season pass roster: %v", e)
		http.Error(w, "Unable to load pass holders", 500)
		return
	}
	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="season-pass-attendees.csv"`)
		out := csv.NewWriter(w)
		out.Write([]string{"Name", "Email", "Pass", "Booklet / website name", "Canvas collected", "Merch collected", "VIP dinner", "Hackathon challenge"})
		for _, row := range p.Rows {
			name := ""
			if row.RecognitionPublic && row.Plan.Recognition {
				name = row.RecognitionName
			}
			out.Write([]string{seasonCSVCell(row.Name), seasonCSVCell(row.Email), row.Tier, seasonCSVCell(name), fmt.Sprint(row.Canvas), fmt.Sprint(row.Merch), fmt.Sprint(row.VIP), fmt.Sprint(row.Challenge)})
		}
		out.Flush()
		return
	}
	if e = app.TemplateCache.ExecuteTemplate(w, "season_pass_roster.tmpl", p); e != nil {
		app.Err.Printf("season roster: %v", e)
		http.Error(w, "Unable to render pass holders", 500)
	}
}
func seasonCSVCell(s string) string {
	if strings.ContainsAny(strings.TrimLeft(s, " \t\r\n")[:min(1, len(strings.TrimLeft(s, " \t\r\n")))], "=+-@") {
		return "'" + s
	}
	return s
}

type seasonRecording struct {
	ID, Title, Event string
	PublishAt        time.Time
}
type seasonRecordingsPage struct {
	Rows []seasonRecording
	Year uint
}

func SeasonRecordings(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	ok, e := getters.HasSeasonBenefit(app, id.PersonID, "early-recordings", time.Now())
	if e != nil {
		http.Error(w, "Unable to check pass access", 503)
		return
	}
	if !ok {
		http.Error(w, "Early premieres are included with All-Season and Patron passes.", 403)
		return
	}
	if recID := mux.Vars(r)["recording"]; recID != "" {
		var key string
		e = app.DB.QueryRow(r.Context(), `SELECT r.file_uri FROM recordings r JOIN conf_talks t ON t.id=r.conf_talk_id JOIN conferences c ON c.id=t.conference_id WHERE r.id=$1 AND c.publication_status='published' AND extract(year FROM c.start_date AT TIME ZONE coalesce(nullif(c.timezone,''),'UTC'))=2027 AND c.tag NOT ILIKE '%antarctica%' AND r.publish_at IS NOT NULL AND r.file_uri<>''`, recID).Scan(&key)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(key, "://") {
			base := strings.TrimRight(spaces.BaseURL(), "/") + "/"
			if !strings.HasPrefix(key, base) {
				http.Error(w, "This premiere is not ready to play yet", 503)
				return
			}
			key = strings.TrimPrefix(key, base)
		}
		signed, e := spaces.PresignedReadURL(r.Context(), key, 15*time.Minute)
		if e != nil {
			http.Error(w, "This premiere is not ready to play yet", 503)
			return
		}
		http.Redirect(w, r, signed, 303)
		return
	}
	rows, e := app.DB.Query(r.Context(), `SELECT r.id::text,coalesce(nullif(r.talk_name,''),'Event recording'),c.description,r.publish_at FROM recordings r JOIN conf_talks t ON t.id=r.conf_talk_id JOIN conferences c ON c.id=t.conference_id WHERE c.publication_status='published' AND extract(year FROM c.start_date AT TIME ZONE coalesce(nullif(c.timezone,''),'UTC'))=2027 AND c.tag NOT ILIKE '%antarctica%' AND r.publish_at>now() AND r.file_uri<>'' ORDER BY r.publish_at`)
	if e != nil {
		http.Error(w, "Unable to load premieres", 500)
		return
	}
	defer rows.Close()
	p := &seasonRecordingsPage{Year: helpers.CurrentYear()}
	for rows.Next() {
		var rec seasonRecording
		if e = rows.Scan(&rec.ID, &rec.Title, &rec.Event, &rec.PublishAt); e != nil {
			http.Error(w, "Unable to load premieres", 500)
			return
		}
		p.Rows = append(p.Rows, rec)
	}
	if e = rows.Err(); e != nil {
		http.Error(w, "Unable to load premieres", 500)
		return
	}
	if e = app.TemplateCache.ExecuteTemplate(w, "season_recordings.tmpl", p); e != nil {
		app.Err.Printf("season recordings: %v", e)
		http.Error(w, "Unable to show premieres", 500)
	}
}
