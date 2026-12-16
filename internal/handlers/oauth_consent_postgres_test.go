package handlers

import (
	"context"
	"crypto/sha256"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

func TestOAuthRememberedConsentPostgres(t *testing.T) {
	if os.Getenv("BTCPP_POSTGRES_SMOKE") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("requires isolated migrated database")
	}
	pool, err := pgxpool.New(context.Background(), os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	app := &config.AppContext{DB: pool, Env: &types.EnvConfig{Host: "localhost", Port: "8888"}, Session: scs.New(), Err: log.New(io.Discard, "", 0), Infos: log.New(io.Discard, "", 0), TemplateCache: template.Must(template.New("oauth_authorize.tmpl").Parse("consent required"))}
	person, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "OAuth test", Email: "oauth-" + time.Now().Format("150405.000000000") + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM people WHERE id=$1::uuid`, person) })
	id, _, _, err := auth.GenerateOAuthClientCredentials(false)
	if err != nil {
		t.Fatal(err)
	}
	client := &types.OAuthClient{ClientID: id, Name: "Insider test", RedirectURIs: []string{"https://insider.example/auth/callback"}, AllowedScopes: []string{"identity:self:read", "profile:self:read", "offline_access"}, TokenEndpointAuthMethod: "none", CreatedByPersonID: person}
	if err := getters.CreateOAuthClient(app, client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(context.Background(), `DELETE FROM oauth_clients WHERE id=$1::uuid`, client.ID) })
	version, err := getters.PersonSessionVersion(app, person)
	if err != nil {
		t.Fatal(err)
	}
	sessionCtx, err := app.Session.Load(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	app.Session.Put(sessionCtx, auth.SessionPersonIDKey, person)
	app.Session.Put(sessionCtx, auth.SessionVersionKey, version)
	challenge, _ := auth.PKCEChallenge(strings.Repeat("a", 43))
	base := url.Values{"client_id": {id}, "redirect_uri": {client.RedirectURIs[0]}, "response_type": {"code"}, "state": {"opaque-state"}, "code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"identity:self:read profile:self:read"}}
	request := func(method string, values url.Values, signedIn bool) *httptest.ResponseRecorder {
		t.Helper()
		var r *http.Request
		if method == "GET" {
			r = httptest.NewRequest(method, "/oauth/authorize?"+values.Encode(), nil)
		} else {
			r = httptest.NewRequest(method, "/oauth/authorize", strings.NewReader(values.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		ctx := sessionCtx
		if !signedIn {
			var err error
			ctx, err = app.Session.Load(context.Background(), "")
			if err != nil {
				t.Fatal(err)
			}
		}
		r = r.WithContext(ctx)
		w := httptest.NewRecorder()
		if method == "GET" {
			OAuthAuthorize(w, r, app)
		} else {
			OAuthAuthorizeDecision(w, r, app)
		}
		return w
	}
	assertConsent := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code != 200 || !strings.Contains(w.Body.String(), "consent required") {
			t.Fatalf("wanted consent, got %d %s", w.Code, w.Body.String())
		}
	}
	assertCode := func(w *httptest.ResponseRecorder, scope string) []byte {
		t.Helper()
		location, err := url.Parse(w.Header().Get("Location"))
		if err != nil || w.Code != 303 || location.Host != "insider.example" || location.Query().Get("state") != "opaque-state" || location.Query().Get("code") == "" {
			t.Fatalf("missing callback: %d %s", w.Code, w.Body.String())
		}
		hash := sha256.Sum256([]byte(location.Query().Get("code")))
		var scopes []string
		var gotPerson, gotChallenge string
		if err := pool.QueryRow(context.Background(), `SELECT scopes,person_id::text,code_challenge FROM oauth_authorization_codes WHERE code_hash=$1`, hash[:]).Scan(&scopes, &gotPerson, &gotChallenge); err != nil {
			t.Fatal(err)
		}
		if strings.Join(scopes, " ") != scope || gotPerson != person || gotChallenge != challenge {
			t.Fatal("wrong authorization binding")
		}
		return hash[:]
	}
	assertConsent(request("GET", base, true))
	base.Set("decision", "allow")
	base.Set("csrf", app.Session.GetString(sessionCtx, authMethodsCSRFKey))
	assertCode(request("POST", base, true), base.Get("scope"))
	assertCode(request("GET", base, true), base.Get("scope"))
	base.Set("scope", "profile:self:read")
	assertCode(request("GET", base, true), base.Get("scope"))
	base.Set("scope", "identity:self:read profile:self:read offline_access")
	assertConsent(request("GET", base, true))
	approvedHash := assertCode(request("POST", base, true), base.Get("scope"))
	refreshOne, refreshTwo := sha256.Sum256([]byte(id+"refresh-one")), sha256.Sum256([]byte(id+"refresh-two"))
	issued, err := getters.RedeemOAuthAuthorizationCode(app, approvedHash, client.ID, client.RedirectURIs[0], challenge, getters.OAuthTokenIssue{AccessSelector: id + "first", AccessHash: make([]byte, 32), RefreshHash: refreshOne[:], AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour})
	if err != nil || issued == nil || issued.RefreshTokenID == "" {
		t.Fatal("remembered authorization failed", err)
	}
	rotated, err := getters.RotateOAuthRefreshToken(app, refreshOne[:], client.ID, getters.OAuthTokenIssue{AccessSelector: id + "rotated", AccessHash: make([]byte, 32), RefreshHash: refreshTwo[:], AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour})
	if err != nil || rotated == nil {
		t.Fatal("refresh failed", err)
	}
	base.Set("scope", "identity:self:read profile:self:read")
	base.Set("prompt", "consent")
	assertConsent(request("GET", base, true))
	base.Del("prompt")
	if w := request("GET", base, false); w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/login?") {
		t.Fatal("skipped account authentication")
	}
	base.Set("redirect_uri", "https://evil.example/callback")
	if w := request("GET", base, true); w.Code != 400 {
		t.Fatal("consent bypassed redirect validation")
	}
	base.Set("redirect_uri", client.RedirectURIs[0])
	base.Set("code_challenge_method", "plain")
	if w := request("GET", base, true); !strings.Contains(w.Header().Get("Location"), "error=invalid_request") {
		t.Fatal("consent bypassed PKCE validation")
	}
	base.Set("code_challenge_method", "S256")
	base.Set("scope", "talks:write")
	if w := request("GET", base, true); !strings.Contains(w.Header().Get("Location"), "error=invalid_scope") {
		t.Fatal("consent bypassed scope allowlist")
	}
	base.Set("scope", "profile:self:read")
	hash := assertCode(request("GET", base, true), base.Get("scope"))
	if err := getters.RevokePersonOAuthConsent(app, person, client.ID); err != nil {
		t.Fatal(err)
	}
	if token, _, err := getters.FindActiveOAuthAccessToken(app, id+"rotated"); err != nil || token != nil {
		t.Fatal("revoked consent retained access token", err)
	}
	if token, err := getters.RotateOAuthRefreshToken(app, refreshTwo[:], client.ID, getters.OAuthTokenIssue{}); err != nil || token != nil {
		t.Fatal("revoked consent retained refresh token", err)
	}
	grant, err := getters.RedeemOAuthAuthorizationCode(app, hash, client.ID, client.RedirectURIs[0], challenge, getters.OAuthTokenIssue{AccessSelector: "revoked", AccessHash: make([]byte, 32), AccessTTL: time.Hour})
	if err != nil || grant != nil {
		t.Fatal("revoked consent left redeemable authorization code", err)
	}
	assertConsent(request("GET", base, true))
	// Reapproving one permission after revocation must not restore old scopes.
	assertCode(request("POST", base, true), base.Get("scope"))
	base.Set("scope", "identity:self:read profile:self:read")
	assertConsent(request("GET", base, true))
	if err := getters.RevokeOAuthClient(app, client.ID); err != nil {
		t.Fatal(err)
	}
	if w := request("GET", base, true); w.Code != 400 {
		t.Fatal("revoked client reused consent")
	}
}
