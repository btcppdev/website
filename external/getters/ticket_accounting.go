package getters

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"btcpp-web/external/coingecko"
	"btcpp-web/internal/types"
	"github.com/jackc/pgx/v5"
)

// AffiliateMath applies the 20% pool to actual ticket savings in fiat cents.
// The base excludes card surcharges, merchandise and tax.
func AffiliateMath(preDiscountPerTicket, count, paidTotal int64) (saved, earned int64) {
	original := preDiscountPerTicket * count
	saved = max(0, original-paidTotal)
	return saved, max(0, original/5-saved)
}

type discountTotal struct {
	ref                   string
	original, base, count int64
}

func discountTotals(lines []types.TicketCartLine) ([]discountTotal, error) {
	groups := make(map[string]discountTotal)
	for _, line := range lines {
		if line.DiscountRef == "" {
			continue
		}
		g := groups[line.DiscountRef]
		if line.Quantity == 0 || line.Quantity > 100 || line.OriginalCents > math.MaxInt64/100 || line.BaseCents > math.MaxInt64/100 || g.count+int64(line.Quantity) > 100 {
			return nil, fmt.Errorf("invalid discounted ticket amounts")
		}
		g.ref = line.DiscountRef
		g.count += int64(line.Quantity)
		g.original += int64(line.OriginalCents) * int64(line.Quantity)
		g.base += int64(line.BaseCents) * int64(line.Quantity)
		groups[g.ref] = g
	}
	totals := make([]discountTotal, 0, len(groups))
	for _, g := range groups {
		totals = append(totals, g)
	}
	// Lock multiple codes in a consistent order across events.
	slices.SortFunc(totals, func(a, b discountTotal) int { return strings.Compare(a.ref, b.ref) })
	return totals, nil
}

var errTicketRateRequired = errors.New("affiliate discount requires a BTC quote")

// The first attempt discovers whether this checkout actually needs a rate.
// Its transaction has rolled back before the HTTP call. A normal paid callback
// uses only the saved quote, even if the exchange is unavailable.
func withTicketRate(currency string, run func(float64) error) error {
	err := run(0)
	if !errors.Is(err, errTicketRateRequired) {
		return err
	}
	rate, err := coingecko.BitcoinPrice(currency)
	if err != nil || rate <= 0 || math.IsInf(rate, 0) || math.IsNaN(rate) {
		return fmt.Errorf("affiliate exchange rate unavailable, please retry checkout")
	}
	return run(rate)
}

func quoteTicketDiscount(c context.Context, tx pgx.Tx, reservation, provider, currency string, g discountTotal, rate float64, legacy bool) (string, error) {
	var code, email, person string
	err := tx.QueryRow(c, `SELECT code_name::text,coalesce(affiliate_email::text,''),coalesce(affiliate_person_id::text,'')
        FROM discounts WHERE id=$1 FOR SHARE`, g.ref).Scan(&code, &email, &person)
	if err != nil {
		return "", fmt.Errorf("load ticket discount: %w", err)
	}
	var saved, earned int64
	var price, source any
	if email != "" {
		if g.original <= 0 || g.base > g.original || strings.TrimSpace(currency) == "" {
			return "", fmt.Errorf("missing or invalid affiliate ticket pricing")
		}
		if rate == 0 {
			return "", errTicketRateRequired
		}
		saved, earned = AffiliateMath(g.original, 1, g.base)
		price, source = rate, "coingecko_checkout"
		if legacy {
			source = "coingecko_legacy_callback"
		}
	} else if person != "" {
		return "", fmt.Errorf("affiliate discount has no email")
	}
	// Round the pool once, then give the referrer the remainder. For a
	// full buyer discount the two rounded figures are identical.
	var id string
	err = tx.QueryRow(c, `WITH amounts AS (
        SELECT coalesce(round($10::bigint * 1000000::numeric / $12::numeric),0) saved,
               coalesce(round(($10::bigint+$11::bigint) * 1000000::numeric / $12::numeric),0) pool
    )
    INSERT INTO ticket_discount_quotes
        (reservation_id,provider,discount_ref,code_name_snapshot,affiliate_email,affiliate_person_id,
         tickets_count,original_cents,discounted_cents,saved_cents,earned_cents,btc_price,rate_source,currency,
         saved_sats,earned_sats)
    SELECT nullif($1,'')::uuid,$2,$3,$4,nullif($5,'')::citext,nullif($6,'')::uuid,
           $7,$8,$9,$10,$11,$12,$13,upper($14),saved,pool-saved FROM amounts RETURNING id::text`,
		reservation, provider, g.ref, code, email, person, g.count, g.original, g.base, saved, earned, price, source, currency).Scan(&id)
	return id, err
}

// settleTicketDiscounts is called under the reservation and conference locks,
// in the transaction that inserts the registrations. Unquoted payments can
// only come from checkouts already open when the new code was deployed.
func settleTicketDiscounts(c context.Context, tx pgx.Tx, entry *types.Entry, provider string, quoted bool, rate float64) error {
	lines := make([]types.TicketCartLine, 0, len(entry.Items))
	for _, item := range entry.Items {
		ref := entry.DiscountRef
		if entry.Cart {
			ref = item.DiscountRef
		}
		lines = append(lines, types.TicketCartLine{DiscountRef: ref, Quantity: 1, OriginalCents: item.OriginalCents, BaseCents: item.BaseCents})
	}
	groups, err := discountTotals(lines)
	if err != nil {
		return err
	}
	for _, g := range groups {
		var id string
		if quoted {
			err = tx.QueryRow(c, `SELECT id::text FROM ticket_discount_quotes
                WHERE reservation_id=$1 AND provider=$2 AND discount_ref=$3 AND currency=upper($4)
                AND tickets_count=$5 AND original_cents=$6 AND discounted_cents=$7 FOR UPDATE`,
				entry.ReservationID, provider, g.ref, entry.Currency, g.count, g.original, g.base).Scan(&id)
		} else {
			id, err = quoteTicketDiscount(c, tx, entry.ReservationID, provider, entry.Currency, g, rate, true)
		}
		if err != nil {
			return fmt.Errorf("match ticket discount: %w", err)
		}
		var affiliate bool
		if err = tx.QueryRow(c, `UPDATE ticket_discount_quotes SET checkout_id=$2,settled_at=now()
            WHERE id=$1 AND checkout_id IS NULL RETURNING affiliate_email IS NOT NULL`, id, entry.ID).Scan(&affiliate); err != nil {
			return err
		}
		// A deleted code has no counter. Its beneficiary and entitlement are
		// still preserved in the quote and the usage snapshot.
		if _, err = tx.Exec(c, `UPDATE discounts SET uses_count=uses_count+$2 WHERE id=$1`, g.ref, g.count); err != nil {
			return err
		}
		if !affiliate {
			continue
		}
		var usageID string
		err = tx.QueryRow(c, `INSERT INTO affiliate_usages
            (ticket_discount_quote_id,discount_id,conference_id,code_name_snapshot,affiliate_email,affiliate_person_id,
            saved_sats,earned_sats,tickets_count)
            SELECT q.id,d.id,$2,q.code_name_snapshot,q.affiliate_email,coalesce(q.affiliate_person_id,e.person_id),
                q.saved_sats,q.earned_sats,q.tickets_count
            FROM ticket_discount_quotes q LEFT JOIN discounts d ON d.id=q.discount_ref
            LEFT JOIN person_emails e ON e.email=q.affiliate_email WHERE q.id=$1 RETURNING id::text`, id, entry.ConfRef).Scan(&usageID)
		if err != nil {
			return fmt.Errorf("credit ticket affiliate: %w", err)
		}
	}
	return nil
}
