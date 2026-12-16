// Package paymenthealth reports observed checkout and receipt processing state.
// It never infers a wallet payment failure from an unpaid checkout.
package paymenthealth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const Maturity = 35 * time.Minute
const CreationReviewAge = 2 * time.Minute
const IssueLimit = 50

type Completion struct {
	Eligible  int64    `json:"eligible"`
	Completed int64    `json:"completed"`
	Percent   *float64 `json:"percent"`
}
type Checkouts struct {
	Provider   string     `json:"provider"`
	Created    int64      `json:"created"`
	Fulfilled  int64      `json:"fulfilled"`
	Pending    int64      `json:"pending"`
	Released   int64      `json:"released"`
	Completion Completion `json:"completion"`
}
type Issue struct {
	ID         string    `json:"id"`
	Conference string    `json:"conference"`
	Provider   string    `json:"provider"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}
type Contributions struct {
	Received          int64    `json:"received"`
	AmountMSat        int64    `json:"amount_msat"`
	AttemptsObserved  bool     `json:"attempts_observed"`
	CompletionPercent *float64 `json:"completion_percent"`
}
type Monitor struct {
	NodeID       string     `json:"node_id"`
	OpenPools    int64      `json:"open_pools"`
	LastCaughtUp *time.Time `json:"last_caught_up_at"`
	Status       string     `json:"status"`
}
type Report struct {
	CoverageVersion  int           `json:"coverage_version"`
	Product          string        `json:"product"`
	Products         []string      `json:"products"`
	Flows            []Flow        `json:"flows"`
	Reviews          []Review      `json:"reviews"`
	ReviewsTotal     int64         `json:"reviews_total"`
	ReviewsTruncated bool          `json:"reviews_truncated"`
	GeneratedAt      time.Time     `json:"generated_at"`
	WindowStart      time.Time     `json:"window_start"`
	CompletionCutoff time.Time     `json:"completion_cutoff"`
	Checkouts        []Checkouts   `json:"checkouts"`
	Issues           []Issue       `json:"issues"`
	IssuesTotal      int64         `json:"issues_total"`
	IssuesTruncated  bool          `json:"issues_truncated"`
	Contributions    Contributions `json:"contributions"`
	Monitors         []Monitor     `json:"monitors"`
}

func Window(value string) (time.Duration, bool) {
	switch value {
	case "1h":
		return time.Hour, true
	case "", "24h":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	}
	return 0, false
}

// Load uses a single read-only database snapshot and never calls payment providers.
// The window uses each flow's start or due time; legacy checkout fields retain
// their reservation-creation cohort. Outstanding reviews span all dates.
func Load(ctx context.Context, db *pgxpool.Pool, now time.Time, window time.Duration, products ...string) (*Report, error) {
	if db == nil {
		return nil, errors.New("payment monitoring database unavailable")
	}
	if window != time.Hour && window != 24*time.Hour && window != 7*24*time.Hour {
		return nil, errors.New("invalid monitoring window")
	}
	product := "all"
	if len(products) > 1 {
		return nil, errors.New("choose one product")
	}
	if len(products) == 1 {
		var ok bool
		product, ok = Product(products[0])
		if !ok {
			return nil, errors.New("unknown product")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	now = now.UTC()
	out := &Report{GeneratedAt: now, WindowStart: now.Add(-window), CompletionCutoff: now.Add(-Maturity), Checkouts: []Checkouts{}, Issues: []Issue{}, Monitors: []Monitor{}}
	out.CoverageVersion = 2
	out.Product = product
	out.Products = append([]string{}, Products...)
	out.Flows = []Flow{}
	out.Reviews = []Review{}
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT provider,count(*),count(*) FILTER(WHERE status='fulfilled'),count(*) FILTER(WHERE status='pending'),count(*) FILTER(WHERE status='released'),count(*) FILTER(WHERE created_at<=$3),count(*) FILTER(WHERE created_at<=$3 AND status='fulfilled') FROM ticket_reservations WHERE created_at>=$1 AND created_at<=$2 GROUP BY provider ORDER BY provider`, out.WindowStart, now, out.CompletionCutoff)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c Checkouts
		if err = rows.Scan(&c.Provider, &c.Created, &c.Fulfilled, &c.Pending, &c.Released, &c.Completion.Eligible, &c.Completion.Completed); err != nil {
			rows.Close()
			return nil, err
		}
		if c.Completion.Eligible > 0 {
			percent := 100 * float64(c.Completion.Completed) / float64(c.Completion.Eligible)
			c.Completion.Percent = &percent
		}
		out.Checkouts = append(out.Checkouts, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Review candidates span all pending checkouts, even those older than the rate window.
	err = tx.QueryRow(ctx, `SELECT count(*) FROM ticket_reservations WHERE status='pending' AND ((provider_id='' AND created_at<=$1) OR (provider_id<>'' AND created_at<=$2))`, now.Add(-CreationReviewAge), out.CompletionCutoff).Scan(&out.IssuesTotal)
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT r.id::text,c.tag,r.provider,CASE WHEN r.provider_id='' THEN 'checkout_unlinked' ELSE 'checkout_overdue' END,r.created_at,r.updated_at FROM ticket_reservations r JOIN conferences c ON c.id=r.conference_id WHERE r.status='pending' AND ((r.provider_id='' AND r.created_at<=$1) OR (r.provider_id<>'' AND r.created_at<=$2)) ORDER BY r.created_at,r.id LIMIT $3`, now.Add(-CreationReviewAge), out.CompletionCutoff, IssueLimit)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var i Issue
		if err = rows.Scan(&i.ID, &i.Conference, &i.Provider, &i.Reason, &i.CreatedAt, &i.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		out.Issues = append(out.Issues, i)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out.IssuesTruncated = out.IssuesTotal > int64(len(out.Issues))
	// Only credited pool receipts are contributions; unrelated node receipts are excluded.
	err = tx.QueryRow(ctx, `SELECT count(*),coalesce(sum(r.received_msat),0)::bigint FROM community_payment_receipts r JOIN community_pool_credits c USING(node_id,payment_hash) WHERE r.paid_at>=$1 AND r.paid_at<=$2`, out.WindowStart, now).Scan(&out.Contributions.Received, &out.Contributions.AmountMSat)
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT p.node_id,count(*) FILTER(WHERE p.status='open'),c.synced_at FROM community_prize_pools p LEFT JOIN community_payment_cursors c ON c.node_id=p.node_id WHERE p.node_id<>'' GROUP BY p.node_id,c.synced_at ORDER BY p.node_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var m Monitor
		if err = rows.Scan(&m.NodeID, &m.OpenPools, &m.LastCaughtUp); err != nil {
			rows.Close()
			return nil, err
		}
		m.Status = MonitorStatus(m.LastCaughtUp, now)
		out.Monitors = append(out.Monitors, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err = loadCommerce(ctx, tx, out, product); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// A recent catch-up is evidence about receipt ingestion, not node reachability.
func MonitorStatus(last *time.Time, now time.Time) string {
	if last == nil {
		return "never_synced"
	}
	age := now.Sub(*last)
	if age < 0 || age > 90*time.Second {
		return "delayed"
	}
	return "recently_caught_up"
}
