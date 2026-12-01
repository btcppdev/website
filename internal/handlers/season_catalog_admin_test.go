package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/seasonpass"
	"bytes"
	"context"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestSeasonCatalogPreviewRendering(t *testing.T) {
	app := antarcticaTestTemplates(t)
	c := seasonpass.DefaultCatalog()
	c.Paused = false
	c.Offers[0].Visible = false
	c.Offers[1].Name = "New Season"
	c.Offers[1].Tickets = 7
	c.Offers[1].FriendTickets = 9
	c.Offers[1].Insider = false
	c.Offers[2].Paused = true
	p := SeasonPassPage{Offers: c.VisiblePlans(), Preview: true}
	var out bytes.Buffer
	if e := app.TemplateCache.ExecuteTemplate(&out, "season_passes.tmpl", &p); e != nil {
		t.Fatal(e)
	}
	body := out.String()
	if strings.Contains(body, "<h2>Seasonal</h2>") || strings.Contains(body, "href=\"/passes/checkout") || !strings.Contains(body, "New Season") || !strings.Contains(body, "<td>7</td>") || !strings.Contains(body, "<td>9</td>") {
		t.Fatal("preview did not reflect edited, hidden and paused options")
	}
	out.Reset()
	p.Preview = false
	if e := app.TemplateCache.ExecuteTemplate(&out, "season_passes.tmpl", &p); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(out.String(), "/passes/checkout?tier=all-season") || strings.Contains(out.String(), "/passes/checkout?tier=patron") {
		t.Fatal("paused tier checkout link shown")
	}
}
func TestSeasonCatalogAdminAuthorization(t *testing.T) {
	app := wizardTestApp(t)
	openHandlerSeasonCatalog(t, app)
	person, e := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Catalog admin", Email: uuid.NewString() + "@example.test"})
	if e != nil {
		t.Fatal(e)
	}
	root := mux.NewRouter()
	registerSeasonPassRoutes(root, app)
	request := func(who, path string, form url.Values) *httptest.ResponseRecorder {
		method := "GET"
		if form != nil {
			method = "POST"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		app.Session.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if who != "" {
				if e := auth.LoginPerson(app, r, who, auth.MethodEmailLink); e != nil {
					t.Fatal(e)
				}
			}
			app.Session.Put(r.Context(), authMethodsCSRFKey, "test-token")
			root.ServeHTTP(w, r)
		})).ServeHTTP(w, req)
		return w
	}
	for _, path := range []string{"/admin/season-passes", "/admin/season-passes/preview"} {
		if w := request("", path, nil); w.Code != 303 {
			t.Fatal("anonymous admin access", path, w.Code)
		}
		if w := request(person, path, nil); w.Code == 200 {
			t.Fatal("ordinary user accessed admin", path)
		}
	}
	if _, e = app.DB.Exec(context.Background(), `INSERT INTO people_roles(person_id,scope,position) VALUES($1,'global','admin')`, person); e != nil {
		t.Fatal(e)
	}
	if w := request(person, "/admin/season-passes", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Save &amp; preview") {
		t.Fatal("admin editor", w.Code, w.Body.String())
	}
	if w := request(person, "/admin/season-passes", url.Values{"csrf": {"wrong"}, "action": {"publish"}}); w.Code != 403 {
		t.Fatal("invalid csrf accepted", w.Code)
	}
	if w := request(person, "/admin/season-passes/preview", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Draft preview") {
		t.Fatal("admin preview", w.Code)
	}
}
