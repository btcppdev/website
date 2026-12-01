package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRenamedConferenceRedirects(t *testing.T) {
	h := redirectRenamedConferences(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, c := range []struct {
		method, from, to string
		status           int
	}{
		{"GET", "/floripa27", "/latam27", 301},
		{"HEAD", "/nashville27", "/usa27", 301},
		{"GET", "/nairobi27/agenda?lang=en", "/africa27/agenda?lang=en", 301},
		{"GET", "/thailand27/admin/setup?step=artwork", "/asia27/admin/setup?step=artwork", 301},
		{"POST", "/floripa27/admin/setup", "/latam27/admin/setup", 308},
		{"GET", "/conf/nairobi27/talks", "/conf/africa27/talks", 301},
		{"GET", "/talk/nashville27", "/talk/usa27", 301},
		{"GET", "/volunteer/thailand27", "/volunteer/asia27", 301},
		{"GET", "/dashboard/event/floripa27/overview", "/dashboard/event/latam27/overview", 301},
		{"GET", "/social-cards/conference/floripa27.jpg?v=abc", "/social-cards/conference/latam27.jpg?v=abc", 301},
		{"GET", "/admin/publishing?event=nairobi27&recordings=1", "/admin/publishing?event=africa27&recordings=1", 301},
		{"GET", "/floripa27/talk/a%2Fb?x=%2F", "/latam27/talk/a%2Fb?x=%2F", 301},
		{"GET", "/static/img/floripa27/ghibli.png", "", 204},
		{"GET", "/floripa27-extra", "", 204},
		{"GET", "/euro27", "", 204},
		{"GET", "/latam27", "", 204},
		{"GET", "/", "", 204},
	} {
		t.Run(c.method+" "+c.from, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(c.method, c.from, nil))
			if w.Code != c.status || w.Header().Get("Location") != c.to {
				t.Fatalf("got %d %q, want %d %q", w.Code, w.Header().Get("Location"), c.status, c.to)
			}
		})
	}
}
