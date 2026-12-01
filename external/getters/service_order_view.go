package getters

import (
	"context"
	"encoding/json"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/expedition"
	"btcpp-web/internal/seasonpass"
)

type ServiceOrderView struct {
	ID               string
	PublicID         string
	Status           string
	Currency         string
	TotalCents       int64
	TaxCents         int64
	RefundedCents    int64
	RefundedSatoshis int64
	CreatedAt        time.Time
	PaymentVerified  bool
	AccessState      string
	ExpeditionState  string
	Quote            ServiceQuote
}

// ServiceOrderForPerson authorizes in the query, using the immutable purchase's
// account binding. Neither knowledge of an order URL nor matching email is enough.
func ServiceOrderForPerson(ctx context.Context, app *config.AppContext, personID, publicID string) (*ServiceOrderView, error) {
	var order ServiceOrderView
	var raw []byte
	err := app.DB.QueryRow(ctx, `SELECT o.id::text,o.public_id,o.status,o.currency,o.total_cents,o.sales_tax_amount_cents,o.created_at,r.quote_snapshot,
 (SELECT coalesce(sum(f.amount_cents),0) FROM service_payment_refunds f JOIN service_payment_attempts a ON a.id=f.attempt_id WHERE a.purchase_id=r.id),
 (SELECT coalesce(sum(f.amount_satoshis),0) FROM service_payment_refunds f JOIN service_payment_attempts a ON a.id=f.attempt_id WHERE a.purchase_id=r.id),
		EXISTS(SELECT 1 FROM service_payment_attempts a WHERE a.purchase_id=r.id AND a.settled_at IS NOT NULL),
		CASE WHEN e.id IS NULL THEN 'pending'
		WHEN e.revoked_at IS NOT NULL OR o.status<>'paid' THEN 'inactive'
		WHEN e.ends_at IS NOT NULL AND e.ends_at<=now() THEN 'expired'
		WHEN e.starts_at IS NOT NULL AND e.starts_at>now() THEN 'scheduled'
		ELSE 'active' END
		FROM service_purchase_requests r JOIN shop_orders o ON o.id=r.order_id
		LEFT JOIN service_entitlements e ON e.purchase_id=r.id
		WHERE r.person_id=$1 AND o.public_id=$2`, personID, publicID).Scan(&order.ID, &order.PublicID, &order.Status, &order.Currency, &order.TotalCents, &order.TaxCents, &order.CreatedAt, &raw, &order.RefundedCents, &order.RefundedSatoshis, &order.PaymentVerified, &order.AccessState)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &order.Quote); err != nil {
		return nil, err
	}
	if order.Quote.ProductCode == expedition.ProductCode {
		err = app.DB.QueryRow(ctx, `SELECT COALESCE((SELECT r.state FROM expedition_reservations r JOIN expedition_installments i ON i.reservation_id=r.id WHERE r.id::text=$1 AND r.buyer_id=$2 AND i.paid_order_id=$3),'pending')`, order.Quote.ResourceID, personID, order.ID).Scan(&order.ExpeditionState)
		if err != nil {
			return nil, err
		}
	}
	if order.Quote.ProductCode == seasonpass.ProductCode && order.Status == "paid" {
		var fulfilled bool
		if err := app.DB.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM season_pass_purchases u JOIN season_passes p ON p.id=u.pass_id WHERE u.order_id=$1 AND `+validSeasonPassSQL+`)`, order.ID).Scan(&fulfilled); err != nil {
			return nil, err
		}
		if fulfilled {
			order.AccessState = "active"
		}
	}
	return &order, nil
}
