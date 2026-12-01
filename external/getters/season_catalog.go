package getters

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/seasonpass"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
)

type SeasonCatalog struct {
	Revision, PublishedID int64
	Draft, Published      seasonpass.Catalog
}

var ErrSeasonCatalogConflict = errors.New("Someone else updated the season passes. Reload before saving.")

func LoadSeasonCatalog(app *config.AppContext) (SeasonCatalog, error) {
	var c SeasonCatalog
	var draft, published []byte
	e := app.DB.QueryRow(app.DatabaseContext(), `SELECT c.revision,c.published_id,c.draft,v.catalog FROM season_catalog c JOIN season_catalog_versions v ON v.id=c.published_id WHERE c.season=2027`).Scan(&c.Revision, &c.PublishedID, &draft, &published)
	if e != nil {
		return c, e
	}
	if e = json.Unmarshal(draft, &c.Draft); e != nil {
		return c, e
	}
	e = json.Unmarshal(published, &c.Published)
	return c, e
}
func SaveSeasonCatalog(app *config.AppContext, actor string, revision int64, draft seasonpass.Catalog, publish bool) error {
	if e := draft.Validate(); e != nil {
		return e
	}
	ctx := app.DatabaseContext()
	tx, e := app.DB.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var current, published int64
	if e = tx.QueryRow(ctx, `SELECT revision,published_id FROM season_catalog WHERE season=2027 FOR UPDATE`).Scan(&current, &published); e != nil {
		return e
	}
	if current != revision {
		return ErrSeasonCatalogConflict
	}
	raw, e := json.Marshal(draft)
	if e != nil {
		return e
	}
	if publish {
		if e = tx.QueryRow(ctx, `INSERT INTO season_catalog_versions(season,catalog,created_by) VALUES(2027,$1,$2::uuid) RETURNING id`, raw, nullableUUID(actor)).Scan(&published); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE season_catalog SET draft=$1,published_id=$2,revision=revision+1,updated_by=$3::uuid,updated_at=now() WHERE season=2027`, raw, published, nullableUUID(actor)); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func seasonCatalogTx(ctx context.Context, tx pgx.Tx) (int64, seasonpass.Catalog, error) {
	var id int64
	var raw []byte
	var c seasonpass.Catalog
	e := tx.QueryRow(ctx, `SELECT c.published_id,v.catalog FROM season_catalog c JOIN season_catalog_versions v ON v.id=c.published_id WHERE c.season=2027 FOR SHARE OF c`).Scan(&id, &raw)
	if e == nil {
		e = json.Unmarshal(raw, &c)
	}
	return id, c, e
}
func requireSeasonSalesTx(ctx context.Context, tx pgx.Tx, tier string) error {
	_, c, e := seasonCatalogTx(ctx, tx)
	if e != nil {
		return e
	}
	_, e = c.Available(tier)
	return e
}
func SeasonPassSalesAvailable(app *config.AppContext) bool {
	if app == nil || app.DB == nil {
		return false
	}
	c, e := LoadSeasonCatalog(app)
	return e == nil && c.Published.HasSales()
}
func purchasedSeasonPlan(raw []byte, tier string) (seasonpass.Plan, error) {
	var p seasonpass.Plan
	if len(raw) == 0 {
		return seasonpass.Lookup(tier)
	} // pre-catalog checkout compatibility
	if e := json.Unmarshal(raw, &p); e != nil {
		return p, e
	}
	if p.Key != tier || p.Tickets < 1 {
		return p, ErrSeasonPass
	}
	return p, nil
}

// The quote embeds a plan, but verifies it against an immutable server revision.
func seasonQuotePlanTx(ctx context.Context, tx pgx.Tx, q ServiceQuote, f seasonPassPurchase) (seasonpass.Plan, int64, error) {
	var plan seasonpass.Plan
	if f.Version == 1 {
		p, e := seasonpass.Lookup(f.ToTier)
		if e != nil {
			return plan, 0, e
		}
		amount, e := seasonpass.Price(f.FromTier, f.ToTier, q.Provider)
		return p, amount, e
	}
	if f.Version != 2 || f.CatalogID <= 0 {
		return plan, 0, ErrServiceQuote
	}
	var raw []byte
	var c seasonpass.Catalog
	if e := tx.QueryRow(ctx, `SELECT catalog FROM season_catalog_versions WHERE id=$1 AND season=2027`, f.CatalogID).Scan(&raw); e != nil {
		return plan, 0, e
	}
	if e := json.Unmarshal(raw, &c); e != nil {
		return plan, 0, e
	}
	offer, e := c.Offer(f.ToTier)
	if e != nil || f.Plan != offer.Plan {
		return plan, 0, ErrServiceQuote
	}
	var from *seasonpass.Plan
	if f.FromTier != "" {
		if f.FromPlan == nil || f.FromPlan.Key != f.FromTier {
			return plan, 0, ErrServiceQuote
		}
		from = f.FromPlan
	}
	amount, e := seasonpass.UpgradePrice(from, offer.Plan, q.Provider)
	if e != nil {
		return plan, 0, fmt.Errorf("invalid season pass upgrade: %w", e)
	}
	return offer.Plan, amount, nil
}
