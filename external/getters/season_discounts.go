package getters

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"btcpp-web/internal/types"
	"encoding/json"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

type SeasonFriendCode struct {
	Code string
	Used bool
}

func SeasonFriendCodes(app *config.AppContext, person string) ([]SeasonFriendCode, error) {
	rows, e := app.DB.Query(app.DatabaseContext(), `SELECT d.code_name::text,d.uses_count>0 OR EXISTS(SELECT 1 FROM season_discount_reservations h JOIN ticket_reservations r ON r.id=h.reservation_id WHERE h.discount_id=d.id AND r.status='fulfilled') FROM season_friend_codes f JOIN discounts d ON d.id=f.discount_id JOIN season_passes p ON p.id=f.pass_id WHERE p.person_id=$1 AND `+validSeasonPassSQL+` ORDER BY f.slot`, person)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SeasonFriendCode{}
	for rows.Next() {
		var c SeasonFriendCode
		if e = rows.Scan(&c.Code, &c.Used); e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func CreateSeasonFriendCode(app *config.AppContext, person string) (string, error) {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	var id, tier string
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT p.id::text,p.tier,p.plan_snapshot FROM season_passes p WHERE p.person_id=$1 AND `+validSeasonPassSQL+` FOR UPDATE OF p`, person).Scan(&id, &tier, &raw)
	if e != nil {
		return "", ErrSeasonPass
	}
	plan, e := purchasedSeasonPlan(raw, tier)
	if e != nil {
		return "", e
	}
	_, end := seasonpass.Period()
	if time.Now().After(end) {
		return "", ErrSeasonPass
	}
	var n int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM season_friend_codes WHERE pass_id=$1`, id).Scan(&n); e != nil {
		return "", e
	}
	if n >= plan.FriendTickets {
		return "", fmt.Errorf("all of your +1 discount codes have been issued")
	}
	code := "PLUS1-" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
	var discount string
	e = tx.QueryRow(ctx, `INSERT INTO discounts(code_name,discount_expr,disc_type,amount,max_uses,valid_until) VALUES($1,'%20','%',20,1,$2) RETURNING id::text`, code, end).Scan(&discount)
	if e != nil {
		return "", e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO season_friend_codes(pass_id,slot,discount_id) VALUES($1,$2,$3)`, id, n+1, discount); e != nil {
		return "", e
	}
	return code, tx.Commit(ctx)
}
func validateSeasonDiscount(app *config.AppContext, discount, conf string, count uint) error {
	var exists, eligible bool
	e := app.DB.QueryRow(app.DatabaseContext(), `SELECT EXISTS(SELECT 1 FROM season_friend_codes WHERE discount_id=$1),EXISTS(SELECT 1 FROM season_friend_codes f JOIN season_passes p ON p.id=f.pass_id JOIN conferences c ON c.id::text=$2 WHERE f.discount_id=$1 AND `+validSeasonPassSQL+` AND extract(year FROM c.start_date AT TIME ZONE coalesce(nullif(c.timezone,''),'UTC'))=2027 AND c.tag NOT ILIKE '%antarctica%' AND c.active AND c.publication_status='published')`, discount, conf).Scan(&exists, &eligible)
	if e != nil {
		return e
	}
	if exists && (!eligible || count > 1) {
		return fmt.Errorf("this +1 code applies to one eligible 2027 event ticket")
	}
	return nil
}

// Hold a +1 code before contacting a payment provider. Holds survive ambiguous
// provider responses, and are released only with the ticket reservation.
func ReserveSeasonDiscounts(app *config.AppContext, reservation, discount string, count uint) error {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var raw []byte
	var conf string
	if e = tx.QueryRow(ctx, `SELECT conference_id::text,ticket_lines FROM ticket_reservations WHERE id=$1 AND status='pending' FOR UPDATE`, reservation).Scan(&conf, &raw); e != nil {
		return e
	}
	refs, e := seasonDiscountQuantities(raw, discount, count)
	if e != nil {
		return e
	}
	for ref, n := range refs {
		var id string
		e = tx.QueryRow(ctx, `SELECT d.id::text FROM discounts d JOIN season_friend_codes f ON f.discount_id=d.id JOIN season_passes p ON p.id=f.pass_id JOIN conferences c ON c.id=$2 WHERE d.id=$1 AND d.uses_count=0 AND (d.valid_until IS NULL OR d.valid_until>now()) AND c.active AND c.publication_status='published' AND c.tag NOT ILIKE '%antarctica%' AND extract(year FROM c.start_date AT TIME ZONE coalesce(nullif(c.timezone,''),'UTC'))=2027 AND `+validSeasonPassSQL+` FOR UPDATE OF d`, ref, conf).Scan(&id)
		if e == pgx.ErrNoRows {
			var isSeason bool
			if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM season_friend_codes WHERE discount_id=$1)`, ref).Scan(&isSeason); e != nil {
				return e
			}
			if isSeason {
				return fmt.Errorf("this +1 code has already been used")
			}
			continue
		}
		if e != nil {
			return e
		}
		if n != 1 {
			return fmt.Errorf("a +1 code applies to one ticket; adjust the ticket quantities")
		}
		var old, status string
		e = tx.QueryRow(ctx, `SELECT r.id::text,r.status FROM season_discount_reservations h JOIN ticket_reservations r ON r.id=h.reservation_id WHERE h.discount_id=$1`, ref).Scan(&old, &status)
		if e != nil && e != pgx.ErrNoRows {
			return e
		}
		if old != "" && old != reservation && status != "released" {
			return fmt.Errorf("this +1 code is already reserved in another checkout")
		}
		if _, e = tx.Exec(ctx, `INSERT INTO season_discount_reservations(discount_id,reservation_id) VALUES($1,$2) ON CONFLICT(discount_id) DO UPDATE SET reservation_id=EXCLUDED.reservation_id`, ref, reservation); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}

func seasonDiscountQuantities(raw []byte, discount string, count uint) (map[string]uint, error) {
	refs := map[string]uint{}
	var lines []types.TicketCartLine
	if e := json.Unmarshal(raw, &lines); e != nil {
		return nil, e
	}
	if len(lines) > 0 {
		for _, l := range lines {
			if l.DiscountRef != "" {
				refs[l.DiscountRef] += l.Quantity
			}
		}
	} else if discount != "" {
		refs[discount] = count
	}
	return refs, nil
}
