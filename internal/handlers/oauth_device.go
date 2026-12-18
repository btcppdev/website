package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/types"

	"github.com/skip2/go-qrcode"
)

const (
	deviceGrantType     = "urn:ietf:params:oauth:grant-type:device_code"
	deviceGrantLifetime = 10 * time.Minute
	devicePollSeconds   = 5
	deviceAlphabet      = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
)

func newDeviceUserCode() string {
	var b [8]byte
	rand.Read(b[:])
	for i := range b {
		b[i] = deviceAlphabet[b[i]&31]
	}
	return string(b[:4]) + "-" + string(b[4:])
}

func normalizeDeviceCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) == 9 && (code[4] == '-' || code[4] == ' ') {
		code = code[:4] + code[5:]
	}
	if len(code) != 8 || strings.Trim(code, deviceAlphabet) != "" {
		return ""
	}
	return code[:4] + "-" + code[4:]
}

func deviceUserHash(ctx *config.AppContext, code string) []byte {
	mac := hmac.New(sha256.New, ctx.Env.HMACKey[:])
	mac.Write([]byte("oauth-device-user-code\x00" + code))
	return mac.Sum(nil)
}

func deviceForm(r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" || r.ParseForm() != nil {
		return false
	}
	for _, fields := range r.PostForm {
		if len(fields) != 1 {
			return false
		}
	}
	return true
}

// Clients that authenticate with HTTP Basic may omit the form client ID.
// A request must never identify two different clients or send a form secret.
func deviceClientMatches(r *http.Request, client *types.OAuthClient) bool {
	id := r.PostForm.Get("client_id")
	return (id == "" || id == client.ClientID) && !r.PostForm.Has("client_secret")
}

func OAuthDeviceAuthorization(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if !deviceForm(r) {
		writeOAuthTokenError(w, 400, "invalid_request", "Send a form with the client and scopes.")
		return
	}
	if !allowAuthAttempt(ctx, r, "", 10, time.Minute) {
		w.Header().Set("Retry-After", "60")
		writeOAuthTokenError(w, 429, "temporarily_unavailable", "Wait a minute before requesting another code.")
		return
	}
	client, ok := authenticateOAuthClient(r, ctx)
	if !ok || !setOAuthClientCORS(w, r, client) || !deviceClientMatches(r, client) {
		writeOAuthTokenError(w, 401, "invalid_client", "Client authentication failed.")
		return
	}
	scopes, ok := allowedOAuthScopes(r.PostForm.Get("scope"), client.AllowedScopes)
	if !ok {
		writeOAuthTokenError(w, 400, "invalid_scope", "Request only scopes registered for this client.")
		return
	}
	device, hash, err := auth.GenerateOAuthAuthorizationCode()
	if err != nil {
		writeOAuthTokenError(w, 500, "server_error", "Unable to generate a device code.")
		return
	}
	user := newDeviceUserCode()
	verify := strings.TrimRight(ctx.Env.GetURI(), "/") + "/device"
	complete := verify + "?user_code=" + url.QueryEscape(user)
	qr, err := qrcode.Encode(complete, qrcode.Medium, 360)
	if err != nil {
		writeOAuthTokenError(w, 500, "server_error", "Unable to prepare the verification page.")
		return
	}
	created, err := getters.CreateOAuthDeviceGrant(ctx, client.ID, scopes, hash, deviceUserHash(ctx, user), deviceGrantLifetime, devicePollSeconds)
	if err != nil {
		ctx.Err.Printf("create OAuth device grant: %v", err)
		writeOAuthTokenError(w, 500, "server_error", "Unable to start device sign-in.")
		return
	}
	if !created {
		writeOAuthTokenError(w, 400, "unauthorized_client", "Device authorization is disabled for this client.")
		return
	}
	if err := getters.CleanupOAuthServerState(ctx); err != nil {
		ctx.Err.Printf("cleanup OAuth state: %v", err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"device_code": device, "user_code": user, "verification_uri": verify,
		"verification_uri_complete": complete, "verification_qr_png": qr,
		"expires_in": int(deviceGrantLifetime.Seconds()), "interval": devicePollSeconds,
	})
}

func exchangeOAuthDeviceCode(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, client *types.OAuthClient) {
	raw := r.PostForm.Get("device_code")
	if !deviceForm(r) || !deviceClientMatches(r, client) || len(raw) != 43 || r.PostForm.Get("grant_type") != deviceGrantType {
		writeOAuthTokenError(w, 400, "invalid_request", "Send the device code in the request body.")
		return
	}
	hash := sha256.Sum256([]byte(raw))
	access, selector, accessHash, err := auth.GenerateOAuthToken(auth.OAuthAccessTokenVersion)
	if err != nil {
		writeOAuthTokenError(w, 500, "server_error", "Unable to issue credentials.")
		return
	}
	refresh, _, refreshHash, err := auth.GenerateOAuthToken(auth.OAuthRefreshTokenVersion)
	if err != nil {
		writeOAuthTokenError(w, 500, "server_error", "Unable to issue credentials.")
		return
	}
	grant, status, err := getters.PollOAuthDeviceGrant(ctx, client.ID, hash[:], getters.OAuthTokenIssue{
		AccessSelector: selector, AccessHash: accessHash, RefreshHash: refreshHash,
		AccessTTL: auth.OAuthAccessTokenTTL, RefreshTTL: auth.OAuthRefreshTokenTTL,
	})
	if err != nil {
		ctx.Err.Printf("exchange OAuth device code: %v", err)
		writeOAuthTokenError(w, 500, "server_error", "Unable to complete device sign-in.")
		return
	}
	if status != "" {
		writeOAuthTokenError(w, 400, status, map[string]string{
			"authorization_pending": "Waiting for approval.", "slow_down": "Wait five seconds longer between requests.",
			"expired_token": "This code expired.", "access_denied": "The sign-in was declined.",
			"unauthorized_client": "Device sign-in is disabled for this client.", "invalid_grant": "This device code is invalid or already used.",
		}[status])
		return
	}
	recordAuthAudit(ctx, r, grant.PersonID, "oauth_server", "oauth_device_token_issued", map[string]any{"client_id": client.ClientID, "access_token_id": grant.AccessTokenID, "scopes": grant.Scopes})
	writeOAuthTokenResponse(w, access, refresh, grant)
}

type devicePage struct {
	Year                               uint
	Account, Code, CSRF, Result, Error string
	Grant                              *getters.OAuthDeviceRequest
	ScopeDescriptions                  map[string]string
}

// Bind the form to the exact request shown and to this account's session.
// A different code, a different session or reissuing the same short code
// cannot turn an old confirmation form into a new approval.
func deviceDecisionToken(csrf, person string, hash []byte) string {
	if csrf == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(csrf))
	mac.Write([]byte("oauth-device-decision\x00" + person + "\x00"))
	mac.Write(hash)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func OAuthDeviceVerification(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	post := r.Method == http.MethodPost
	if post {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if !deviceForm(r) {
			http.Error(w, "Invalid form.", 400)
			return
		}
	}
	raw := r.FormValue("user_code")
	code := normalizeDeviceCode(raw)
	identity, err := auth.Resolve(r, ctx)
	if err != nil {
		http.Error(w, "Unable to check your account.", 500)
		return
	}
	if identity == nil || identity.PersonID == "" {
		if post {
			http.Error(w, "Sign in again and check the code.", 401)
			return
		}
		if email, err := validatedSessionEmail(r, ctx, true); err == nil && email != "" {
			identity = &auth.Identity{LoginEmail: email}
		}
		next := "/device"
		if code != "" {
			next += "?user_code=" + url.QueryEscape(code)
		}
		http.Redirect(w, r, oauthAccountSetupURL(identity, next), http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := devicePage{Year: helpers.CurrentYear(), Account: identity.Email, Code: code, ScopeDescriptions: oauthScopeDescriptions()}
	render := func() {
		if err := ctx.TemplateCache.ExecuteTemplate(w, "oauth_device.tmpl", page); err != nil {
			ctx.Err.Printf("render OAuth device page: %v", err)
		}
	}
	if raw == "" && !post {
		render()
		return
	}
	if !allowAuthAttempt(ctx, r, identity.PersonID, 12, time.Minute) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Too many code attempts. Wait a minute and try again.", 429)
		return
	}
	if code != "" {
		page.Grant, err = getters.LookupOAuthDeviceGrant(ctx, deviceUserHash(ctx, code))
	}
	if err != nil {
		http.Error(w, "Unable to check that code.", 500)
		return
	}
	if page.Grant == nil {
		page.Error = "This code is invalid, expired, or already used. Check your device for a new code."
		w.WriteHeader(http.StatusBadRequest)
		render()
		return
	}
	if !post {
		csrf, err := ensureAuthMethodsCSRF(ctx, r)
		if err != nil {
			http.Error(w, "Unable to start confirmation.", 500)
			return
		}
		page.CSRF = deviceDecisionToken(csrf, identity.PersonID, page.Grant.DeviceHash)
		render()
		return
	}
	csrf := ctx.Session.GetString(r.Context(), authMethodsCSRFKey)
	if !secureTokenEqual(deviceDecisionToken(csrf, identity.PersonID, page.Grant.DeviceHash), r.PostForm.Get("csrf")) {
		http.Error(w, "Open the verification page again and check the code.", 403)
		return
	}
	decision := r.PostForm.Get("decision")
	if (decision != "deny" && decision != "allow") || (decision == "allow" && r.PostForm.Get("matched") != "yes") {
		http.Error(w, "Compare the code with your device before approving.", 400)
		return
	}
	updated, err := getters.DecideOAuthDeviceGrant(ctx, page.Grant, identity.PersonID, decision == "allow")
	if err != nil {
		ctx.Err.Printf("OAuth device decision: %v", err)
		http.Error(w, "Could not save this decision.", 500)
		return
	}
	if !updated {
		http.Error(w, "This code expired or has already been used.", 409)
		return
	}
	recordAuthAudit(ctx, r, identity.PersonID, "oauth_server", "oauth_device_"+decision, map[string]any{"client_id": page.Grant.ClientID, "scopes": page.Grant.Scopes})
	page.Result = decision
	render()
}
