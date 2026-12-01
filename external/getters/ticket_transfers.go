package getters

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"net/mail"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"github.com/google/uuid"
)

type TicketTransfer struct {
	ID, RecipientEmail, EventName, TicketRef string
	ExpiresAt                                time.Time
	SeasonTicket                             bool
}

func CreateTicketTransfer(app *config.AppContext, person, ref, credit, email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	address, e := mail.ParseAddress(email)
	if e != nil || address.Address != email || len(email) > 254 || (ref == "") == (credit == "") {
		return "", fmt.Errorf("enter the recipient's email address")
	}
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	var regID string
	if ref != "" {
		if e = tx.QueryRow(ctx, `SELECT id::text FROM registrations WHERE ref_id=$1 AND person_id=$2`, ref, person).Scan(&regID); e != nil {
			return "", ErrSeasonPass
		}
	}
	if e = lockTicketTransferSubject(ctx, tx, credit, regID); e != nil {
		return "", e
	}
	if ref != "" {
		e = tx.QueryRow(ctx, `SELECT r.id::text FROM registrations r JOIN conferences c ON c.id=r.conference_id WHERE r.ref_id=$1 AND r.person_id=$2 AND NOT r.revoked AND r.checked_in_at IS NULL AND (c.end_date IS NULL OR c.end_date>now()) FOR UPDATE OF r`, ref, person).Scan(&regID)
	} else {
		var id string
		e = tx.QueryRow(ctx, `SELECT c.id::text FROM season_ticket_credits c JOIN season_passes p ON p.id=c.pass_id WHERE c.id=$1 AND c.owner_id=$2 AND c.registration_id IS NULL AND `+validSeasonPassSQL+` AND now()<'2028-01-01T00:00:00Z'::timestamptz FOR UPDATE OF c`, credit, person).Scan(&id)
	}
	if e != nil {
		return "", fmt.Errorf("this ticket is not available to transfer")
	}
	var ownEmail bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM person_emails WHERE person_id=$1 AND email=$2 AND verified_at IS NOT NULL)`, person, email).Scan(&ownEmail); e != nil {
		return "", e
	}
	if ownEmail {
		return "", fmt.Errorf("choose another person's email")
	}
	var reg, cred any
	if regID != "" {
		reg = regID
	} else {
		cred = credit
	}
	if _, e = tx.Exec(ctx, `UPDATE ticket_transfers SET cancelled_at=now() WHERE (registration_id=$1 OR credit_id=$2) AND accepted_at IS NULL AND cancelled_at IS NULL`, reg, cred); e != nil {
		return "", e
	}
	tokenBytes := make([]byte, 32)
	if _, e = rand.Read(tokenBytes); e != nil {
		return "", e
	}
	token := hex.EncodeToString(tokenBytes)
	sum := sha256.Sum256([]byte(token))
	if _, e = tx.Exec(ctx, `INSERT INTO ticket_transfers(registration_id,credit_id,sender_id,recipient_email,token_hash,expires_at) VALUES($1,$2,$3,$4,$5,now()+interval '14 days')`, reg, cred, person, email, sum[:]); e != nil {
		return "", e
	}
	return token, tx.Commit(ctx)
}
func TransferForRecipient(app *config.AppContext, person, token string) (*TicketTransfer, error) {
	sum := sha256.Sum256([]byte(token))
	var t TicketTransfer
	e := app.DB.QueryRow(app.DatabaseContext(), `SELECT t.id::text,t.recipient_email::text,coalesce(c.description,'2027 season ticket'),coalesce(r.ref_id,''),t.credit_id IS NOT NULL,t.expires_at FROM ticket_transfers t LEFT JOIN registrations r ON r.id=t.registration_id LEFT JOIN conferences c ON c.id=r.conference_id WHERE t.token_hash=$1 AND t.accepted_at IS NULL AND t.cancelled_at IS NULL AND t.expires_at>now() AND EXISTS(SELECT 1 FROM person_emails e WHERE e.person_id=$2 AND e.email=t.recipient_email AND e.verified_at IS NOT NULL)`, sum[:], person).Scan(&t.ID, &t.RecipientEmail, &t.EventName, &t.TicketRef, &t.SeasonTicket, &t.ExpiresAt)
	return &t, e
}
func AcceptTicketTransfer(app *config.AppContext, person, token string) (string, error) {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	sum := sha256.Sum256([]byte(token))
	var id, reg, credit, sender, email string
	e = tx.QueryRow(ctx, `SELECT id::text,coalesce(registration_id::text,''),coalesce(credit_id::text,''),coalesce(sender_id::text,''),recipient_email::text FROM ticket_transfers WHERE token_hash=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now() AND EXISTS(SELECT 1 FROM person_emails e WHERE e.person_id=$2 AND e.email=recipient_email AND e.verified_at IS NOT NULL)`, sum[:], person).Scan(&id, &reg, &credit, &sender, &email)
	if e != nil {
		return "", ErrSeasonPass
	}
	if e = lockTicketTransferSubject(ctx, tx, credit, reg); e != nil {
		return "", e
	}
	// Recheck after waiting for another accept, cancel, or replacement transfer.
	var current string
	if e = tx.QueryRow(ctx, `SELECT id::text FROM ticket_transfers WHERE id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now() FOR UPDATE`, id).Scan(&current); e != nil {
		return "", ErrSeasonPass
	}
	ref := ""
	if credit != "" {
		result, e := tx.Exec(ctx, `UPDATE season_ticket_credits c SET owner_id=$2 FROM season_passes p WHERE c.id=$1 AND c.pass_id=p.id AND c.owner_id=$3 AND c.registration_id IS NULL AND `+validSeasonPassSQL+` AND now()<'2028-01-01T00:00:00Z'::timestamptz`, credit, person, sender)
		if e != nil {
			return "", e
		}
		if result.RowsAffected() != 1 {
			return "", ErrSeasonPass
		}
	} else {
		// Retain the original purchase evidence but invalidate its QR. The new
		// registration inherits only admission and proof requirements, not private
		// attendee preferences, booklet consent, or check-in state.
		var original string
		e = tx.QueryRow(ctx, `SELECT r.ref_id FROM registrations r JOIN conferences c ON c.id=r.conference_id WHERE r.id=$1 AND r.person_id=$2 AND NOT r.revoked AND r.checked_in_at IS NULL AND (c.end_date IS NULL OR c.end_date>now()) FOR UPDATE OF r`, reg, sender).Scan(&original)
		if e != nil {
			return "", ErrSeasonPass
		}
		if _, e = tx.Exec(ctx, `UPDATE registrations SET revoked=true WHERE id=$1`, reg); e != nil {
			return "", e
		}
		ref = "tr-" + uuid.NewString()
		var newID string
		e = tx.QueryRow(ctx, `INSERT INTO registrations(ref_id,checkout_id,conference_id,discount_id,type,email,person_id,item_bought,amount_paid,currency,platform,registered_at,locale,ticket_id,attendee_version,checkin_requirements,full_ticket_upgraded_at)
 SELECT $2,checkout_id,conference_id,discount_id,type,$3,$4,item_bought,amount_paid,currency,platform,registered_at,locale,ticket_id,1,checkin_requirements,full_ticket_upgraded_at FROM registrations WHERE id=$1 RETURNING id::text`, reg, ref, email, person).Scan(&newID)
		if e != nil {
			return "", e
		}
		if _, e = tx.Exec(ctx, `UPDATE season_ticket_credits SET registration_id=$2,owner_id=$3 WHERE registration_id=$1`, reg, newID, person); e != nil {
			return "", e
		}
		if _, e = tx.Exec(ctx, `UPDATE season_guest_tickets SET registration_id=$2 WHERE registration_id=$1`, reg, newID); e != nil {
			return "", e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE ticket_transfers SET accepted_at=now(),accepted_by=$2 WHERE id=$1`, id, person); e != nil {
		return "", e
	}
	return ref, tx.Commit(ctx)
}
func CancelTicketTransfer(app *config.AppContext, person, id string) error {
	_, e := app.DB.Exec(app.DatabaseContext(), `UPDATE ticket_transfers SET cancelled_at=now() WHERE id=$1 AND sender_id=$2 AND accepted_at IS NULL AND cancelled_at IS NULL`, id, person)
	return e
}
func PendingTicketTransfers(app *config.AppContext, person string) ([]TicketTransfer, error) {
	rows, e := app.DB.Query(app.DatabaseContext(), `SELECT t.id::text,t.recipient_email::text,coalesce(c.description,'2027 season ticket'),coalesce(r.ref_id,''),t.credit_id IS NOT NULL,t.expires_at FROM ticket_transfers t LEFT JOIN registrations r ON r.id=t.registration_id LEFT JOIN conferences c ON c.id=r.conference_id WHERE t.sender_id=$1 AND t.accepted_at IS NULL AND t.cancelled_at IS NULL AND t.expires_at>now() ORDER BY t.created_at`, person)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []TicketTransfer{}
	for rows.Next() {
		var t TicketTransfer
		if e = rows.Scan(&t.ID, &t.RecipientEmail, &t.EventName, &t.TicketRef, &t.SeasonTicket, &t.ExpiresAt); e != nil {
			return nil, e
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Lock pass, then transfer subject, then its rows. Redemption and guest issuance
// use the same pass-first order; replacing a link cannot deadlock its acceptance.
func lockTicketTransferSubject(ctx context.Context, tx pgx.Tx, credit, registration string) error {
	if e := lockSeasonTicketPass(ctx, tx, credit, registration); e != nil {
		return e
	}
	_, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "ticket-transfer:"+credit+":"+registration)
	return e
}
func lockSeasonTicketPass(ctx context.Context, tx pgx.Tx, credit, registration string) error {
	var id string
	e := tx.QueryRow(ctx, `SELECT p.id::text FROM season_passes p WHERE EXISTS(SELECT 1 FROM season_ticket_credits c WHERE c.pass_id=p.id AND (c.id::text=$1 OR c.registration_id::text=$2)) OR EXISTS(SELECT 1 FROM season_guest_tickets g WHERE g.pass_id=p.id AND g.registration_id::text=$2) FOR UPDATE OF p`, credit, registration).Scan(&id)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	return e
}
