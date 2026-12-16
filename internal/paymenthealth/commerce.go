package paymenthealth

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Product filters apply to the expanded report. Legacy ticket-only fields stay
// available for older clients, and must never be added to these payment counts.
var Products = []string{"tickets", "mixed", "shop", "antarctica", "insider", "alerts", "season_pass", "other", "contributions"}

func Product(value string) (string, bool) {
	if value == "" || value == "all" {
		return "all", true
	}
	return value, slices.Contains(Products, value)
}

type Flow struct {
	Product     string     `json:"product"`
	Kind        string     `json:"kind"`
	Provider    string     `json:"provider"`
	Records     int64      `json:"records"`
	Paid        int64      `json:"paid"`
	Pending     int64      `json:"pending"`
	Closed      int64      `json:"closed"`
	Failed      int64      `json:"failed"`
	Refunded    int64      `json:"refunded"`
	ReviewTotal int64      `json:"review_total"`
	RateKnown   bool       `json:"rate_known"`
	Completion  Completion `json:"completion"`
}

type Review struct {
	ID         string    `json:"id"`
	Product    string    `json:"product"`
	Kind       string    `json:"kind"`
	Provider   string    `json:"provider"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
	ObservedAt time.Time `json:"observed_at"`
	Since      time.Time `json:"since"`
}

//go:embed commerce.sql
var commerceSQL string

type paymentRecord struct {
	Review
	CohortAt                                           time.Time
	EligibleAt                                         time.Time
	Paid, Pending, Closed, Failed, Refunded, RateKnown bool
}

func (r Review) priority() int {
	switch r.Reason {
	case "verified_renewal_failure":
		return 0
	case "settlement_not_applied", "fulfillment_review", "fulfillment_pending", "mixed_fulfillment_pending", "refund_failed":
		return 1
	case "renewal_unpaid_observation", "installment_overdue", "booking_review":
		return 2
	case "subscription_observation_missing", "subscription_observation_stale":
		return 4
	default:
		return 3
	}
}

func compareReviews(a, b Review) int {
	if c := cmp.Compare(a.priority(), b.priority()); c != 0 {
		return c
	}
	if c := a.Since.Compare(b.Since); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

func loadCommerce(ctx context.Context, tx pgx.Tx, out *Report, product string) error {
	rows, err := tx.Query(ctx, commerceSQL, out.WindowStart, out.GeneratedAt, product)
	if err != nil {
		return err
	}
	defer rows.Close()
	flows := map[string]*Flow{}
	for rows.Next() {
		var r paymentRecord
		if err := rows.Scan(&r.ID, &r.Product, &r.Kind, &r.Provider, &r.CreatedAt, &r.ObservedAt,
			&r.CohortAt, &r.EligibleAt, &r.Paid, &r.Pending, &r.Closed, &r.Failed, &r.Refunded,
			&r.RateKnown, &r.Reason, &r.Since); err != nil {
			return err
		}
		key := r.Product + "/" + r.Kind + "/" + r.Provider
		flow := flows[key]
		if flow == nil {
			if len(flows) >= 256 {
				return errors.New("unexpected payment monitoring group count")
			}
			flow = &Flow{Product: r.Product, Kind: r.Kind, Provider: r.Provider, RateKnown: r.RateKnown}
			flows[key] = flow
		}
		if !r.CohortAt.Before(out.WindowStart) && !r.CohortAt.After(out.GeneratedAt) {
			flow.Records++
			if r.Paid {
				flow.Paid++
			}
			if r.Pending {
				flow.Pending++
			}
			if r.Closed {
				flow.Closed++
			}
			if r.Failed {
				flow.Failed++
			}
			if r.Refunded {
				flow.Refunded++
			}
			flow.RateKnown = flow.RateKnown && r.RateKnown
			if r.RateKnown && !r.EligibleAt.After(out.GeneratedAt) {
				flow.Completion.Eligible++
				if r.Paid {
					flow.Completion.Completed++
				}
			}
		}
		if r.Reason != "" {
			flow.ReviewTotal++
			out.ReviewsTotal++
			if len(out.Reviews) < IssueLimit || compareReviews(r.Review, out.Reviews[len(out.Reviews)-1]) < 0 {
				out.Reviews = append(out.Reviews, r.Review)
				slices.SortFunc(out.Reviews, compareReviews)
				if len(out.Reviews) > IssueLimit {
					out.Reviews = out.Reviews[:IssueLimit]
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	keys := make([]string, 0, len(flows))
	for key := range flows {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		flow := flows[key]
		if flow.RateKnown && flow.Completion.Eligible > 0 {
			rate := 100 * float64(flow.Completion.Completed) / float64(flow.Completion.Eligible)
			flow.Completion.Percent = &rate
		}
		out.Flows = append(out.Flows, *flow)
	}
	out.ReviewsTruncated = out.ReviewsTotal > int64(len(out.Reviews))
	return nil
}
