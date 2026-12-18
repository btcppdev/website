package getters

import (
	"errors"
	"time"

	"btcpp-web/internal/config"
	"github.com/jackc/pgx/v5"
)

type OAuthDeviceRequest struct {
	DeviceHash []byte
	ClientID   string
	Name       string
	Scopes     []string
}

// Recheck client eligibility in SQL in case an administrator changed it
// between authenticating the request and inserting the grant.
func CreateOAuthDeviceGrant(ctx *config.AppContext, clientID string, scopes []string, deviceHash, userHash []byte, lifetime time.Duration, interval int) (bool, error) {
	tag, err := ctx.DB.Exec(ctx.DatabaseContext(), `
        INSERT INTO oauth_device_grants(device_hash,user_hash,client_id,scopes,expires_at,next_poll_at,poll_seconds)
        SELECT $1,$2,id,$4::text[],now()+$5::interval,now()+make_interval(secs => $6::int),$6
        FROM oauth_clients WHERE id=$3::uuid AND revoked_at IS NULL AND device_authorization_enabled
        AND $4::text[] <@ allowed_scopes`, deviceHash, userHash, clientID, scopes, durationInterval(lifetime), interval)
	return tag.RowsAffected() == 1, err
}

func LookupOAuthDeviceGrant(ctx *config.AppContext, userHash []byte) (*OAuthDeviceRequest, error) {
	var grant OAuthDeviceRequest
	err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
        SELECT g.device_hash,g.client_id::text,c.name,g.scopes
        FROM oauth_device_grants g JOIN oauth_clients c ON c.id=g.client_id
        WHERE g.user_hash=$1 AND g.status='pending' AND g.expires_at>now()
        AND c.device_authorization_enabled AND c.revoked_at IS NULL AND g.scopes <@ c.allowed_scopes`,
		userHash).Scan(&grant.DeviceHash, &grant.ClientID, &grant.Name, &grant.Scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &grant, nil
}

// As for browser grants, lock client, consent, then grant. A losing decision
// rolls back its consent change, even when two accounts race to approve.
func DecideOAuthDeviceGrant(ctx *config.AppContext, grant *OAuthDeviceRequest, person string, approve bool) (bool, error) {
	db := ctx.DatabaseContext()
	tx, err := ctx.DB.Begin(db)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(db)
	var active bool
	err = tx.QueryRow(db, `SELECT device_authorization_enabled AND revoked_at IS NULL AND $2::text[] <@ allowed_scopes
        FROM oauth_clients WHERE id=$1::uuid FOR SHARE`, grant.ClientID, grant.Scopes).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || !active {
		return false, err
	}
	status := "denied"
	if approve {
		if err := grantOAuthConsent(ctx, tx, person, grant.ClientID, grant.Scopes); err != nil {
			return false, err
		}
		status = "approved"
	} else {
		person = ""
	}
	tag, err := tx.Exec(db, `UPDATE oauth_device_grants SET status=$1,person_id=nullif($2,'')::uuid
        WHERE device_hash=$3 AND client_id=$4::uuid AND scopes=$5 AND status='pending'
        AND expires_at>clock_timestamp()`, status, person, grant.DeviceHash, grant.ClientID, grant.Scopes)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	return true, tx.Commit(db)
}

// PollOAuthDeviceGrant returns an OAuth error code for protocol outcomes.
// Only a successful, single-use exchange commits token issuance.
func PollOAuthDeviceGrant(ctx *config.AppContext, clientID string, hash []byte, issue OAuthTokenIssue) (*OAuthTokenGrant, string, error) {
	db := ctx.DatabaseContext()
	tx, err := ctx.DB.Begin(db)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(db)
	var allowed []string
	err = tx.QueryRow(db, `SELECT allowed_scopes FROM oauth_clients
        WHERE id=$1::uuid AND device_authorization_enabled AND revoked_at IS NULL FOR SHARE`, clientID).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "unauthorized_client", nil
	}
	if err != nil {
		return nil, "", err
	}

	var consent string
	err = tx.QueryRow(db, `SELECT c.person_id::text FROM oauth_consents c
        JOIN oauth_device_grants g ON c.person_id=g.person_id AND c.client_id=g.client_id
        WHERE g.device_hash=$1 AND g.client_id=$2::uuid AND c.revoked_at IS NULL AND g.scopes <@ c.scopes
        FOR SHARE OF c`, hash, clientID).Scan(&consent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", err
	}

	var state, person string
	var scopes []string
	var expired, early bool
	err = tx.QueryRow(db, `SELECT status,coalesce(person_id::text,''),scopes,
        expires_at<=clock_timestamp(),next_poll_at>clock_timestamp()
        FROM oauth_device_grants WHERE device_hash=$1 AND client_id=$2::uuid AND scopes <@ $3::text[]
        FOR UPDATE`, hash, clientID, allowed).Scan(&state, &person, &scopes, &expired, &early)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "invalid_grant", nil
	}
	if err != nil {
		return nil, "", err
	}
	if expired {
		return nil, "expired_token", nil
	}
	if state == "denied" {
		return nil, "access_denied", nil
	}
	// An approval may commit between the consent lookup and the grant lock.
	// Wait for the next poll so we never issue without an active consent lock.
	if early || state == "pending" || consent == "" || person != consent {
		result, extra := "authorization_pending", 0
		if early {
			result, extra = "slow_down", 5
		}
		_, err = tx.Exec(db, `UPDATE oauth_device_grants SET poll_seconds=poll_seconds+$2::int,
            next_poll_at=clock_timestamp()+make_interval(secs => poll_seconds+$2::int) WHERE device_hash=$1`, hash, extra)
		if err != nil {
			return nil, "", err
		}
		return nil, result, tx.Commit(db)
	}
	tag, err := tx.Exec(db, `DELETE FROM oauth_device_grants WHERE device_hash=$1 AND status='approved' AND expires_at>clock_timestamp()`, hash)
	if err != nil {
		return nil, "", err
	}
	if tag.RowsAffected() != 1 {
		return nil, "expired_token", nil
	}
	grant, err := issueOAuthTokens(ctx, tx, clientID, person, scopes, issue)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Commit(db); err != nil {
		return nil, "", err
	}
	return grant, "", nil
}
