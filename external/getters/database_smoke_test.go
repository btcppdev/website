package getters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDatabaseSmokeSpeakerCreateAndLookup(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	email := "speaker-" + suffix + "@example.test"

	speakerID, err := CreateSpeaker(ctx, SpeakerInput{
		Name:     "Smoke Speaker " + suffix,
		Email:    email,
		Phone:    "+15551230000",
		Signal:   "smoke." + suffix,
		Twitter:  "smoketest",
		Website:  "https://example.test/smoke",
		Bio:      "Smoke-test profile text.",
		TShirt:   "MM",
		Photo:    "smoke.jpg",
		Telegram: "smoke_tg",
	})
	if err != nil {
		t.Fatalf("CreateSpeaker postgres: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, speakerID)
	})

	got, err := GetPersonByEmail(ctx, strings.ToUpper(email))
	if err != nil {
		t.Fatalf("GetPersonByEmail postgres: %v", err)
	}
	if got == nil {
		t.Fatal("GetPersonByEmail returned nil")
	}
	if got.ID != speakerID || got.Email != email || got.Signal != "smoke."+suffix || got.TShirt != "MM" || got.Bio != "Smoke-test profile text." {
		t.Fatalf("speaker mismatch: %+v", got)
	}
	contact, err := GetShopRefundContactByEmail(ctx, strings.ToUpper(email))
	if err != nil {
		t.Fatalf("GetShopRefundContactByEmail postgres: %v", err)
	}
	if contact.Signal != "smoke."+suffix || contact.Telegram != "smoke_tg" {
		t.Fatalf("refund contact mismatch: %+v", contact)
	}
	resolution, err := ResolvePersonByEmail(ctx, strings.ToUpper(email))
	if err != nil {
		t.Fatalf("ResolvePersonByEmail postgres: %v", err)
	}
	if resolution.Person == nil || resolution.Person.ID != speakerID || resolution.Alias == nil || !resolution.Alias.IsPrimary {
		t.Fatalf("person email resolution mismatch: %+v", resolution)
	}
	aliases, err := ListPersonEmails(ctx, speakerID)
	if err != nil {
		t.Fatalf("ListPersonEmails postgres: %v", err)
	}
	if len(aliases) != 1 || aliases[0].Email != email || !aliases[0].IsPrimary {
		t.Fatalf("person aliases = %+v, want one primary %s", aliases, email)
	}
	secondary := "speaker-alias-" + suffix + "@example.test"
	token, err := CreatePersonEmailVerification(ctx, speakerID, secondary, true)
	if err != nil {
		t.Fatalf("CreatePersonEmailVerification postgres: %v", err)
	}
	competitorEmail := "speaker-competitor-" + suffix + "@example.test"
	competitorID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Verification Competitor " + suffix, Email: competitorEmail})
	if err != nil {
		t.Fatalf("create verification competitor: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, competitorID)
	})
	if _, err := CreatePersonEmailVerification(ctx, competitorID, secondary, false); err != nil {
		t.Fatalf("create competing person email verification: %v", err)
	}
	pendingEmail, requesterEmail, err := GetPendingPersonEmailVerification(ctx, token)
	if err != nil {
		t.Fatalf("GetPendingPersonEmailVerification postgres: %v", err)
	}
	if pendingEmail != secondary {
		t.Fatalf("pending verification email = %q, want %q", pendingEmail, secondary)
	}
	if requesterEmail != email {
		t.Fatalf("requesting account email = %q, want %q", requesterEmail, email)
	}
	pendingEmails, err := ListPendingPersonEmailVerifications(ctx, speakerID)
	if err != nil {
		t.Fatalf("ListPendingPersonEmailVerifications postgres: %v", err)
	}
	if len(pendingEmails) != 1 || pendingEmails[0] != secondary {
		t.Fatalf("pending verification emails = %v, want [%s]", pendingEmails, secondary)
	}
	verifiedPersonID, verifiedEmail, err := ConsumePersonEmailVerification(ctx, token)
	if err != nil {
		t.Fatalf("ConsumePersonEmailVerification postgres: %v", err)
	}
	if verifiedPersonID != speakerID || verifiedEmail != secondary {
		t.Fatalf("verified identity = %s/%s, want %s/%s", verifiedPersonID, verifiedEmail, speakerID, secondary)
	}
	pendingEmails, err = ListPendingPersonEmailVerifications(ctx, speakerID)
	if err != nil || len(pendingEmails) != 0 {
		t.Fatalf("pending verification emails after consume = %v, %v; want none", pendingEmails, err)
	}
	competingPendingEmails, err := ListPendingPersonEmailVerifications(ctx, competitorID)
	if err != nil || len(competingPendingEmails) != 0 {
		t.Fatalf("competing pending verifications after consume = %v, %v; want none", competingPendingEmails, err)
	}
	primary, err := GetPrimaryPersonEmail(ctx, speakerID)
	if err != nil || primary != secondary {
		t.Fatalf("primary after verification = %q, %v; want %q", primary, err, secondary)
	}
	if err := SetPrimaryPersonEmail(ctx, speakerID, email); err != nil {
		t.Fatalf("SetPrimaryPersonEmail postgres: %v", err)
	}
	if err := SetPrimaryPersonEmail(ctx, speakerID, secondary); err != nil {
		t.Fatalf("SetPrimaryPersonEmail back to secondary: %v", err)
	}
	if err := SetPrimaryPersonEmail(ctx, speakerID, email); err != nil {
		t.Fatalf("SetPrimaryPersonEmail back to original: %v", err)
	}
	if err := RemovePersonEmail(ctx, speakerID, secondary); err != nil {
		t.Fatalf("RemovePersonEmail postgres: %v", err)
	}
	aliases, err = ListPersonEmails(ctx, speakerID)
	if err != nil || len(aliases) != 1 || aliases[0].Email != email || !aliases[0].IsPrimary {
		t.Fatalf("person aliases after removal = %+v, %v", aliases, err)
	}
}

func TestDatabaseSmokeInsiderSubscriberProjectionRejectsStaleVersions(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Insider Projection " + suffix, Email: "projection-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id=$1::uuid`, personID) })
	asOf := time.Now().UTC()
	applied, err := ApplyInsiderSubscriberProjection(ctx, InsiderSubscriberProjection{
		PersonID: personID, SubscriberTier: "free", NewsletterStatus: "subscribed", Version: 2, AsOf: asOf,
	})
	if err != nil || !applied {
		t.Fatalf("apply projection = %t, %v", applied, err)
	}
	applied, err = ApplyInsiderSubscriberProjection(ctx, InsiderSubscriberProjection{
		PersonID: personID, SubscriberTier: "paid", NewsletterStatus: "not_subscribed", Version: 1, AsOf: asOf.Add(time.Minute),
	})
	if err != nil || applied {
		t.Fatalf("stale projection = %t, %v", applied, err)
	}
	projection, err := GetInsiderSubscriberProjection(ctx, personID)
	if err != nil || projection == nil || projection.SubscriberTier != "free" || projection.NewsletterStatus != "subscribed" || projection.Version != 2 {
		t.Fatalf("projection after stale update = %#v, %v", projection, err)
	}
}

func TestDatabaseSmokeOAuthAuthorizationCodeAndRefreshRotation(t *testing.T) {
	ctx := databaseSmokeContext(t)
	var oauthSchemaPresent bool
	if err := ctx.DB.QueryRow(ctx.DatabaseContext(), `SELECT to_regclass('public.oauth_clients') IS NOT NULL`).Scan(&oauthSchemaPresent); err != nil {
		t.Fatal(err)
	}
	if !oauthSchemaPresent {
		t.Skip("OAuth server migration is not applied to this development database")
	}
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "OAuth Smoke " + suffix, Email: "oauth-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	client := &types.OAuthClient{
		ClientID: "smoke-client-" + suffix, Name: "Smoke App", RedirectURIs: []string{"https://app.example/callback"},
		AllowedScopes: []string{"profile:self:read", "offline_access"}, TokenEndpointAuthMethod: "none", CreatedByPersonID: personID,
	}
	if err := CreateOAuthClient(ctx, client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM oauth_clients WHERE id = $1::uuid`, client.ID)
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = $1::uuid`, personID)
	})
	if err := UpsertOAuthConsent(ctx, personID, client.ID, client.AllowedScopes); err != nil {
		t.Fatal(err)
	}
	codeHash := []byte("01234567890123456789012345678901")
	if err := StoreOAuthAuthorizationCode(ctx, codeHash, &types.OAuthAuthorizationCode{
		ClientDBID: client.ID, PersonID: personID, RedirectURI: client.RedirectURIs[0], Scopes: client.AllowedScopes,
		CodeChallenge: "challenge", ExpiresAt: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	grant, err := RedeemOAuthAuthorizationCode(ctx, codeHash, client.ID, client.RedirectURIs[0], "challenge", OAuthTokenIssue{
		AccessSelector: "access-" + suffix, AccessHash: []byte("access-hash"), RefreshHash: []byte("refresh-hash-1"),
		AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour,
	})
	if err != nil || grant == nil || grant.RefreshTokenID == "" {
		t.Fatalf("grant=%+v err=%v", grant, err)
	}
	if repeated, err := RedeemOAuthAuthorizationCode(ctx, codeHash, client.ID, client.RedirectURIs[0], "challenge", OAuthTokenIssue{}); err != nil || repeated != nil {
		t.Fatalf("authorization code reused: grant=%+v err=%v", repeated, err)
	}
	rotated, err := RotateOAuthRefreshToken(ctx, []byte("refresh-hash-1"), client.ID, OAuthTokenIssue{
		AccessSelector: "access-next-" + suffix, AccessHash: []byte("access-hash-next"), RefreshHash: []byte("refresh-hash-2"),
		AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour,
	})
	if err != nil || rotated == nil || rotated.RefreshTokenID == grant.RefreshTokenID {
		t.Fatalf("rotated=%+v err=%v", rotated, err)
	}
	if replayed, err := RotateOAuthRefreshToken(ctx, []byte("refresh-hash-1"), client.ID, OAuthTokenIssue{}); err != nil || replayed != nil {
		t.Fatalf("refresh replay accepted: grant=%+v err=%v", replayed, err)
	}
	if active, _, err := FindActiveOAuthAccessToken(ctx, "access-next-"+suffix); err != nil || active != nil {
		t.Fatalf("refresh replay did not revoke family access token: token=%+v err=%v", active, err)
	}
}

func TestDatabaseSmokeOAuthPermissionEditing(t *testing.T) {
	ctx := databaseSmokeContext(t)
	var oauthSchemaPresent bool
	if err := ctx.DB.QueryRow(ctx.DatabaseContext(), `SELECT to_regclass('public.oauth_clients') IS NOT NULL`).Scan(&oauthSchemaPresent); err != nil {
		t.Fatal(err)
	}
	if !oauthSchemaPresent {
		t.Skip("OAuth server migration is not applied to this development database")
	}
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "OAuth Smoke " + suffix, Email: "oauth-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	client := &types.OAuthClient{
		ClientID: "smoke-client-" + suffix, Name: "Smoke App", RedirectURIs: []string{"https://app.example/callback"},
		AllowedScopes: []string{"profile:self:read", "offline_access"}, TokenEndpointAuthMethod: "client_secret_basic", ClientSecretHash: []byte("preserved-secret-hash"), CreatedByPersonID: personID,
	}
	if err := CreateOAuthClient(ctx, client); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM oauth_clients WHERE id = $1::uuid`, client.ID)
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = $1::uuid`, personID)
	})
	if err := UpsertOAuthConsent(ctx, personID, client.ID, client.AllowedScopes); err != nil {
		t.Fatal(err)
	}
	codeHash := []byte("01234567890123456789012345678901")
	if err := StoreOAuthAuthorizationCode(ctx, codeHash, &types.OAuthAuthorizationCode{
		ClientDBID: client.ID, PersonID: personID, RedirectURI: client.RedirectURIs[0], Scopes: client.AllowedScopes,
		CodeChallenge: "challenge", ExpiresAt: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	grant, err := RedeemOAuthAuthorizationCode(ctx, codeHash, client.ID, client.RedirectURIs[0], "challenge", OAuthTokenIssue{
		AccessSelector: "access-" + suffix, AccessHash: []byte("access-hash"), RefreshHash: []byte("refresh-hash-1"),
		AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour,
	})
	if err != nil || grant == nil || grant.RefreshTokenID == "" {
		t.Fatalf("grant=%+v err=%v", grant, err)
	}
	if repeated, err := RedeemOAuthAuthorizationCode(ctx, codeHash, client.ID, client.RedirectURIs[0], "challenge", OAuthTokenIssue{}); err != nil || repeated != nil {
		t.Fatalf("authorization code reused: grant=%+v err=%v", repeated, err)
	}
	expanded := append(append([]string{}, client.AllowedScopes...), "newsletters:self:read", "newsletters:self:write")
	if err := UpdateOAuthClientPermissions(ctx, client.ID, expanded); err != nil {
		t.Fatal(err)
	}
	updated, err := GetOAuthClient(ctx, client.ClientID)
	if err != nil || updated == nil || updated.ID != client.ID || string(updated.ClientSecretHash) != string(client.ClientSecretHash) || updated.TokenEndpointAuthMethod != client.TokenEndpointAuthMethod || len(updated.AllowedScopes) != 4 || updated.RedirectURIs[0] != client.RedirectURIs[0] {
		t.Fatalf("updated client = %+v, error=%v", updated, err)
	}
	active, _, err := FindActiveOAuthAccessToken(ctx, "access-"+suffix)
	if err != nil || active == nil || len(active.Scopes) != 2 {
		t.Fatalf("permission expansion changed existing grant: %+v, %v", active, err)
	}

	rotated, err := RotateOAuthRefreshToken(ctx, []byte("refresh-hash-1"), client.ID, OAuthTokenIssue{
		AccessSelector: "access-next-" + suffix, AccessHash: []byte("access-hash-next"), RefreshHash: []byte("refresh-hash-2"),
		AccessTTL: time.Hour, RefreshTTL: 24 * time.Hour,
	})
	if err != nil || rotated == nil || rotated.RefreshTokenID == grant.RefreshTokenID {
		t.Fatalf("rotated=%+v err=%v", rotated, err)
	}
	if len(rotated.Scopes) != 2 {
		t.Fatal("refresh expanded permissions without consent")
	}
	if err := UpdateOAuthClientPermissions(ctx, client.ID, []string{"identity:self:read"}); err != nil {
		t.Fatal(err)
	}
	if active, _, err := FindActiveOAuthAccessToken(ctx, "access-next-"+suffix); err != nil || active != nil {
		t.Fatalf("scope removal did not revoke access: %+v, %v", active, err)
	}
	if refreshed, err := RotateOAuthRefreshToken(ctx, []byte("refresh-hash-2"), client.ID, OAuthTokenIssue{}); err != nil || refreshed != nil {
		t.Fatalf("removed scopes refreshed: %+v, %v", refreshed, err)
	}
	if err := RevokeOAuthClient(ctx, client.ID); err != nil {
		t.Fatal(err)
	}
	if err := UpdateOAuthClientPermissions(ctx, client.ID, expanded); err == nil {
		t.Fatal("updated revoked app")
	}

	if replayed, err := RotateOAuthRefreshToken(ctx, []byte("refresh-hash-1"), client.ID, OAuthTokenIssue{}); err != nil || replayed != nil {
		t.Fatalf("refresh replay accepted: grant=%+v err=%v", replayed, err)
	}
	if active, _, err := FindActiveOAuthAccessToken(ctx, "access-next-"+suffix); err != nil || active != nil {
		t.Fatalf("refresh replay did not revoke family access token: token=%+v err=%v", active, err)
	}
}

func TestDatabaseSmokeNostrIdentityLookup(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	const npub = "npub10elfcs4fr0l0r8af98jlmgdh9c8tcxjvz9qkw038js35mp4dma8qzvjptg"
	const hexKey = "7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4e"
	firstID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Nostr Smoke " + suffix, Email: "nostr-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, firstID) })
	person, err := FindPersonByNostrPubkey(ctx, hexKey)
	if err != nil || person != nil {
		t.Fatalf("unverified profile Nostr lookup = %+v, %v; want no authentication credential", person, err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `
		INSERT INTO person_nostr_credentials (person_id, legacy_value)
		VALUES ($1::uuid, $2)
	`, firstID, npub); err != nil {
		t.Fatal(err)
	}
	person, err = FindPersonByNostrPubkey(ctx, hexKey)
	if err != nil || person != nil {
		t.Fatalf("legacy Nostr snapshot lookup = %+v, %v; want no authentication credential", person, err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `DELETE FROM person_nostr_credentials WHERE person_id = $1::uuid`, firstID); err != nil {
		t.Fatal(err)
	}
	credential, err := LinkNostrCredential(ctx, firstID, npub)
	if err != nil {
		t.Fatalf("link Nostr credential: %v", err)
	}
	person, err = FetchSpeakerByID(ctx, firstID)
	if err != nil || person.Nostr != npub {
		t.Fatalf("profile Nostr after link = %+v, %v; want %s", person, err, npub)
	}
	person, err = FindPersonByNostrPubkey(ctx, hexKey)
	if err != nil || person == nil || person.ID != firstID {
		t.Fatalf("linked Nostr lookup = %+v, %v", person, err)
	}

	secondID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Nostr Duplicate " + suffix, Email: "nostr-duplicate-" + suffix + "@example.test", Nostr: "nostr:" + npub})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, secondID) })
	if _, err := LinkNostrCredential(ctx, secondID, hexKey); !errors.Is(err, ErrNostrPubkeyConflict) {
		t.Fatalf("link duplicate Nostr credential returned %v", err)
	}
	const anotherHexKey = "7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4f"
	if _, err := LinkNostrCredential(ctx, firstID, anotherHexKey); !errors.Is(err, ErrNostrCredentialLinked) {
		t.Fatalf("link second Nostr credential returned %v", err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `UPDATE people SET nostr = 'stale-profile-key' WHERE id = $1::uuid`, firstID); err != nil {
		t.Fatal(err)
	}
	if updated, err := ReconcileNostrCredentialProfiles(ctx); err != nil || updated < 1 {
		t.Fatalf("reconcile Nostr profiles updated %d: %v", updated, err)
	}
	person, err = FetchSpeakerByID(ctx, firstID)
	if err != nil || person.Nostr != npub {
		t.Fatalf("profile Nostr after reconciliation = %+v, %v; want %s", person, err, npub)
	}
	if _, err := ctx.DB.Exec(context.Background(), `UPDATE people SET nostr = 'stale-profile-key' WHERE id = $1::uuid`, firstID); err != nil {
		t.Fatal(err)
	}
	if err := VerifyNostrCredential(ctx, credential.ID, firstID, hexKey); err != nil {
		t.Fatalf("verify Nostr credential: %v", err)
	}
	person, err = FetchSpeakerByID(ctx, firstID)
	if err != nil || person.Nostr != npub {
		t.Fatalf("profile Nostr after sign-in verification = %+v, %v; want %s", person, err, npub)
	}
	if err := UpdateSpeaker(ctx, firstID, SpeakerUpdate{Nostr: NostrPubkeyDisplay(anotherHexKey)}); err != nil {
		t.Fatalf("update profile with linked Nostr credential: %v", err)
	}
	person, err = FetchSpeakerByID(ctx, firstID)
	if err != nil || person.Nostr != npub {
		t.Fatalf("profile Nostr after profile edit = %+v, %v; want linked %s", person, err, npub)
	}
	removed, err := UnlinkNostrCredential(ctx, firstID, credential.ID)
	if err != nil || removed == nil {
		t.Fatalf("unlink Nostr credential = %+v, %v", removed, err)
	}
	if person, err := FindPersonByNostrPubkey(ctx, hexKey); err != nil || person != nil {
		t.Fatalf("Nostr lookup after unlink = %+v, %v", person, err)
	}
	person, err = FetchSpeakerByID(ctx, firstID)
	if err != nil || person.Nostr != "" {
		t.Fatalf("profile Nostr after unlink = %+v, %v; want empty", person, err)
	}
}

func TestDatabaseSmokePasswordCredentialAndReset(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	email := "password-" + suffix + "@example.test"
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Password Smoke " + suffix, Email: email})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, personID) })

	version, err := PersonSessionVersion(ctx, personID)
	if err != nil || version != 1 {
		t.Fatalf("initial session version = %d, %v; want 1", version, err)
	}
	version, replaced, err := SetPersonPassword(ctx, personID, "test-password-hash")
	if err != nil || version != 1 || replaced {
		t.Fatalf("add password = version %d, replaced %t, %v; want version 1 without replacement", version, replaced, err)
	}
	credential, err := GetPersonPasswordCredential(ctx, personID)
	if err != nil || credential == nil || credential.PasswordHash != "test-password-hash" {
		t.Fatalf("password credential = %+v, %v", credential, err)
	}
	version, replaced, err = SetPersonPassword(ctx, personID, "updated-password-hash")
	if err != nil || version != 2 || !replaced {
		t.Fatalf("replace password = version %d, replaced %t, %v; want version 2 with replacement", version, replaced, err)
	}
	token, err := CreatePasswordResetToken(ctx, personID, email, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	apiSelector := "password-reset-api-" + suffix
	apiDigest := bytes.Repeat([]byte{0x5a}, 32)
	if _, err := CreatePersonAPIToken(ctx, personID, "Password reset survivor", apiSelector, apiDigest, []string{"profile:self:read"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	valid, err := PasswordResetTokenValid(ctx, token)
	if err != nil || !valid {
		t.Fatalf("new password reset token valid = %t, %v", valid, err)
	}
	resetPersonID, version, err := ConsumePasswordResetToken(ctx, token, "replacement-password-hash")
	if err != nil || resetPersonID != personID || version != 3 {
		t.Fatalf("consume password reset = %s, %d, %v", resetPersonID, version, err)
	}
	if _, _, err := ConsumePasswordResetToken(ctx, token, "replayed-password-hash"); !errors.Is(err, ErrPasswordResetTokenInvalid) {
		t.Fatalf("reset token replay returned %v", err)
	}
	credential, err = GetPersonPasswordCredential(ctx, personID)
	if err != nil || credential == nil || credential.PasswordHash != "replacement-password-hash" {
		t.Fatalf("reset password credential = %+v, %v", credential, err)
	}
	activeAPI, err := FindActiveAPIToken(ctx, apiSelector)
	if err != nil || activeAPI == nil || !bytes.Equal(activeAPI.TokenHash, apiDigest) {
		t.Fatalf("API token after password reset = %+v, %v; want active token", activeAPI, err)
	}
	version, err = RevokePersonSessions(ctx, personID)
	if err != nil || version != 4 {
		t.Fatalf("revoke person sessions = %d, %v; want 4", version, err)
	}
}

func TestDatabaseSmokeAuthRateLimit(t *testing.T) {
	ctx := databaseSmokeContext(t)
	key := []byte("01234567890123456789012345678901")
	expiredKey := []byte("expired-auth-rate-limit-key-0001")
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM auth_rate_limits WHERE key_hash = ANY($1)`, [][]byte{key, expiredKey})
	})
	if _, err := ctx.DB.Exec(ctx.DatabaseContext(), `
		INSERT INTO auth_rate_limits (key_hash, window_started_at, attempt_count, updated_at, expires_at)
		VALUES ($1, now() - interval '2 hours', 1, now() - interval '2 hours', now() - interval '1 hour')
	`, expiredKey); err != nil {
		t.Fatal(err)
	}
	allowed, err := ConsumeAuthRateLimit(ctx, key, 1, time.Minute)
	if err != nil || !allowed {
		t.Fatalf("first rate-limit attempt = %t, %v; want allowed", allowed, err)
	}
	allowed, err = ConsumeAuthRateLimit(ctx, key, 1, time.Minute)
	if err != nil || allowed {
		t.Fatalf("second rate-limit attempt = %t, %v; want denied", allowed, err)
	}
	var expiredExists bool
	if err := ctx.DB.QueryRow(ctx.DatabaseContext(), `SELECT EXISTS (SELECT 1 FROM auth_rate_limits WHERE key_hash = $1)`, expiredKey).Scan(&expiredExists); err != nil {
		t.Fatal(err)
	}
	if expiredExists {
		t.Fatal("expired auth rate-limit bucket was not pruned")
	}
}

func TestDatabaseSmokeMagicLoginTokenIsOneUse(t *testing.T) {
	ctx := databaseSmokeContext(t)
	email := "magic-login-" + databaseSmokeSuffix() + "@example.test"
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM magic_login_tokens WHERE email = $1::citext`, email)
	})
	token, err := CreateMagicLoginToken(ctx, email, "/dashboard/settings")
	if err != nil {
		t.Fatal(err)
	}
	valid, err := MagicLoginTokenValid(ctx, token)
	if err != nil || !valid {
		t.Fatalf("new magic token valid = %t, %v", valid, err)
	}
	gotEmail, gotNext, valid, found, err := LookupMagicLoginToken(ctx, token)
	if err != nil || !found || !valid || gotEmail != email || gotNext != "/dashboard/settings" {
		t.Fatalf("lookup magic token = %q, %q, valid=%t, found=%t, %v", gotEmail, gotNext, valid, found, err)
	}
	gotEmail, gotNext, err = ConsumeMagicLoginToken(ctx, token)
	if err != nil || gotEmail != email || gotNext != "/dashboard/settings" {
		t.Fatalf("consume magic token = %q, %q, %v", gotEmail, gotNext, err)
	}
	if _, _, err := ConsumeMagicLoginToken(ctx, token); !errors.Is(err, ErrMagicLoginTokenInvalid) {
		t.Fatalf("magic token replay returned %v", err)
	}
	_, _, valid, found, err = LookupMagicLoginToken(ctx, token)
	if err != nil || !found || valid {
		t.Fatalf("consumed magic token lookup = valid=%t, found=%t, %v", valid, found, err)
	}
}

func TestDatabaseSmokePasskeyCredential(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Passkey Smoke " + suffix, Email: "passkey-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, personID) })
	credential := &webauthn.Credential{ID: []byte("credential-" + suffix), PublicKey: []byte("test-public-key")}
	stored, err := CreatePersonPasskeyCredential(ctx, personID, "Test laptop", credential)
	if err != nil {
		t.Fatal(err)
	}
	ownerID, err := FindPasskeyOwner(ctx, credential.ID)
	if err != nil || ownerID != personID {
		t.Fatalf("passkey owner = %q, %v; want %q", ownerID, err, personID)
	}
	listed, err := ListPersonPasskeyCredentials(ctx, personID)
	if err != nil || len(listed) != 1 || listed[0].DisplayName != "Test laptop" {
		t.Fatalf("listed passkeys = %+v, %v", listed, err)
	}
	credential.Authenticator.SignCount = 2
	if err := UpdatePersonPasskeyCredentialUse(ctx, personID, credential); err != nil {
		t.Fatal(err)
	}
	removed, err := UnlinkPersonPasskeyCredential(ctx, personID, stored.ID)
	if err != nil || removed == nil {
		t.Fatalf("removed passkey = %+v, %v", removed, err)
	}
	if ownerID, err := FindPasskeyOwner(ctx, credential.ID); err != nil || ownerID != "" {
		t.Fatalf("passkey owner after removal = %q, %v", ownerID, err)
	}
}

func TestDatabaseSmokeAPITokenCredential(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "API Token Smoke " + suffix, Email: "api-token-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, personID) })
	digest := make([]byte, 32)
	for index := range digest {
		digest[index] = byte(index)
	}
	stored, err := CreatePersonAPIToken(ctx, personID, "Smoke integration", "selector-"+suffix, digest, []string{"profile:self:read"}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	listed, err := ListPersonAPITokens(ctx, personID)
	if err != nil || len(listed) != 1 || listed[0].ID != stored.ID || listed[0].Name != "Smoke integration" {
		t.Fatalf("listed API tokens = %+v, %v", listed, err)
	}
	active, err := FindActiveAPIToken(ctx, "selector-"+suffix)
	if err != nil || active == nil || active.Token.PersonID != personID || !bytes.Equal(active.TokenHash, digest) {
		t.Fatalf("active API token = %+v, %v", active, err)
	}
	if err := MarkPersonAPITokenUsed(ctx, stored.ID); err != nil {
		t.Fatal(err)
	}
	revoked, err := RevokePersonAPIToken(ctx, personID, stored.ID)
	if err != nil || revoked == nil || revoked.RevokedAt == nil {
		t.Fatalf("revoked API token = %+v, %v", revoked, err)
	}
	if active, err := FindActiveAPIToken(ctx, "selector-"+suffix); err != nil || active != nil {
		t.Fatalf("active API token after revoke = %+v, %v", active, err)
	}
}

func TestDatabaseSmokeSponsorBillingTokenUpgrade(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	personID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Token Upgrade " + suffix, Email: "token-upgrade-" + suffix + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), "DELETE FROM people WHERE id::text = $1", personID) })
	digest := bytes.Repeat([]byte{17}, 32)
	newToken := func(label string, scopes []string) *types.PersonAPIToken {
		t.Helper()
		token, err := CreatePersonAPIToken(ctx, personID, label, label+"-"+suffix, digest, scopes, time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	upgrade := func(owner, id, want string) {
		t.Helper()
		name, err := EnableTokenSponsorBilling(ctx, owner, id)
		if err != nil || name != want {
			t.Fatalf("upgrade returned %q, %v; want %q", name, err, want)
		}
	}
	token := newToken("accounts", []string{"shop:accounting:read", "profile:self:read"})
	upgrade(personID, token.ID, "")
	if err := UpdateSpeakerRoles(ctx, personID, []string{"accts-admin"}); err != nil {
		t.Fatal(err)
	}
	upgrade("00000000-0000-4000-8000-000000000001", token.ID, "")
	upgrade(personID, newToken("personal", []string{"profile:self:read"}).ID, "")
	revoked := newToken("revoked", []string{"shop:accounting:read"})
	if _, err := RevokePersonAPIToken(ctx, personID, revoked.ID); err != nil {
		t.Fatal(err)
	}
	upgrade(personID, revoked.ID, "")
	expired := newToken("expired", []string{"shop:accounting:read"})
	if _, err := ctx.DB.Exec(ctx.DatabaseContext(), "UPDATE person_api_tokens SET created_at=now()-interval '2 days', expires_at=now()-interval '1 day' WHERE id=$1::uuid", expired.ID); err != nil {
		t.Fatal(err)
	}
	upgrade(personID, expired.ID, "")
	upgrade(personID, token.ID, token.Name)
	upgrade(personID, token.ID, "")
	active, err := FindActiveAPIToken(ctx, "accounts-"+suffix)
	if err != nil || active == nil || active.Token.ID != token.ID || !active.Token.ExpiresAt.Equal(token.ExpiresAt) || !bytes.Equal(active.TokenHash, digest) ||
		!slices.Equal(active.Token.Scopes, []string{"shop:accounting:read", "profile:self:read", "sponsorships:billing:write"}) {
		t.Fatal("upgrade did not preserve the existing token, grants and expiry", err)
	}
}

func TestDatabaseSmokePersonMergeAndUndo(t *testing.T) {
	ctx := databaseSmokeContext(t)
	suffix := databaseSmokeSuffix()
	canonicalEmail := "merge-destination-" + suffix + "@example.test"
	sourceEmail := "merge-source-" + suffix + "@example.test"
	canonicalID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Merge Destination " + suffix, Email: canonicalEmail})
	if err != nil {
		t.Fatalf("create merge destination: %v", err)
	}
	sourceID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Merge Source " + suffix, Email: sourceEmail})
	if err != nil {
		t.Fatalf("create merge source: %v", err)
	}
	refBefore := "merge-before-" + suffix
	refAfter := "merge-after-" + suffix
	var eventID string
	var mergeRequestIDs []string
	var oauthIdentityID string
	var authAuditEventID string
	t.Cleanup(func() {
		if authAuditEventID != "" {
			_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM auth_audit_events WHERE id = $1::uuid`, authAuditEventID)
		}
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM registrations WHERE ref_id = ANY($1::text[])`, []string{refBefore, refAfter})
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people_roles WHERE person_id = ANY($1::uuid[])`, []string{canonicalID, sourceID})
		if len(mergeRequestIDs) > 0 {
			_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM person_merge_requests WHERE id = ANY($1::uuid[])`, mergeRequestIDs)
		}
		if eventID != "" {
			_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM person_merge_events WHERE id = $1::uuid`, eventID)
		}
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = ANY($1::uuid[])`, []string{canonicalID, sourceID})
	})
	linkedOAuth, err := LinkOAuthIdentity(ctx, sourceID, &types.PersonOAuthIdentity{
		Provider: "github", Subject: "smoke-" + suffix, Username: "merge-source-" + suffix,
		Email: sourceEmail, EmailVerified: true,
	})
	if err != nil {
		t.Fatalf("link source OAuth identity: %v", err)
	}
	if _, err := LinkOAuthIdentity(ctx, sourceID, &types.PersonOAuthIdentity{
		Provider: "github", Subject: "different-" + suffix, Username: "different",
	}); !errors.Is(err, ErrOAuthProviderLinked) {
		t.Fatalf("second GitHub identity for one person returned %v, want ErrOAuthProviderLinked", err)
	}
	if _, err := LinkOAuthIdentity(ctx, canonicalID, &types.PersonOAuthIdentity{
		Provider: "github", Subject: "smoke-" + suffix, Username: "attacker",
	}); !errors.Is(err, ErrOAuthIdentityLinked) {
		t.Fatalf("link another person's OAuth identity returned %v, want ErrOAuthIdentityLinked", err)
	}
	oauthIdentityID = linkedOAuth.ID
	if err := RecordAuthAuditEvent(ctx, &types.AuthAuditEvent{PersonID: sourceID, Method: "github", Event: "smoke_login"}); err != nil {
		t.Fatalf("record source auth audit: %v", err)
	}
	if err := ctx.DB.QueryRow(context.Background(), `SELECT id::text FROM auth_audit_events WHERE person_id = $1::uuid AND event = 'smoke_login'`, sourceID).Scan(&authAuditEventID); err != nil {
		t.Fatalf("load source auth audit: %v", err)
	}

	if _, err := ctx.DB.Exec(context.Background(), `
		INSERT INTO registrations (ref_id, email, item_bought, person_id)
		VALUES ($1, $2::citext, 'source ticket', $3::uuid)
	`, refBefore, sourceEmail, sourceID); err != nil {
		t.Fatalf("insert source registration: %v", err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `
		INSERT INTO people_roles (person_id, scope, position)
		VALUES ($1::uuid, 'global', 'staff'), ($2::uuid, 'global', 'staff')
	`, canonicalID, sourceID); err != nil {
		t.Fatalf("insert duplicate role: %v", err)
	}

	preview, err := PreviewPersonMerge(ctx, canonicalID, sourceID)
	if err != nil {
		t.Fatalf("PreviewPersonMerge: %v", err)
	}
	if len(preview.Conflicts) != 0 {
		t.Fatalf("unexpected merge conflicts: %+v", preview.Conflicts)
	}
	mergeRequest, confirmationToken, err := CreatePersonMergeRequest(ctx, canonicalID, sourceEmail)
	if err != nil {
		t.Fatalf("CreatePersonMergeRequest: %v", err)
	}
	if mergeRequest.RequesterPersonID != canonicalID || mergeRequest.TargetPersonID != sourceID || mergeRequest.Status != "awaiting_confirmation" {
		t.Fatalf("merge request = %+v", mergeRequest)
	}
	mergeRequestIDs = append(mergeRequestIDs, mergeRequest.ID)
	competitorEmail := "merge-competitor-" + suffix + "@example.test"
	competitorID, err := CreateSpeaker(ctx, SpeakerInput{Name: "Merge Competitor " + suffix, Email: competitorEmail})
	if err != nil {
		t.Fatalf("create merge competitor: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, competitorID)
	})
	competingRequest, _, err := CreatePersonMergeRequest(ctx, competitorID, sourceEmail)
	if err != nil {
		t.Fatalf("create competing merge request: %v", err)
	}
	mergeRequestIDs = append(mergeRequestIDs, competingRequest.ID)
	mergeRequest, newlyConfirmed, err := ConfirmPersonMergeRequest(ctx, confirmationToken)
	if err != nil {
		t.Fatalf("ConfirmPersonMergeRequest: %v", err)
	}
	if !newlyConfirmed || mergeRequest.Status != "pending" || mergeRequest.ConfirmedAt == nil {
		t.Fatalf("confirmed merge request = %+v", mergeRequest)
	}
	decisions := make(map[string]PersonMergeDecision, len(preview.Fields))
	for _, field := range preview.Fields {
		value := field.Canonical
		choice := "canonical"
		if field.Spec.Key == "name" {
			value = field.Source
			choice = "source"
		}
		decisions[field.Spec.Key] = PersonMergeDecision{Choice: choice, Value: value}
	}
	eventID, err = MergePeople(ctx, PersonMergeInput{
		CanonicalPersonID: canonicalID,
		SourcePersonID:    sourceID,
		MergedByPersonID:  canonicalID,
		MergeRequestID:    mergeRequest.ID,
		Decisions:         decisions,
	})
	if err != nil {
		t.Fatalf("MergePeople: %v", err)
	}
	completedRequest, err := GetPersonMergeRequest(ctx, mergeRequest.ID)
	if err != nil || completedRequest == nil || completedRequest.Status != "merged" || completedRequest.MergeEventID != eventID {
		t.Fatalf("completed merge request = %+v, %v", completedRequest, err)
	}
	competingRequest, err = GetPersonMergeRequest(ctx, competingRequest.ID)
	if err != nil || competingRequest == nil || competingRequest.Status != "superseded" {
		t.Fatalf("competing merge request after merge = %+v, %v; want superseded", competingRequest, err)
	}

	resolution, err := ResolvePersonByEmail(ctx, sourceEmail)
	if err != nil || resolution.Person == nil || resolution.Person.ID != canonicalID {
		t.Fatalf("source alias after merge = %+v, %v", resolution, err)
	}
	var registrationPersonID, itemBought string
	if err := ctx.DB.QueryRow(context.Background(), `SELECT person_id::text, item_bought FROM registrations WHERE ref_id = $1`, refBefore).Scan(&registrationPersonID, &itemBought); err != nil {
		t.Fatalf("load moved registration: %v", err)
	}
	if registrationPersonID != canonicalID || itemBought != "source ticket" {
		t.Fatalf("moved registration = %s/%s, want %s/source ticket", registrationPersonID, itemBought, canonicalID)
	}
	mergedOAuth, err := FindOAuthIdentity(ctx, "github", "smoke-"+suffix)
	if err != nil || mergedOAuth == nil || mergedOAuth.PersonID != canonicalID || mergedOAuth.ID != oauthIdentityID {
		t.Fatalf("merged OAuth identity = %+v, %v", mergedOAuth, err)
	}
	var mergedAuditPersonID string
	if err := ctx.DB.QueryRow(context.Background(), `SELECT person_id::text FROM auth_audit_events WHERE id = $1::uuid`, authAuditEventID).Scan(&mergedAuditPersonID); err != nil || mergedAuditPersonID != canonicalID {
		t.Fatalf("merged auth audit owner = %q, %v", mergedAuditPersonID, err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `
		INSERT INTO registrations (ref_id, email, item_bought, person_id)
		VALUES ($1, $2::citext, 'post-merge ticket', $3::uuid)
	`, refAfter, canonicalEmail, canonicalID); err != nil {
		t.Fatalf("insert post-merge registration: %v", err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `UPDATE registrations SET item_bought = 'changed after merge' WHERE ref_id = $1`, refBefore); err != nil {
		t.Fatalf("change moved registration: %v", err)
	}
	if _, err := ctx.DB.Exec(context.Background(), `UPDATE people SET name = 'Changed Destination' WHERE id = $1::uuid`, canonicalID); err != nil {
		t.Fatalf("change destination profile: %v", err)
	}

	undoPreview, err := GetPersonMergeUndoPreview(ctx, eventID)
	if err != nil {
		t.Fatalf("GetPersonMergeUndoPreview: %v", err)
	}
	if !undoPreview.Changed || len(undoPreview.Groups) < 2 {
		t.Fatalf("undo warning = %+v, want profile and relationship changes", undoPreview.Groups)
	}
	if err := UndoPersonMerge(ctx, eventID, canonicalID, undoPreview); err != nil {
		t.Fatalf("UndoPersonMerge: %v", err)
	}
	revertedRequest, err := GetPersonMergeRequest(ctx, mergeRequest.ID)
	if err != nil || revertedRequest == nil || revertedRequest.Status != "reverted" {
		t.Fatalf("reverted merge request = %+v, %v", revertedRequest, err)
	}

	canonical, err := FetchSpeakerByID(ctx, canonicalID)
	if err != nil || canonical == nil || canonical.Name != "Merge Destination "+suffix {
		t.Fatalf("restored destination = %+v, %v", canonical, err)
	}
	source, err := FetchSpeakerByID(ctx, sourceID)
	if err != nil || source == nil || source.Name != "Merge Source "+suffix {
		t.Fatalf("restored source = %+v, %v", source, err)
	}
	if err := ctx.DB.QueryRow(context.Background(), `SELECT person_id::text, item_bought FROM registrations WHERE ref_id = $1`, refBefore).Scan(&registrationPersonID, &itemBought); err != nil {
		t.Fatalf("load restored registration: %v", err)
	}
	if registrationPersonID != sourceID || itemBought != "source ticket" {
		t.Fatalf("restored registration = %s/%s, want %s/source ticket", registrationPersonID, itemBought, sourceID)
	}
	restoredOAuth, err := FindOAuthIdentity(ctx, "github", "smoke-"+suffix)
	if err != nil || restoredOAuth == nil || restoredOAuth.PersonID != sourceID || restoredOAuth.ID != oauthIdentityID {
		t.Fatalf("restored OAuth identity = %+v, %v", restoredOAuth, err)
	}
	var restoredAuditPersonID string
	if err := ctx.DB.QueryRow(context.Background(), `SELECT person_id::text FROM auth_audit_events WHERE id = $1::uuid`, authAuditEventID).Scan(&restoredAuditPersonID); err != nil || restoredAuditPersonID != sourceID {
		t.Fatalf("restored auth audit owner = %q, %v", restoredAuditPersonID, err)
	}
	if err := ctx.DB.QueryRow(context.Background(), `SELECT person_id::text FROM registrations WHERE ref_id = $1`, refAfter).Scan(&registrationPersonID); err != nil {
		t.Fatalf("load retained registration: %v", err)
	}
	if registrationPersonID != canonicalID {
		t.Fatalf("post-merge registration owner = %s, want %s", registrationPersonID, canonicalID)
	}
}

func TestDatabaseSmokePersonMergeManifestCoversPeopleForeignKeys(t *testing.T) {
	ctx := databaseSmokeContext(t)
	rows, err := ctx.DB.Query(ctx.DatabaseContext(), `
		SELECT constraint_table.table_name, constraint_column.column_name
		FROM information_schema.table_constraints constraint_table
		JOIN information_schema.key_column_usage constraint_column
			USING (constraint_catalog, constraint_schema, constraint_name)
		JOIN information_schema.constraint_column_usage referenced_column
			USING (constraint_catalog, constraint_schema, constraint_name)
		WHERE constraint_table.constraint_type = 'FOREIGN KEY'
			AND referenced_column.table_name = 'people'
			AND referenced_column.column_name = 'id'
	`)
	if err != nil {
		t.Fatalf("list people foreign keys: %v", err)
	}
	defer rows.Close()
	covered := map[string]bool{
		"person_emails.person_id":          true,
		"person_email_conflicts.person_id": true,
	}
	for _, spec := range personMergeRelationshipSpecs {
		covered[spec.Table+"."+spec.PersonColumn] = true
	}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatalf("scan people foreign key: %v", err)
		}
		if !covered[table+"."+column] {
			t.Errorf("person merge manifest does not cover %s.%s", table, column)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate people foreign keys: %v", err)
	}
}

func TestDatabaseSmokeDiscountScopedToConference(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, tag := insertSmokeConference(t, ctx)
	code := "SMOKE" + strings.ToUpper(databaseSmokeSuffix())

	discountID, err := CreateDiscount(ctx, DiscountInput{
		CodeName:     code,
		DiscountExpr: "%42",
		ConfRef:      confID,
	})
	if err != nil {
		t.Fatalf("CreateDiscount postgres: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM discounts WHERE id::text = $1 OR code_name = $2`, discountID, code)
	})

	found, err := FindDiscount(ctx, strings.ToLower(code))
	if err != nil {
		t.Fatalf("FindDiscount postgres: %v", err)
	}
	if found == nil {
		t.Fatalf("FindDiscount(%q) returned nil", code)
	}
	if found.Ref != discountID || found.CodeName != code || found.DiscType != '%' || found.Amount != 42 {
		t.Fatalf("discount mismatch: %+v", found)
	}
	if len(found.ConfRef) != 1 || found.ConfRef[0] != confID {
		t.Fatalf("discount conf refs = %v, want [%s] for %s", found.ConfRef, confID, tag)
	}
}

func TestDatabaseSmokeVolunteerInfoOrientationUpdate(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, _ := insertSmokeConference(t, ctx)

	var volInfoID string
	err := ctx.DB.QueryRow(context.Background(), `
		INSERT INTO volunteer_info (conference_id, notes)
		VALUES ($1::uuid, 'smoke volunteer info')
		RETURNING id::text
	`, confID).Scan(&volInfoID)
	if err != nil {
		t.Fatalf("insert volunteer_info: %v", err)
	}

	start := time.Date(2026, 7, 1, 14, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Minute)
	link := "https://example.test/orientation/" + databaseSmokeSuffix()
	if err := UpdateVolInfoOrientation(ctx, volInfoID, start, end, link); err != nil {
		t.Fatalf("UpdateVolInfoOrientation postgres: %v", err)
	}

	info, err := GetVolInfo(ctx, confID)
	if err != nil {
		t.Fatalf("GetVolInfo postgres: %v", err)
	}
	if info.Ref != volInfoID || info.OrientLink != link {
		t.Fatalf("volinfo mismatch: %+v", info)
	}
	if info.OrientTimes == nil || !info.OrientTimes.Start.Equal(start) || info.OrientTimes.End == nil || !info.OrientTimes.End.Equal(end) {
		t.Fatalf("volinfo orientation times = %+v, want %s - %s", info.OrientTimes, start, end)
	}
}

func TestDatabaseSmokeConfTalkScheduleUsesConferenceTimezone(t *testing.T) {
	ctx := databaseSmokeContext(t)
	tag := "smoke-nairobi-" + databaseSmokeSuffix()

	var confID string
	err := ctx.DB.QueryRow(context.Background(), `
		INSERT INTO conferences (
			tag, active, description, date_desc, start_date, end_date, timezone, location, venue
		)
		VALUES (
			$1, true, 'Nairobi Smoke Test Conf', 'July 1-2, 2026',
			'2026-07-01 00:00:00+03', '2026-07-02 23:59:00+03',
			'Africa/Nairobi', 'Nairobi', 'Smoke Venue'
		)
		RETURNING id::text
	`, tag).Scan(&confID)
	if err != nil {
		t.Fatalf("insert nairobi conference: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM conferences WHERE id::text = $1 OR tag = $2`, confID, tag)
	})

	var confTalkID string
	err = ctx.DB.QueryRow(context.Background(), `
		INSERT INTO conf_talks (conference_id, scheduled_start, scheduled_end, venue)
		VALUES ($1::uuid, '2026-07-01 10:00:00+03', '2026-07-01 10:45:00+03', 'Mainstage')
		RETURNING id::text
	`, confID).Scan(&confTalkID)
	if err != nil {
		t.Fatalf("insert nairobi conf talk: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM conf_talks WHERE id::text = $1`, confTalkID)
	})

	talks, err := queryConfTalksPostgres(ctx, "WHERE conf_talks.id::text = $1", []interface{}{confTalkID}, map[string]*types.Proposal{})
	if err != nil {
		t.Fatalf("queryConfTalksPostgres: %v", err)
	}
	if len(talks) != 1 {
		t.Fatalf("queryConfTalksPostgres returned %d talks, want 1", len(talks))
	}

	sched := talks[0].Sched
	if sched == nil || sched.End == nil {
		t.Fatalf("schedule missing: %+v", talks[0])
	}
	if got := sched.Start.Location().String(); got != "Africa/Nairobi" {
		t.Fatalf("start location = %q, want Africa/Nairobi", got)
	}
	if sched.Start.Hour() != 10 || sched.Start.Minute() != 0 {
		t.Fatalf("start time = %s, want 10:00 Africa/Nairobi", sched.Start)
	}
	if got := sched.End.Location().String(); got != "Africa/Nairobi" {
		t.Fatalf("end location = %q, want Africa/Nairobi", got)
	}
	if sched.End.Hour() != 10 || sched.End.Minute() != 45 {
		t.Fatalf("end time = %s, want 10:45 Africa/Nairobi", *sched.End)
	}
}

func TestDatabaseSmokeCreateConfTalkReusesScheduledProposalRow(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, tag := insertSmokeConference(t, ctx)
	suffix := databaseSmokeSuffix()

	var proposalID string
	err := ctx.DB.QueryRow(context.Background(), `
		INSERT INTO proposals (conference_id, title, status)
		VALUES ($1::uuid, $2, 'Accepted')
		RETURNING id::text
	`, confID, "Scheduled Proposal "+suffix).Scan(&proposalID)
	if err != nil {
		t.Fatalf("insert proposal: %v", err)
	}

	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	var scheduledID string
	err = ctx.DB.QueryRow(context.Background(), `
		INSERT INTO conf_talks (conference_id, proposal_id, scheduled_start, scheduled_end, venue)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'Mainstage')
		RETURNING id::text
	`, confID, proposalID, start, end).Scan(&scheduledID)
	if err != nil {
		t.Fatalf("insert scheduled conf talk: %v", err)
	}

	gotID, err := CreateConfTalk(ctx, ConfTalkInput{
		ConfTag:    tag,
		ProposalID: proposalID,
	})
	if err != nil {
		t.Fatalf("CreateConfTalk: %v", err)
	}
	if gotID != scheduledID {
		t.Fatalf("CreateConfTalk returned %s, want existing scheduled row %s", gotID, scheduledID)
	}
	if err := UpdateConfTalkSchedule(ctx, gotID, "Mainstage", start, end); err != nil {
		t.Fatalf("UpdateConfTalkSchedule existing row: %v", err)
	}

	var count int
	if err := ctx.DB.QueryRow(context.Background(), `
		SELECT count(*)
		FROM conf_talks
		WHERE proposal_id = $1::uuid
			AND archived_at IS NULL
	`, proposalID).Scan(&count); err != nil {
		t.Fatalf("count conf talks: %v", err)
	}
	if count != 1 {
		t.Fatalf("active conf_talks for proposal = %d, want 1", count)
	}
}

func TestDatabaseSmokeAtomicScheduleUpdatesSerializeAndRejectSpeakerOverlap(t *testing.T) {
	ctx := databaseSmokeContext(t)
	conferenceID, _ := insertSmokeConference(t, ctx)
	ids := make([]string, 2)
	proposalIDs := make([]string, len(ids))
	for index := range ids {
		if err := ctx.DB.QueryRow(context.Background(), `
			INSERT INTO proposals (conference_id, title, status)
			VALUES ($1::uuid, $2, 'Accepted')
			RETURNING id::text
		`, conferenceID, fmt.Sprintf("Concurrent schedule talk %d", index+1)).Scan(&proposalIDs[index]); err != nil {
			t.Fatalf("insert concurrent schedule proposal %d: %v", index, err)
		}
		if err := ctx.DB.QueryRow(context.Background(), `
			INSERT INTO conf_talks (conference_id, proposal_id)
			VALUES ($1::uuid, $2::uuid)
			RETURNING id::text
		`, conferenceID, proposalIDs[index]).Scan(&ids[index]); err != nil {
			t.Fatalf("insert concurrent schedule talk %d: %v", index, err)
		}
	}

	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	gate := make(chan struct{})
	type result struct {
		conflict ScheduleConflict
		err      error
	}
	results := make(chan result, len(ids))
	for _, id := range ids {
		go func(confTalkID string) {
			<-gate
			conflict, err := UpdateConfTalkScheduleAtomic(ctx, confTalkID, "Mainstage", start, end)
			results <- result{conflict: conflict, err: err}
		}(id)
	}
	close(gate)

	winners, conflicts := 0, 0
	for range ids {
		outcome := <-results
		if outcome.err != nil {
			t.Fatalf("concurrent schedule update: %v", outcome.err)
		}
		switch outcome.conflict {
		case ScheduleConflictNone:
			winners++
		case ScheduleConflictVenue:
			conflicts++
		default:
			t.Fatalf("unexpected schedule conflict %q", outcome.conflict)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("concurrent schedule outcomes: winners=%d venue_conflicts=%d", winners, conflicts)
	}

	var personID, speakerConfID string
	if err := ctx.DB.QueryRow(context.Background(), `INSERT INTO people (name) VALUES ('Concurrent Speaker') RETURNING id::text`).Scan(&personID); err != nil {
		t.Fatalf("insert concurrent speaker: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = $1::uuid`, personID)
	})
	if err := ctx.DB.QueryRow(context.Background(), `INSERT INTO speaker_confs (speaker_id) VALUES ($1::uuid) RETURNING id::text`, personID).Scan(&speakerConfID); err != nil {
		t.Fatalf("insert concurrent speaker conference: %v", err)
	}
	for _, proposalID := range proposalIDs {
		if _, err := ctx.DB.Exec(context.Background(), `
			INSERT INTO proposals_speaker_confs (proposal_id, speaker_conf_id)
			VALUES ($1::uuid, $2::uuid)
		`, proposalID, speakerConfID); err != nil {
			t.Fatalf("link concurrent proposal speaker: %v", err)
		}
	}
	var unscheduledID string
	if err := ctx.DB.QueryRow(context.Background(), `
		SELECT id::text FROM conf_talks
		WHERE conference_id = $1::uuid AND scheduled_start IS NULL
	`, conferenceID).Scan(&unscheduledID); err != nil {
		t.Fatalf("find losing concurrent talk: %v", err)
	}
	conflict, err := UpdateConfTalkScheduleAtomic(ctx, unscheduledID, "Second stage", start, end)
	if err != nil {
		t.Fatalf("check atomic speaker collision: %v", err)
	}
	if conflict != ScheduleConflictSpeaker {
		t.Fatalf("atomic speaker collision = %q, want %q", conflict, ScheduleConflictSpeaker)
	}
}

func TestDatabaseSmokeUpsertSpeakerConfNormalizesNilAvailability(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, tag := insertSmokeConference(t, ctx)
	suffix := databaseSmokeSuffix()

	speakerID, err := CreateSpeaker(ctx, SpeakerInput{
		Name:  "Smoke SpeakerConf " + suffix,
		Email: "speakerconf-" + suffix + "@example.test",
	})
	if err != nil {
		t.Fatalf("insert person: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id::text = $1`, speakerID)
	})

	proposalID, err := CreateProposal(ctx, ProposalInput{
		Title:          "Invited Talk " + suffix,
		Description:    "Placeholder",
		Status:         "Invited",
		ScheduleForTag: tag,
		TalkType:       "Talk",
	})
	if err != nil {
		t.Fatalf("CreateProposal: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM proposals WHERE id::text = $1`, proposalID)
	})

	scID, err := UpsertSpeakerConf(ctx, SpeakerConfInput{
		SpeakerID:  speakerID,
		ConfTag:    tag,
		ProposalID: proposalID,
	})
	if err != nil {
		t.Fatalf("UpsertSpeakerConf with nil availability: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM speaker_confs WHERE id::text = $1`, scID)
	})

	var availability []string
	err = ctx.DB.QueryRow(context.Background(), `
		SELECT availability
		FROM speaker_confs
		WHERE id::text = $1 AND EXISTS (
			SELECT 1
			FROM conferences
			WHERE id::text = $2
		)
	`, scID, confID).Scan(&availability)
	if err != nil {
		t.Fatalf("select speaker_conf availability: %v", err)
	}
	if len(availability) != 0 {
		t.Fatalf("availability = %v, want empty array", availability)
	}
}

func TestDatabaseSmokeDirectSpeakerInvitationDeduplicates(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, tag := insertSmokeConference(t, ctx)
	suffix := databaseSmokeSuffix()
	speakerID, err := CreateSpeaker(ctx, SpeakerInput{
		Name: "Direct Invite " + suffix, Email: "direct-invite-" + suffix + "@example.test",
	})
	if err != nil {
		t.Fatalf("CreateSpeaker: %v", err)
	}
	t.Cleanup(func() { _, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = $1::uuid`, speakerID) })

	first, created, err := GetOrCreateDirectSpeakerInvitation(ctx, speakerID, tag, "TBD (Direct Invite)", "talk")
	if err != nil || !created || first == nil {
		t.Fatalf("first direct invitation: proposal=%+v created=%t err=%v", first, created, err)
	}
	second, created, err := GetOrCreateDirectSpeakerInvitation(ctx, speakerID, tag, "TBD (Direct Invite)", "workshop")
	if err != nil || created || second == nil || second.ID != first.ID {
		t.Fatalf("duplicate direct invitation: first=%+v second=%+v created=%t err=%v", first, second, created, err)
	}
	pending, err := GetPendingDirectSpeakerInvitation(ctx, speakerID, confID)
	if err != nil || pending == nil || pending.ID != first.ID {
		t.Fatalf("pending direct invitation: proposal=%+v err=%v", pending, err)
	}
	if err := UpdateProposalStatus(ctx, first.ID, "Accepted"); err != nil {
		t.Fatalf("accept first direct invitation: %v", err)
	}
	third, created, err := GetOrCreateDirectSpeakerInvitation(ctx, speakerID, tag, "TBD (Second Talk)", "talk")
	if err != nil || !created || third == nil || third.ID == first.ID {
		t.Fatalf("new invitation after acceptance: proposal=%+v created=%t err=%v", third, created, err)
	}
}

func TestDatabaseSmokeConferenceVolunteerSelfSchedule(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, tag := insertSmokeConference(t, ctx)
	if err := UpdateConferenceVolunteerSelfSchedule(ctx, confID, true); err != nil {
		t.Fatalf("enable volunteer self-scheduling: %v", err)
	}
	conf, err := GetConfByTag(ctx, tag)
	if err != nil || conf == nil {
		t.Fatalf("reload conference: conf=%+v err=%v", conf, err)
	}
	if !conf.VolunteerSelfSchedule {
		t.Fatal("VolunteerSelfSchedule = false, want true")
	}
}

func TestDatabaseSmokeVolunteerShiftAssignmentRespectsCapacity(t *testing.T) {
	ctx := databaseSmokeContext(t)
	confID, _ := insertSmokeConference(t, ctx)
	suffix := databaseSmokeSuffix()

	personIDs := make([]string, 0, 2)
	volunteerIDs := make([]string, 0, 2)
	for index := 1; index <= 2; index++ {
		personID, err := CreateSpeaker(ctx, SpeakerInput{
			Name:  fmt.Sprintf("Capacity Volunteer %d %s", index, suffix),
			Email: fmt.Sprintf("capacity-volunteer-%d-%s@example.test", index, suffix),
		})
		if err != nil {
			t.Fatalf("create capacity volunteer %d: %v", index, err)
		}
		personIDs = append(personIDs, personID)
		var volunteerID string
		if err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
			INSERT INTO volunteers (person_id, status)
			VALUES ($1::uuid, 'PendingShifts')
			RETURNING id::text
		`, personID).Scan(&volunteerID); err != nil {
			t.Fatalf("insert capacity volunteer %d: %v", index, err)
		}
		volunteerIDs = append(volunteerIDs, volunteerID)
		if _, err := ctx.DB.Exec(ctx.DatabaseContext(), `
			INSERT INTO volunteers_conferences (volunteer_id, conference_id, kind)
			VALUES ($1::uuid, $2::uuid, 'schedule_for')
		`, volunteerID, confID); err != nil {
			t.Fatalf("link capacity volunteer %d: %v", index, err)
		}
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM people WHERE id = ANY($1::uuid[])`, personIDs)
	})

	var shiftID string
	if err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
		INSERT INTO work_shifts (conference_id, name, max_vols, shift_start, shift_end)
		VALUES ($1::uuid, 'Capacity Test', 1, now() + interval '1 day', now() + interval '2 days')
		RETURNING id::text
	`, confID).Scan(&shiftID); err != nil {
		t.Fatalf("insert capacity shift: %v", err)
	}
	if err := AssignVolunteerToShift(ctx, volunteerIDs[0], shiftID); err != nil {
		t.Fatalf("assign first volunteer: %v", err)
	}
	if err := AssignVolunteerToShift(ctx, volunteerIDs[1], shiftID); !errors.Is(err, ErrWorkShiftFull) {
		t.Fatalf("assign second volunteer = %v, want ErrWorkShiftFull", err)
	}
}

func TestDatabaseSmokeWorkShiftScheduleUsesConferenceTimezone(t *testing.T) {
	ctx := databaseSmokeContext(t)
	tag := "smoke-shift-nairobi-" + databaseSmokeSuffix()

	var confID string
	err := ctx.DB.QueryRow(context.Background(), `
		INSERT INTO conferences (
			tag, active, description, date_desc, start_date, end_date, timezone, location, venue
		)
		VALUES (
			$1, true, 'Nairobi Shift Smoke Test Conf', 'July 1-2, 2026',
			'2026-07-01 00:00:00+03', '2026-07-02 23:59:00+03',
			'Africa/Nairobi', 'Nairobi', 'Smoke Venue'
		)
		RETURNING id::text
	`, tag).Scan(&confID)
	if err != nil {
		t.Fatalf("insert nairobi conference: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM conferences WHERE id::text = $1 OR tag = $2`, confID, tag)
	})

	var shiftID string
	err = ctx.DB.QueryRow(context.Background(), `
		INSERT INTO work_shifts (conference_id, name, max_vols, shift_start, shift_end, priority)
		VALUES ($1::uuid, 'Registration Desk', 2, '2026-07-01 10:00:00+03', '2026-07-01 11:30:00+03', 1)
		RETURNING id::text
	`, confID).Scan(&shiftID)
	if err != nil {
		t.Fatalf("insert nairobi work shift: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ctx.DB.Exec(context.Background(), `DELETE FROM work_shifts WHERE id::text = $1`, shiftID)
	})

	shifts, err := ListWorkShifts(ctx)
	if err != nil {
		t.Fatalf("ListWorkShifts: %v", err)
	}
	var got *types.WorkShift
	for _, shift := range shifts {
		if shift.Ref == shiftID {
			got = shift
			break
		}
	}
	if got == nil {
		t.Fatalf("shift %s not returned", shiftID)
	}
	if got.ShiftTime == nil || got.ShiftTime.End == nil {
		t.Fatalf("shift time missing: %+v", got)
	}
	if loc := got.ShiftTime.Start.Location().String(); loc != "Africa/Nairobi" {
		t.Fatalf("start location = %q, want Africa/Nairobi", loc)
	}
	if got.ShiftTime.Start.Hour() != 10 || got.ShiftTime.Start.Minute() != 0 {
		t.Fatalf("start time = %s, want 10:00 Africa/Nairobi", got.ShiftTime.Start)
	}
	if loc := got.ShiftTime.End.Location().String(); loc != "Africa/Nairobi" {
		t.Fatalf("end location = %q, want Africa/Nairobi", loc)
	}
	if got.ShiftTime.End.Hour() != 11 || got.ShiftTime.End.Minute() != 30 {
		t.Fatalf("end time = %s, want 11:30 Africa/Nairobi", *got.ShiftTime.End)
	}
	if desc := got.TimeDesc(); desc != "10:00am - 11:30am" {
		t.Fatalf("TimeDesc = %q, want local Nairobi time", desc)
	}
}

func databaseSmokeContext(t *testing.T) *config.AppContext {
	t.Helper()
	if os.Getenv("BTCPP_POSTGRES_SMOKE") != "1" {
		t.Skip("set BTCPP_POSTGRES_SMOKE=1 to run local database smoke tests")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is required for local database smoke tests")
	}

	pool, err := pgxpool.New(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	var schemaReady bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('public.conferences') IS NOT NULL`).Scan(&schemaReady); err != nil {
		t.Fatalf("check schema: %v", err)
	}
	if !schemaReady {
		t.Fatalf("postgres schema is not migrated; run btcpp_pg_migrate first")
	}

	return &config.AppContext{
		Env:   &types.EnvConfig{},
		DB:    pool,
		Err:   log.New(io.Discard, "", 0),
		Infos: log.New(io.Discard, "", 0),
	}
}

func insertSmokeConference(t *testing.T, app *config.AppContext) (string, string) {
	t.Helper()
	tag := "smoke-" + databaseSmokeSuffix()
	var id string
	err := app.DB.QueryRow(context.Background(), `
		INSERT INTO conferences (
			tag, active, description, date_desc, start_date, end_date, timezone, location, venue
		)
		VALUES (
			$1, true, 'Smoke Test Conf', 'July 1-2, 2026',
			'2026-07-01 09:00:00+00', '2026-07-02 17:00:00+00',
			'UTC', 'Smoke City', 'Smoke Venue'
		)
		RETURNING id::text
	`, tag).Scan(&id)
	if err != nil {
		t.Fatalf("insert conference: %v", err)
	}
	t.Cleanup(func() {
		_, _ = app.DB.Exec(context.Background(), `DELETE FROM conferences WHERE id::text = $1 OR tag = $2`, id, tag)
	})
	return id, tag
}

func databaseSmokeSuffix() string {
	return strings.ToLower(strings.ReplaceAll(time.Now().UTC().Format("20060102T150405.000000000"), ".", ""))
}
