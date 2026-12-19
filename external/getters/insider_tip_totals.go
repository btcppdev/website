package getters

import (
	"btcpp-web/internal/config"
	"context"
)

type InsiderTipTotal struct {
	AmountSats int64 `json:"amount_sats"`
	TipCount   int64 `json:"tip_count"`
}

// GetInsiderTipTotals reads the verified ledger, including historical payments.
// Pending, expired, failed and refunded invoices do not contribute to totals.
func GetInsiderTipTotals(ctx context.Context, app *config.AppContext, publicationIDs []string) (map[string]InsiderTipTotal, error) {
	rows, err := app.DB.Query(ctx, `SELECT p.id::text,coalesce(sum(t.amount_sats),0),count(t.id)
		FROM unnest($1::uuid[]) AS p(id)
		LEFT JOIN insider_article_tips t ON t.publication_id=p.id AND t.status='paid'
		GROUP BY p.id`, publicationIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string]InsiderTipTotal, len(publicationIDs))
	for rows.Next() {
		var id string
		var total InsiderTipTotal
		if err := rows.Scan(&id, &total.AmountSats, &total.TipCount); err != nil {
			return nil, err
		}
		totals[id] = total
	}
	return totals, rows.Err()
}
