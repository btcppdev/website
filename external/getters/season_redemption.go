package getters

import (
	"context"
	"fmt"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func SeasonEligibleEvents(app *config.AppContext) ([]*types.Conf, error) {
	confs, e := ListConfs(app)
	if e != nil {
		return nil, e
	}
	out := []*types.Conf{}
	for _, c := range confs {
		if seasonEligibleConf(c, time.Now()) {
			out = append(out, c)
		}
	}
	return out, nil
}
func seasonEligibleConf(c *types.Conf, now time.Time) bool {
	return c != nil && c.Active && c.IsPublished() && c.StartDate.In(c.Loc()).Year() == seasonpass.Year && c.EndDate.After(now) && !strings.Contains(strings.ToLower(c.Tag), "antarctica")
}

// Lock the same conference row as paid ticket reservations, then include both
// settled registrations and unexpired/provider-pending reservations in capacity.
func lockSeasonEvent(ctx context.Context, tx pgx.Tx, confID string, qty uint) (string, error) {
	var desc, tag, zone, status string
	var start, end time.Time
	var active bool
	e := tx.QueryRow(ctx, `SELECT description,tag,timezone,publication_status,start_date,end_date,active FROM conferences WHERE id=$1 FOR UPDATE`, confID).Scan(&desc, &tag, &zone, &status, &start, &end, &active)
	if e != nil {
		return "", e
	}
	loc, e := time.LoadLocation(zone)
	if e != nil {
		loc = time.UTC
	}
	if !active || status != "published" || start.In(loc).Year() != seasonpass.Year || !end.After(time.Now()) || strings.Contains(strings.ToLower(tag), "antarctica") {
		return "", fmt.Errorf("choose an eligible 2027 event")
	}
	var cap uint
	if e = tx.QueryRow(ctx, `SELECT coalesce(max(max_count),0) FROM conference_tickets WHERE conference_id=$1 AND NOT disabled AND NOT evergreen`, confID).Scan(&cap); e != nil {
		return "", e
	}
	inventory, e := ticketInventory(ctx, tx, confID)
	if e != nil {
		return "", e
	}
	if inventory.Sold+inventory.Held+qty > cap {
		return "", fmt.Errorf("this event does not have enough tickets available")
	}
	return desc, nil
}
func issueSeasonTicket(ctx context.Context, tx pgx.Tx, person, conf, checkout, desc, kind string) (string, string, error) {
	var email, name string
	e := tx.QueryRow(ctx, `SELECT e.email::text,p.name FROM person_emails e JOIN people p ON p.id=e.person_id WHERE e.person_id=$1 AND e.verified_at IS NOT NULL AND NOT p.is_deleted_account ORDER BY e.is_primary DESC,e.email LIMIT 1`, person).Scan(&email, &name)
	if e != nil {
		return "", "", ErrServiceBuyer
	}
	ref := "sp-" + uuid.NewString()
	var id string
	e = tx.QueryRow(ctx, `INSERT INTO registrations(ref_id,checkout_id,conference_id,type,email,person_id,item_bought,amount_paid,currency,platform,registered_at,attendee_name,attendee_is_buyer)
 VALUES($1,$2,$3,$4,$5,$6,$7,0,'USD','season-pass',now(),$8,true) RETURNING id::text`, ref, checkout, conf, kind, email, person, desc, name).Scan(&id)
	return id, ref, e
}

// An already redeemed credit returns the original ticket only for an exact
// retry; it can never be converted back into a ticket for a different event.
func RedeemSeasonTicket(app *config.AppContext, person, credit, conf string) (string, error) {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	if e = lockSeasonTicketPass(ctx, tx, credit, ""); e != nil {
		return "", e
	}
	var pass, reg string
	e = tx.QueryRow(ctx, `SELECT c.pass_id::text,coalesce(c.registration_id::text,'') FROM season_ticket_credits c JOIN season_passes p ON p.id=c.pass_id WHERE c.id=$1 AND c.owner_id=$2 AND `+validSeasonPassSQL+` FOR UPDATE OF c,p`, credit, person).Scan(&pass, &reg)
	if e != nil {
		return "", ErrSeasonPass
	}
	if reg != "" {
		var ref string
		e = tx.QueryRow(ctx, `SELECT ref_id FROM registrations WHERE id=$1 AND conference_id=$2 AND person_id=$3 AND NOT revoked`, reg, conf, person).Scan(&ref)
		if e != nil {
			return "", ErrSeasonPass
		}
		return ref, tx.Commit(ctx)
	}
	var transfer bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ticket_transfers WHERE credit_id=$1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at>now())`, credit).Scan(&transfer); e != nil {
		return "", e
	}
	if transfer {
		return "", fmt.Errorf("cancel the pending transfer before booking this ticket")
	}
	desc, e := lockSeasonEvent(ctx, tx, conf, 1)
	if e != nil {
		return "", e
	}
	reg, ref, e := issueSeasonTicket(ctx, tx, person, conf, "season-credit:"+credit, desc, "season-pass")
	if e != nil {
		return "", e
	}
	if _, e = tx.Exec(ctx, `UPDATE season_ticket_credits SET registration_id=$2,redeemed_at=now() WHERE id=$1`, credit, reg); e != nil {
		return "", e
	}
	return ref, tx.Commit(ctx)
}

func RedeemSeasonGuest(app *config.AppContext, person, conf string) (string, error) {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	var pass, tier string
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT p.id::text,p.tier,p.plan_snapshot FROM season_passes p WHERE p.person_id=$1 AND p.season=$2 AND `+validSeasonPassSQL+` FOR UPDATE OF p`, person, seasonpass.Year).Scan(&pass, &tier, &raw)
	if e != nil {
		return "", ErrSeasonPass
	}
	plan, e := purchasedSeasonPlan(raw, tier)
	if e != nil || plan.GuestTickets == 0 {
		return "", ErrSeasonPass
	}
	var ref, owner string
	e = tx.QueryRow(ctx, `SELECT r.ref_id,coalesce(r.person_id::text,'') FROM season_guest_tickets g JOIN registrations r ON r.id=g.registration_id WHERE g.pass_id=$1 AND g.conference_id=$2`, pass, conf).Scan(&ref, &owner)
	if e == nil {
		if owner != person {
			return "", fmt.Errorf("your +1 ticket for this event has already been transferred")
		}
		return ref, tx.Commit(ctx)
	}
	if e != pgx.ErrNoRows {
		return "", e
	}
	var paired string
	e = tx.QueryRow(ctx, `SELECT r.id::text FROM season_ticket_credits c JOIN registrations r ON r.id=c.registration_id WHERE c.pass_id=$1 AND r.person_id=$2 AND r.conference_id=$3 AND NOT r.revoked ORDER BY c.ordinal LIMIT 1 FOR UPDATE OF r`, pass, person, conf).Scan(&paired)
	if e != nil {
		return "", fmt.Errorf("book your own season ticket for this event first")
	}
	var n int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM season_guest_tickets WHERE pass_id=$1`, pass).Scan(&n); e != nil {
		return "", e
	}
	if n >= plan.GuestTickets {
		return "", ErrSeasonPass
	}
	desc, e := lockSeasonEvent(ctx, tx, conf, 1)
	if e != nil {
		return "", e
	}
	reg, ref, e := issueSeasonTicket(ctx, tx, person, conf, "season-guest:"+pass+":"+conf, desc, "season-guest")
	if e != nil {
		return "", e
	}
	// A guest is not the purchaser; leave their name and preferences to be filled in.
	if _, e = tx.Exec(ctx, `UPDATE registrations SET attendee_name='',attendee_is_buyer=false,attendee_version=1 WHERE id=$1`, reg); e != nil {
		return "", e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO season_guest_tickets(pass_id,conference_id,paired_registration_id,registration_id) VALUES($1,$2,$3,$4)`, pass, conf, paired, reg); e != nil {
		return "", e
	}
	return ref, tx.Commit(ctx)
}
