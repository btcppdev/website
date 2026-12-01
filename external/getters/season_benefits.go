package getters

import (
	"context"
	"fmt"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"github.com/jackc/pgx/v5"
)

func HasSeasonBenefit(app *config.AppContext, person, benefit string, at time.Time) (bool, error) {
	if person == "" {
		return false, nil
	}
	_, end := seasonpass.Period()
	// Purchases may precede 2027; event benefits and pass pricing are available
	// immediately. Subscription windows are enforced in their own access projections.
	if benefit != "antarctica" && !at.Before(end) {
		return false, nil
	}
	p, e := PersonSeasonPass(app, person)
	if e != nil || p == nil {
		return false, e
	}
	return p.Plan.Benefit(benefit), nil
}

// The order creator rechecks the personal discount under a pass lock. Codes and
// a pass discount are mutually exclusive; shipping and taxes are never reduced.
func reserveSeasonMerchDiscount(ctx context.Context, tx pgx.Tx, person string, items []ShopOrderItemInput, expected uint) error {
	var id string
	e := tx.QueryRow(ctx, `SELECT p.id::text FROM season_passes p WHERE p.person_id=$1 AND `+validSeasonPassSQL+` AND (p.plan_snapshot->>'MerchDiscount')::boolean AND now()<'2028-01-01T00:00:00Z'::timestamptz FOR SHARE OF p`, person).Scan(&id)
	if e != nil {
		return fmt.Errorf("your season-pass discount is unavailable; review your cart")
	}
	var amount uint
	for _, i := range items {
		discount := i.UnitPriceCents * 10 / 100 * i.Quantity
		if i.ProductID == "" || i.DiscountAmountCents != discount || i.LineTotalCents != i.UnitPriceCents*i.Quantity-discount {
			return fmt.Errorf("season-pass discount changed; review your cart")
		}
		amount += discount
	}
	if amount == 0 || amount != expected {
		return fmt.Errorf("season-pass discount does not match the order")
	}
	return nil
}

type SeasonPickup struct {
	PassID, PersonID, Name, Email, Tier, EventID string
	Canvas, Merch, VIP, Challenge                bool
	RecognitionName                              string
	RecognitionPublic                            bool
	Plan                                         seasonpass.Plan
}

func SeasonPassEventRoster(app *config.AppContext, eventID string) ([]SeasonPickup, error) {
	rows, e := app.DB.Query(app.DatabaseContext(), `SELECT p.id::text,p.person_id::text,people.name,coalesce((SELECT email::text FROM person_emails e WHERE e.person_id=p.person_id AND e.is_primary LIMIT 1),''),p.tier,$1::uuid::text,
 EXISTS(SELECT 1 FROM season_benefit_pickups b WHERE b.pass_id=p.id AND b.event_id=$1 AND b.benefit='canvas'),
 EXISTS(SELECT 1 FROM season_benefit_pickups b WHERE b.pass_id=p.id AND b.benefit='merch'),
 EXISTS(SELECT 1 FROM season_benefit_pickups b WHERE b.pass_id=p.id AND b.event_id=$1 AND b.benefit='vip-dinner'),
 EXISTS(SELECT 1 FROM season_benefit_pickups b WHERE b.pass_id=p.id AND b.benefit='hackathon-challenge'),p.recognition_name,p.recognition_public,p.plan_snapshot
 FROM season_passes p JOIN people ON people.id=p.person_id WHERE `+validSeasonPassSQL+` AND EXISTS(SELECT 1 FROM registrations r WHERE r.person_id=p.person_id AND r.conference_id=$1 AND NOT r.revoked) ORDER BY people.name,p.id`, eventID)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SeasonPickup{}
	for rows.Next() {
		var p SeasonPickup
		var raw []byte
		if e = rows.Scan(&p.PassID, &p.PersonID, &p.Name, &p.Email, &p.Tier, &p.EventID, &p.Canvas, &p.Merch, &p.VIP, &p.Challenge, &p.RecognitionName, &p.RecognitionPublic, &raw); e != nil {
			return nil, e
		}
		p.Plan, e = purchasedSeasonPlan(raw, p.Tier)
		if e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func RecordSeasonPickup(app *config.AppContext, actor, pass, event, benefit string) error {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var tier string
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT p.tier,p.plan_snapshot FROM season_passes p JOIN conferences c ON c.id=$2 WHERE p.id=$1 AND `+validSeasonPassSQL+` AND extract(year FROM c.start_date AT TIME ZONE coalesce(nullif(c.timezone,''),'UTC'))=2027 AND ($3<>'hackathon-challenge' OR c.show_hackathon) AND EXISTS(SELECT 1 FROM registrations r WHERE r.person_id=p.person_id AND r.conference_id=c.id AND NOT r.revoked) FOR UPDATE OF p`, pass, event, benefit).Scan(&tier, &raw)
	if e != nil {
		return ErrSeasonPass
	}
	plan, e := purchasedSeasonPlan(raw, tier)
	if e != nil || !plan.Benefit(benefit) {
		return ErrSeasonPass
	}
	_, e = tx.Exec(ctx, `INSERT INTO season_benefit_pickups(pass_id,benefit,event_id,recorded_by) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, pass, benefit, event, actor)
	if e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func SeasonPatronDiscountTx(ctx context.Context, tx pgx.Tx, person string) (bool, error) {
	var ok bool
	e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM season_passes p WHERE p.person_id::text=$1 AND (p.plan_snapshot->>'Antarctica')::boolean AND `+validSeasonPassSQL+`)`, person).Scan(&ok)
	return ok, e
}

type SeasonRecognition struct{ Name, Tier string }

func PublicSeasonRecognitions(app *config.AppContext) ([]SeasonRecognition, error) {
	rows, e := app.DB.Query(app.DatabaseContext(), `SELECT p.recognition_name,p.tier FROM season_passes p WHERE `+validSeasonPassSQL+` AND p.recognition_public AND btrim(p.recognition_name)<>'' AND (p.plan_snapshot->>'Recognition')::boolean ORDER BY CASE p.tier WHEN 'patron' THEN 0 ELSE 1 END,p.created_at`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SeasonRecognition{}
	for rows.Next() {
		var r SeasonRecognition
		if e = rows.Scan(&r.Name, &r.Tier); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
