package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/eventplan"
	"bytes"
	"context"
	"fmt"
	"github.com/gorilla/mux"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestTrackArtworkValidation(t *testing.T) {
	valid := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 120"><path fill="#f7b500" d="M0 0h20v20Z"/></svg>`
	for _, tc := range []struct {
		svg string
		ok  bool
	}{
		{valid, true}, {`<svg><script>alert(1)</script></svg>`, false},
		{`<svg><g onmouseover="alert(1)"/></svg>`, false},
		{`<svg><foreignObject><div>HTML</div></foreignObject></svg>`, false},
		{`<svg><use href="https://example.test/x.svg#x"/></svg>`, false},
		{`<svg><use href="#x"/></svg>`, true},
		{`<svg><path fill="url(https://example.test/x)"/></svg>`, false},
		{`<svg><path fill="url(#gradient)"/></svg>`, true},
		{`<svg><style>@import 'https://example.test/x';</style></svg>`, false},
		{`<svg>`, false}, {`<svg/><svg/>`, false},
	} {
		_, _, err := validateTrackArtwork("art.svg", []byte(tc.svg))
		if (err == nil) != tc.ok {
			t.Fatalf("%s: %v", tc.svg, err)
		}
	}
}
func TestTrackArtworkUploadAccessAndStaging(t *testing.T) {
	app := wizardTestApp(t)
	c := context.Background()
	tag := fmt.Sprintf("artwork-%d", os.Getpid())
	conf, err := getters.CreatePlannedEvent(app, eventplan.Basics{Tag: tag, Name: "Artwork test", Edition: "global", Timezone: "UTC"}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.DB.Exec(c, `DELETE FROM conferences WHERE id=$1`, conf) })
	person, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Artwork editor", Email: tag + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer app.DB.Exec(c, `DELETE FROM people WHERE id=$1`, person)
	if _, err = app.DB.Exec(c, `INSERT INTO people_roles(person_id,scope,position) VALUES($1,$2,'admin')`, person, tag); err != nil {
		t.Fatal(err)
	}
	uploads := 0
	root := mux.NewRouter()
	root.HandleFunc("/{conf}/admin/tracks/artwork", func(w http.ResponseWriter, r *http.Request) {
		eventTrackArtworkUpload(w, r, app, func(id, mime, ext string, raw []byte) (string, error) {
			uploads++
			if id != conf || mime != "image/svg+xml" || ext != "svg" {
				t.Fatal("wrong upload context")
			}
			return "https://images.example.test/security.svg", nil
		})
	}).Methods("POST")
	request := func(login bool, token, raw string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		file, _ := form.CreateFormFile("file", "shield.svg")
		file.Write([]byte(raw))
		form.Close()
		req := httptest.NewRequest("POST", "/"+tag+"/admin/tracks/artwork", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("X-CSRF-Token", token)
		rec := httptest.NewRecorder()
		app.Session.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if login {
				if err := auth.LoginPerson(app, r, person, auth.MethodEmailLink); err != nil {
					t.Fatal(err)
				}
			}
			app.Session.Put(r.Context(), authMethodsCSRFKey, "test-token")
			root.ServeHTTP(w, r)
		})).ServeHTTP(rec, req)
		return rec
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0h10v10Z"/></svg>`
	if w := request(false, "test-token", svg); w.Code != 303 {
		t.Fatal("anonymous upload", w.Code)
	}
	if w := request(true, "bad-token", svg); w.Code != 403 {
		t.Fatal("CSRF bypass", w.Code)
	}
	if w := request(true, "test-token", "not an image"); w.Code != 400 {
		t.Fatal("invalid upload", w.Code)
	}
	if w := request(true, "test-token", strings.Repeat("x", (10<<20)+1)); w.Code != 400 {
		t.Fatal("oversized upload", w.Code)
	}
	if uploads != 0 {
		t.Fatal("invalid uploads reached storage")
	}
	if w := request(true, "test-token", svg); w.Code != 200 || !strings.Contains(w.Body.String(), "https://images.example.test/security.svg") {
		t.Fatal(w.Code, w.Body.String())
	}
	tracks, err := getters.ListEventTracks(app, conf)
	if err != nil || len(tracks) != 0 {
		t.Fatal("staged upload changed event data", err)
	}
	if _, err = app.DB.Exec(c, `UPDATE people_roles SET position='staff' WHERE person_id=$1 AND scope=$2`, person, tag); err != nil {
		t.Fatal(err)
	}
	if w := request(true, "test-token", svg); w.Code != 403 {
		t.Fatal("staff uploaded", w.Code)
	}
	if uploads != 1 {
		t.Fatal("unauthorized upload reached storage")
	}
}
