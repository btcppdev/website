package getters

import (
	"btcpp-web/internal/config"
	"context"
	"encoding/json"
)

// InsiderCheckoutView reads the existing shared ledger, scoped to its buyer.
// It is a presentation adapter, never a second order or entitlement record.
type InsiderCheckoutView struct {
	RequestID   string `json:"request_id"`
	ProductCode string `json:"product_code"`
	ResourceID  string `json:"resource_id,omitempty"`
	OrderID     string `json:"order_id"`
	Status      string `json:"status"`
	AmountCents int64  `json:"amount_cents"`
	Provider    string `json:"provider"`
	AttemptID   string `json:"-"`
	Reference   string `json:"-"`
}

func GetInsiderCheckoutView(ctx context.Context, app *config.AppContext, person, request string) (*InsiderCheckoutView, error) {
	v := &InsiderCheckoutView{RequestID: request}
	var raw []byte
	err := app.DB.QueryRow(ctx, `SELECT o.public_id,o.status,r.quote_snapshot,coalesce(a.id::text,''),coalesce(a.provider_reference,'')
	 FROM service_purchase_requests r JOIN shop_orders o ON o.id=r.order_id
	 LEFT JOIN service_payment_attempts a ON a.purchase_id=r.id
	 WHERE r.person_id=$1 AND r.request_key=$2
	 AND r.quote_snapshot->>'product_code' IN ('insider.article','insider.membership.monthly','insider.membership.annual')
	 ORDER BY a.created_at DESC LIMIT 1`, person, request).Scan(&v.OrderID, &v.Status, &raw, &v.AttemptID, &v.Reference)
	if err != nil {
		return nil, err
	}
	var quote ServiceQuote
	if err := json.Unmarshal(raw, &quote); err != nil {
		return nil, err
	}
	v.ProductCode, v.ResourceID, v.Provider, v.AmountCents = quote.ProductCode, quote.ResourceID, quote.Provider, quote.TotalCents
	return v, nil
}
