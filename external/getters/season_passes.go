package getters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"github.com/jackc/pgx/v5"
)

var ErrSeasonPass = errors.New("this season-pass action is not available")

type SeasonPass struct {
	ID, PersonID, Tier, RecognitionName      string
	Season                                   int
	RecognitionPublic                        bool
	Plan                                     seasonpass.Plan
	Remaining, FriendCodesIssued, GuestsUsed int
}
type SeasonTicketCredit struct {
	ID, PassID, OwnerID, RegistrationID, EventTag, EventName, TicketRef string
	Ordinal                                                             int
}
type seasonPassPurchase struct {
	Version   int              `json:"version"`
	FromTier  string           `json:"from_tier"`
	ToTier    string           `json:"to_tier"`
	CatalogID int64            `json:"catalog_id,omitempty"`
	Plan      seasonpass.Plan  `json:"plan,omitempty"`
	FromPlan  *seasonpass.Plan `json:"from_plan,omitempty"`
}

// Access follows paid source orders, including upgrades. A refunded order never
// silently becomes a fresh supply of tickets or benefits.
const validSeasonPassSQL = `p.revoked_at IS NULL AND EXISTS(SELECT 1 FROM shop_orders o WHERE o.id=p.source_order_id AND o.status='paid') AND NOT EXISTS(SELECT 1 FROM season_pass_purchases u JOIN shop_orders o ON o.id=u.order_id WHERE u.pass_id=p.id AND o.status<>'paid')`

func PersonSeasonPass(app *config.AppContext, person string) (*SeasonPass, error) {
	p := &SeasonPass{}
	var planRaw []byte
	e := app.DB.QueryRow(app.DatabaseContext(), `SELECT p.id::text,p.person_id::text,p.season,p.tier,p.recognition_name,p.recognition_public,p.plan_snapshot,
 (SELECT count(*) FROM season_ticket_credits c WHERE c.pass_id=p.id AND c.owner_id=p.person_id AND c.registration_id IS NULL),
 (SELECT count(*) FROM season_friend_codes c WHERE c.pass_id=p.id),
 (SELECT count(*) FROM season_guest_tickets g WHERE g.pass_id=p.id)
 FROM season_passes p WHERE p.person_id=$1 AND p.season=$2 AND `+validSeasonPassSQL, person, seasonpass.Year).Scan(&p.ID, &p.PersonID, &p.Season, &p.Tier, &p.RecognitionName, &p.RecognitionPublic, &planRaw, &p.Remaining, &p.FriendCodesIssued, &p.GuestsUsed)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	p.Plan, e = purchasedSeasonPlan(planRaw, p.Tier)
	return p, e
}
func PersonSeasonTickets(app *config.AppContext, person string) ([]SeasonTicketCredit, error) {
	rows, e := app.DB.Query(app.DatabaseContext(), `SELECT c.id::text,c.pass_id::text,c.owner_id::text,c.ordinal,coalesce(c.registration_id::text,''),coalesce(e.tag,''),coalesce(e.description,''),coalesce(r.ref_id,'') FROM season_ticket_credits c JOIN season_passes p ON p.id=c.pass_id LEFT JOIN registrations r ON r.id=c.registration_id LEFT JOIN conferences e ON e.id=r.conference_id WHERE c.owner_id=$1 AND `+validSeasonPassSQL+` ORDER BY c.created_at,c.ordinal`, person)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SeasonTicketCredit{}
	for rows.Next() {
		var c SeasonTicketCredit
		if e = rows.Scan(&c.ID, &c.PassID, &c.OwnerID, &c.Ordinal, &c.RegistrationID, &c.EventTag, &c.EventName, &c.TicketRef); e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func CreateSeasonPassPurchase(app *config.AppContext, person, key, tier, provider, terms string) (*ServicePurchase, error) {
	// Replay the immutable quote before recalculating an upgrade against a newer tier.
	var raw []byte
	e := app.DB.QueryRow(app.DatabaseContext(), `SELECT quote_snapshot FROM service_purchase_requests WHERE person_id=$1 AND request_key=$2`, person, key).Scan(&raw)
	if e == nil {
		var q ServiceQuote
		if json.Unmarshal(raw, &q) != nil || q.ProductCode != seasonpass.ProductCode {
			return nil, ErrServicePurchaseConflict
		}
		var f seasonPassPurchase
		if json.Unmarshal(q.Fulfillment, &f) != nil || f.ToTier != tier || q.Provider != provider {
			return nil, ErrServicePurchaseConflict
		}
		q.LegalAcceptance = nil
		return CreateTaxedServicePurchaseWithPolicy(app, person, key, q, ExpeditionConferenceTaxQuote(q.ExpiresAt), terms)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return nil, e
	}
	p, e := PersonSeasonPass(app, person)
	if e != nil {
		return nil, e
	}
	from := ""
	if p != nil {
		from = p.Tier
	}
	catalog, e := LoadSeasonCatalog(app)
	if e != nil {
		return nil, e
	}
	plan, e := catalog.Published.Available(tier)
	if e != nil {
		return nil, e
	}
	var fromPlan *seasonpass.Plan
	if p != nil {
		fromPlan = &p.Plan
	}
	amount, e := seasonpass.UpgradePrice(fromPlan, plan, provider)
	if e != nil {
		return nil, e
	}
	start, end := seasonpass.Period()
	if !time.Now().Before(end) {
		return nil, ErrSeasonPass
	}
	f, _ := json.Marshal(seasonPassPurchase{Version: 2, FromTier: from, ToTier: tier, CatalogID: catalog.PublishedID, Plan: plan, FromPlan: fromPlan})
	name := fmt.Sprintf("2027 %s season pass", plan.Name)
	if from != "" {
		name = "Upgrade to " + name
	}
	q := ServiceQuote{ProductCode: seasonpass.ProductCode, ResourceID: tier, Name: name, Provider: provider, Quantity: 1, UnitCents: amount, TotalCents: amount, PeriodStart: &start, PeriodEnd: &end, ExpiresAt: time.Now().Add(60 * time.Minute).UTC().Truncate(time.Second), Fulfillment: f}
	return CreateTaxedServicePurchaseWithPolicy(app, person, key, q, ExpeditionConferenceTaxQuote(q.ExpiresAt), terms)
}

func validateSeasonPassQuoteTx(ctx context.Context, tx pgx.Tx, person, key string, q ServiceQuote) error {
	var f seasonPassPurchase
	if json.Unmarshal(q.Fulfillment, &f) != nil || f.Version != 2 || f.ToTier != q.ResourceID {
		return ErrServiceQuote
	}
	id, catalog, e := seasonCatalogTx(ctx, tx)
	if e != nil {
		return e
	}
	if _, e = catalog.Available(f.ToTier); e != nil {
		return e
	}
	if f.Version == 2 && id != f.CatalogID {
		return fmt.Errorf("season-pass options changed; refresh checkout")
	}
	_, price, e := seasonQuotePlanTx(ctx, tx, q, f)
	if e != nil {
		return e
	}
	start, end := seasonpass.Period()
	if q.Quantity != 1 || q.TotalCents != price || q.UnitCents != price || q.TaxCents != 0 || q.PeriodStart == nil || q.PeriodEnd == nil || !q.PeriodStart.Equal(start) || !q.PeriodEnd.Equal(end) || q.RecurringInvoice || !time.Now().Before(end) {
		return ErrServiceQuote
	}
	// All purchase creation already holds service-purchase:<person>. Fulfillment
	// uses the same lock so tier checks cannot race an upgrade or initial purchase.
	var current string
	var oldRaw []byte
	e = tx.QueryRow(ctx, `SELECT tier,plan_snapshot FROM season_passes WHERE person_id=$1 AND season=$2`, person, seasonpass.Year).Scan(&current, &oldRaw)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return e
	}
	if current != f.FromTier {
		return ErrSeasonPass
	}
	if current != "" && f.Version == 2 {
		old, e := purchasedSeasonPlan(oldRaw, current)
		if e != nil || f.FromPlan == nil || old != *f.FromPlan {
			return ErrSeasonPass
		}
	}
	var pending bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM service_purchase_requests r JOIN shop_orders o ON o.id=r.order_id WHERE r.person_id=$1 AND r.request_key<>$2 AND r.quote_snapshot->>'product_code'=$3 AND o.status='pending' AND (o.checkout_expires_at>now() OR EXISTS(SELECT 1 FROM service_payment_attempts a WHERE a.purchase_id=r.id)))`, person, key, seasonpass.ProductCode).Scan(&pending)
	if e != nil {
		return e
	}
	if pending {
		return fmt.Errorf("a season-pass checkout is already pending; return to purchases and billing to finish it")
	}
	return nil
}

func FulfillSeasonPassPurchase(app *config.AppContext, orderID string) error {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var person, purchaseID string
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT r.person_id::text,r.id::text,r.quote_snapshot FROM service_purchase_requests r JOIN shop_orders o ON o.id=r.order_id WHERE o.id=$1 AND o.status='paid' AND r.person_id IS NOT NULL FOR UPDATE OF o`, orderID).Scan(&person, &purchaseID, &raw)
	if e != nil {
		return e
	}
	var q ServiceQuote
	var f seasonPassPurchase
	if json.Unmarshal(raw, &q) != nil || q.ProductCode != seasonpass.ProductCode || json.Unmarshal(q.Fulfillment, &f) != nil || (f.Version != 1 && f.Version != 2) {
		return ErrServiceFulfillment
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "service-purchase:"+person); e != nil {
		return e
	}
	var already bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM season_pass_purchases WHERE order_id=$1)`, orderID).Scan(&already); e != nil {
		return e
	}
	if already {
		return tx.Commit(ctx)
	}
	plan, amount, e := seasonQuotePlanTx(ctx, tx, q, f)
	if e != nil || amount != q.TotalCents || q.TaxCents != 0 || q.Quantity != 1 || q.LegalAcceptance == nil {
		return ErrServiceFulfillment
	}
	if _, e = tx.Exec(ctx, `SELECT id FROM shop_order_items WHERE order_id=$1 FOR UPDATE`, orderID); e != nil {
		return e
	}
	var valid bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM service_payment_attempts a WHERE a.purchase_id=r.id AND a.settled_at IS NOT NULL AND a.provider=o.payment_provider AND a.provider_reference=o.payment_provider_id)
 AND o.currency='USD' AND o.total_cents=$2 AND o.sales_tax_amount_cents=0 AND o.subtotal_cents=$2
 AND o.shipping_amount_cents=0 AND o.discount_amount_cents=0 AND o.import_duty_amount_cents=0 AND o.import_tax_amount_cents=0
 AND NOT EXISTS(SELECT 1 FROM shop_order_items i WHERE i.order_id=o.id AND (i.status<>'pending' OR i.fulfilled_quantity<>0 OR i.refunded_quantity<>0))
 AND `+serviceItemsMatchQuoteSQL+` FROM shop_orders o JOIN service_purchase_requests r ON r.order_id=o.id WHERE o.id=$1`, orderID, q.TotalCents).Scan(&valid)
	if e != nil {
		return e
	}
	if !valid {
		return ErrServiceFulfillment
	}
	var id, current string
	var oldPlanRaw []byte
	e = tx.QueryRow(ctx, `SELECT id::text,tier,plan_snapshot FROM season_passes WHERE person_id=$1 AND season=$2 AND revoked_at IS NULL FOR UPDATE`, person, seasonpass.Year).Scan(&id, &current, &oldPlanRaw)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return e
	}
	if current != f.FromTier {
		return ErrServiceFulfillment
	}
	if current != "" && f.Version == 2 {
		old, e := purchasedSeasonPlan(oldPlanRaw, current)
		if e != nil || f.FromPlan == nil || old != *f.FromPlan {
			return ErrServiceFulfillment
		}
	}
	planRaw, _ := json.Marshal(plan)
	if id == "" {
		e = tx.QueryRow(ctx, `INSERT INTO season_passes(person_id,season,tier,source_order_id,plan_snapshot) VALUES($1,$2,$3,$4,$5) RETURNING id::text`, person, seasonpass.Year, f.ToTier, orderID, planRaw).Scan(&id)
	} else {
		_, e = tx.Exec(ctx, `UPDATE season_passes SET tier=$2,plan_snapshot=$3 WHERE id=$1 AND revoked_at IS NULL`, id, f.ToTier, planRaw)
	}
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO season_pass_purchases(order_id,pass_id,from_tier,to_tier) VALUES($1,$2,$3,$4)`, orderID, id, f.FromTier, f.ToTier); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO season_ticket_credits(pass_id,ordinal,owner_id) SELECT $1,n,$2 FROM generate_series(1,$3::int) n ON CONFLICT(pass_id,ordinal) DO NOTHING`, id, person, plan.Tickets); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO season_benefit_deliveries(pass_id) VALUES($1) ON CONFLICT DO NOTHING`, id); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE shop_order_items SET fulfilled_quantity=quantity,status='fulfilled' WHERE order_id=$1`, orderID); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// ExpireSeasonPassAttempt is called only with authenticated provider evidence.
// A timeout in our own process is not proof that an invoice cannot be paid.
func ExpireSeasonPassAttempt(app *config.AppContext, attempt, provider, reference string) error {
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var order, status, product string
	e = tx.QueryRow(ctx, `SELECT o.id::text,o.status,r.quote_snapshot->>'product_code' FROM service_payment_attempts a JOIN service_purchase_requests r ON r.id=a.purchase_id JOIN shop_orders o ON o.id=r.order_id WHERE a.id=$1 AND a.provider=$2 AND a.provider_reference=$3 AND a.settled_at IS NULL FOR UPDATE OF o`, attempt, provider, reference).Scan(&order, &status, &product)
	if e == pgx.ErrNoRows {
		return nil
	}
	if e != nil {
		return e
	}
	if product != seasonpass.ProductCode {
		return nil
	}
	if status == "pending" {
		if _, e = tx.Exec(ctx, `UPDATE shop_orders SET status='cancelled' WHERE id=$1`, order); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}
