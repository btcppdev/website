package handlers

import (
	"net/http"
	"strings"
)

var renamedConferenceTags = map[string]string{
	"floripa27":   "latam27",
	"nashville27": "usa27",
	"nairobi27":   "africa27",
	"thailand27":  "asia27",
}

// Preserve shared event links and open admin forms after the regional rename.
// Match only event route positions; static artwork keeps its original URLs.
func redirectRenamedConferences(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.URL.EscapedPath(), "/")
		index := 1
		if len(parts) > 2 {
			switch parts[1] {
			case "conf", "talk", "volunteer", "sponsor", "dashboard":
				index = 2
				if parts[1] == "dashboard" && parts[2] == "event" {
					index = 3
				}
			case "social-cards":
				if parts[2] == "conference" || parts[2] == "hackathon" || parts[2] == "community-prize" {
					index = 3
				}
			}
		}
		changed := false
		if len(parts) > index {
			tag := parts[index]
			suffix := ""
			if parts[1] == "social-cards" && strings.HasSuffix(tag, ".jpg") {
				tag, suffix = strings.TrimSuffix(tag, ".jpg"), ".jpg"
			}
			if renamed := renamedConferenceTags[tag]; renamed != "" {
				parts[index], changed = renamed+suffix, true
			}
		}
		query := r.URL.RawQuery
		if r.URL.Path == "/admin/publishing" {
			values := r.URL.Query()
			if renamed := renamedConferenceTags[values.Get("event")]; renamed != "" {
				values.Set("event", renamed)
				query, changed = values.Encode(), true
			}
		}
		if !changed {
			next.ServeHTTP(w, r)
			return
		}
		target := strings.Join(parts, "/")
		if query != "" {
			target += "?" + query
		}
		status := http.StatusMovedPermanently
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			status = http.StatusPermanentRedirect // Preserve method and body.
		}
		http.Redirect(w, r, target, status)
	})
}
