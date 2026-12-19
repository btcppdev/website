package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"image/png"
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/alexedwards/scs/v2"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestOAuthDeviceCodes(t *testing.T) {
	for range 100 {
		code := newDeviceUserCode()
		if len(code) != 9 || normalizeDeviceCode(strings.ToLower(strings.ReplaceAll(code, "-", ""))) != code {
			t.Fatal("invalid code format")
		}
	}
	for _, bad := range []string{"ABC", "ABCD-1234", "ABCDEFGH?", "ABCD--EFGH", ""} {
		if normalizeDeviceCode(bad) != "" {
			t.Fatal("accepted malformed code")
		}
	}
	if deviceDecisionToken("", "person", nil) != "" {
		t.Fatal("missing session accepted")
	}
	token := deviceDecisionToken("csrf", "one", []byte{1})
	if token == deviceDecisionToken("csrf", "two", []byte{1}) || token == deviceDecisionToken("csrf", "one", []byte{2}) {
		t.Fatal("confirmation not bound to user and device")
	}
}

func TestOAuthDevicePostgres(t *testing.T) {
	if os.Getenv("BTCPP_POSTGRES_SMOKE") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("requires isolated migrated database")
	}
	t.Run("InsiderEdits", func(t *testing.T) {
		testOAuthDeviceClient(t, "btcpp_insider_edits", "dev.btcpp.insideredits://oauth/callback")
	})
	t.Run("Legacy", func(t *testing.T) {
		testOAuthDeviceClient(t, "btcpp_notedita", "dev.btcpp.notedita://oauth/callback")
	})
}

func testOAuthDeviceClient(t *testing.T, client, redirect string) {
	db := context.Background()
	pool, err := pgxpool.New(db, os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := &config.AppContext{DB: pool, Env: &types.EnvConfig{Host: "example.test", Prod: true}, Session: scs.New(), Err: log.New(os.Stderr, "", 0), Infos: log.New(io.Discard, "", 0)}
	rand.Read(app.Env.HMACKey[:])
	t.Chdir("../..")
	router, err := Routes(app)
	if err != nil {
		t.Fatal(err)
	}
	person, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Test editor", Email: "device-" + time.Now().Format("150405.000000000") + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(db, "DELETE FROM people WHERE id=$1::uuid", person) })
	version, err := getters.PersonSessionVersion(app, person)
	if err != nil {
		t.Fatal(err)
	}
	session, err := app.Session.Load(db, "")
	if err != nil {
		t.Fatal(err)
	}
	app.Session.Put(session, auth.SessionPersonIDKey, person)
	app.Session.Put(session, auth.SessionVersionKey, version)
	registered, err := getters.GetOAuthClient(app, client)
	if err != nil || registered == nil {
		t.Fatalf("load client %s: %v", client, err)
	}
	if registered.TokenEndpointAuthMethod != "none" || len(registered.RedirectURIs) != 1 || registered.RedirectURIs[0] != redirect {
		t.Fatalf("unexpected public client registration for %s", client)
	}
	const scopes = "insider:read insider:review insider:write offline_access"
	request := func(path string, form url.Values, signedIn bool) *httptest.ResponseRecorder {
		method := "GET"
		if form != nil {
			method = "POST"
		}
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if signedIn {
			r = r.WithContext(session)
		} else {
			anon, err := app.Session.Load(db, "")
			if err != nil {
				panic(err)
			}
			r = r.WithContext(anon)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	expectError := func(w *httptest.ResponseRecorder, code string) {
		t.Helper()
		var reply struct{ Error string }
		if w.Code < 400 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Error != code {
			t.Fatalf("expected %s, got HTTP %d %q", code, w.Code, reply.Error)
		}
	}
	const start = "/oauth/device_authorization"
	expectError(request(start, url.Values{"client_id": {client}, "scope": {"insider:schedule"}}, false), "invalid_scope")
	expectError(request(start, url.Values{"client_id": {"unknown"}, "scope": {scopes}}, false), "invalid_client")
	type device struct {
		Secret   string `json:"device_code"`
		Code     string `json:"user_code"`
		Link     string `json:"verification_uri_complete"`
		QR       []byte `json:"verification_qr_png"`
		Interval int    `json:"interval"`
		TTL      int    `json:"expires_in"`
	}
	begin := func() device {
		t.Helper()
		w := request(start, url.Values{"client_id": {client}, "scope": {scopes}}, false)
		var d device
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil {
			t.Fatalf("start HTTP %d %s", w.Code, w.Body)
		}
		if len(d.Secret) != 43 || d.Link != "https://example.test/device?user_code="+d.Code || d.Interval != 5 || d.TTL != 600 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("incorrect grant response")
		}
		if _, err := png.Decode(bytes.NewReader(d.QR)); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256([]byte(d.Secret))
		t.Cleanup(func() { pool.Exec(db, "DELETE FROM oauth_device_grants WHERE device_hash=$1", h[:]) })
		return d
	}
	advance := func(d device, expired bool) {
		t.Helper()
		h := sha256.Sum256([]byte(d.Secret))
		if _, err := pool.Exec(db, "UPDATE oauth_device_grants SET next_poll_at=now()-interval '1 second', expires_at=CASE WHEN $2 THEN now()-interval '1 second' ELSE expires_at END WHERE device_hash=$1", h[:], expired); err != nil {
			t.Fatal(err)
		}
	}
	poll := func(d device) *httptest.ResponseRecorder {
		return request("/oauth/token", url.Values{"grant_type": {deviceGrantType}, "client_id": {client}, "device_code": {d.Secret}}, false)
	}
	confirm := func(d device, decision string) url.Values {
		t.Helper()
		w := request("/device?user_code="+d.Code, nil, true)
		html := w.Body.String()
		parts := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(html)
		if w.Code != 200 || len(parts) != 2 || !strings.Contains(html, d.Code) || !strings.Contains(html, "Insider Edits") || strings.Contains(html, d.Secret) || !strings.Contains(html, "Read Insider drafts") || !strings.Contains(html, "Decline") {
			t.Fatalf("unexpected confirmation page (HTTP %d)", w.Code)
		}
		return url.Values{"csrf": {parts[1]}, "user_code": {d.Code}, "decision": {decision}, "matched": {"yes"}}
	}
	d := begin()
	// Only registered, explicitly enabled clients may start a grant. A
	// different enabled client still cannot redeem the Insider Edits device code.
	otherID, _, _, err := auth.GenerateOAuthClientCredentials(false)
	if err != nil {
		t.Fatal(err)
	}
	otherClient := &types.OAuthClient{ClientID: otherID, Name: "Device test", RedirectURIs: []string{"example://oauth"}, AllowedScopes: strings.Fields(scopes), TokenEndpointAuthMethod: "none", CreatedByPersonID: person}
	if err := getters.CreateOAuthClient(app, otherClient); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(db, "DELETE FROM oauth_clients WHERE id=$1::uuid", otherClient.ID) })
	expectError(request(start, url.Values{"client_id": {otherID}, "scope": {scopes}}, false), "unauthorized_client")
	if _, err := pool.Exec(db, "UPDATE oauth_clients SET device_authorization_enabled=true WHERE id=$1::uuid", otherClient.ID); err != nil {
		t.Fatal(err)
	}
	expectError(request("/oauth/token", url.Values{"grant_type": {deviceGrantType}, "client_id": {otherID}, "device_code": {d.Secret}}, false), "invalid_grant")
	if w := request("/device", nil, true); w.Code != 200 || !strings.Contains(w.Body.String(), `name="user_code"`) {
		t.Fatal("manual device code entry missing")
	}
	if w := request("/device?user_code="+d.Code, nil, false); w.Code != 303 || w.Header().Get("Location") != "/login?next="+url.QueryEscape("/device?user_code="+d.Code) {
		t.Fatal("login lost the user code")
	}
	expectError(poll(d), "slow_down")
	var interval int
	if err := pool.QueryRow(db, "SELECT poll_seconds FROM oauth_device_grants WHERE user_hash=$1", deviceUserHash(app, d.Code)).Scan(&interval); err != nil || interval != 10 {
		t.Fatal("poll interval did not increase", err)
	}
	advance(d, false)
	expectError(poll(d), "authorization_pending")
	allow := confirm(d, "allow")
	allow.Del("matched")
	if w := request("/device", allow, true); w.Code != 400 {
		t.Fatal("accepted without code check")
	}
	allow.Set("matched", "yes")
	other := begin()
	allow.Set("user_code", other.Code)
	if w := request("/device", allow, true); w.Code != 403 {
		t.Fatal("accepted confirmation for another device")
	}
	allow.Set("user_code", d.Code)
	if w := request("/device", allow, true); w.Code != 200 || !strings.Contains(w.Body.String(), "Access approved") {
		t.Fatal("approval failed", w.Code)
	}
	if w := request("/device", allow, true); w.Code == 200 {
		t.Fatal("accepted a decision twice")
	}
	advance(d, false)
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { replies <- poll(d) }()
	}
	first, second := <-replies, <-replies
	if first.Code != 200 {
		first, second = second, first
	}
	expectError(second, "invalid_grant")
	var tokens struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
	}
	if first.Code != 200 || json.Unmarshal(first.Body.Bytes(), &tokens) != nil || tokens.Scope != scopes || tokens.Refresh == "" {
		t.Fatal("device exchange failed", first.Code)
	}
	grant, err := auth.AuthenticateBearerToken(app, tokens.Access)
	if err != nil || grant == nil || grant.PersonID != person || grant.ClientID != client {
		t.Fatal("invalid device session", err)
	}
	rotated := request("/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "refresh_token": {tokens.Refresh}}, false)
	old := tokens.Refresh
	if rotated.Code != 200 || json.Unmarshal(rotated.Body.Bytes(), &tokens) != nil || tokens.Refresh == old || tokens.Scope != scopes {
		t.Fatal("device session did not rotate")
	}
	deny := confirm(other, "deny")
	deny.Del("matched")
	if w := request("/device", deny, true); w.Code != 200 {
		t.Fatal("deny failed", w.Code)
	}
	expectError(poll(other), "access_denied")
	expired := begin()
	advance(expired, true)
	expectError(poll(expired), "expired_token")
	if request("/device?user_code="+expired.Code, nil, true).Code == 200 {
		t.Fatal("expired confirmation")
	}
	pending := begin()
	if w := request("/device", confirm(pending, "allow"), true); w.Code != 200 {
		t.Fatal("second approval failed", w.Code)
	}
	if err := getters.RevokePersonOAuthConsent(app, person, registered.ID); err != nil {
		t.Fatal(err)
	}
	expectError(poll(pending), "invalid_grant")
	if grant, err := auth.AuthenticateBearerToken(app, tokens.Access); err != nil || grant != nil {
		t.Fatal("revoked token still valid", err)
	}
}
