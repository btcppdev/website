package getters

import (
	"context"
	"errors"
	"sort"
	"time"

	"btcpp-web/internal/config"
	"github.com/jackc/pgx/v5"
)

type InsiderTipAuthorAllocation struct {
	PersonID   string `json:"person_id"`
	Weight     int    `json:"weight"`
	AmountSats int64  `json:"amount_sats"`
}
type InsiderTipAllocation struct {
	Basis         string                       `json:"basis"`
	PolicyVersion int64                        `json:"policy_version"`
	PoolBPS       int                          `json:"pool_bps"`
	PoolSats      int64                        `json:"pool_sats"`
	Authors       []InsiderTipAuthorAllocation `json:"authors"`
}

func defaultInsiderTipAllocation(in InsiderTipRequest) *InsiderTipAllocation {
	a := &InsiderTipAllocation{Basis: "gross", PoolBPS: 2000, PoolSats: in.AmountSats * 2000 / 10000}
	for _, author := range in.Authors {
		a.Authors = append(a.Authors, InsiderTipAuthorAllocation{PersonID: author.PersonID, Weight: 1})
	}
	distributeTipPool(a)
	return a
}
func distributeTipPool(a *InsiderTipAllocation) {
	sort.Slice(a.Authors, func(i, j int) bool { return a.Authors[i].PersonID < a.Authors[j].PersonID })
	total := int64(0)
	for _, author := range a.Authors {
		total += int64(author.Weight)
	}
	if total <= 0 {
		return
	}
	type remainder struct {
		index int
		value int64
		id    string
	}
	var rest []remainder
	var used int64
	for i := range a.Authors {
		numerator := a.PoolSats * int64(a.Authors[i].Weight)
		a.Authors[i].AmountSats = numerator / total
		used += a.Authors[i].AmountSats
		rest = append(rest, remainder{i, numerator % total, a.Authors[i].PersonID})
	}
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].value != rest[j].value {
			return rest[i].value > rest[j].value
		}
		return rest[i].id < rest[j].id
	})
	for i := int64(0); i < a.PoolSats-used; i++ {
		a.Authors[rest[i].index].AmountSats++
	}
}
func validateInsiderTipAllocation(in InsiderTipRequest) error {
	if in.Allocation == nil {
		return nil
	} // Initial client compatibility: 20%, equal, gross.
	a := in.Allocation
	invalid := errors.New("invalid author tip allocation")
	if a.Basis != "gross" || a.PolicyVersion < 0 || a.PoolBPS < 0 || a.PoolBPS > 10000 || a.PoolSats != in.AmountSats*int64(a.PoolBPS)/10000 || len(a.Authors) != len(in.Authors) {
		return invalid
	}
	authors := map[string]bool{}
	for _, p := range in.Authors {
		authors[p.PersonID] = true
	}
	total := 0
	equal := true
	amounts := map[string]int64{}
	for _, p := range a.Authors {
		if !authors[p.PersonID] || p.Weight < 0 || p.Weight > 10000 || p.AmountSats < 0 {
			return invalid
		}
		delete(authors, p.PersonID)
		amounts[p.PersonID] = p.AmountSats
		total += p.Weight
		equal = equal && p.Weight == 1
	}
	if len(authors) != 0 || total == 0 || !equal && total != 10000 {
		return invalid
	}
	expected := *a
	expected.Authors = append([]InsiderTipAuthorAllocation(nil), a.Authors...)
	distributeTipPool(&expected)
	for _, p := range expected.Authors {
		if amounts[p.PersonID] != p.AmountSats {
			return invalid
		}
	}
	return nil
}

type InsiderTipEarning struct {
	TipID        string    `json:"tip_id"`
	ArticleTitle string    `json:"article_title"`
	ArticleURL   string    `json:"article_url"`
	Kind         string    `json:"kind"`
	AmountSats   int64     `json:"amount_sats"`
	RecordedAt   time.Time `json:"recorded_at"`
}
type InsiderTipEarnings struct {
	AccruedSats  int64               `json:"accrued_sats"`
	ReversedSats int64               `json:"reversed_sats"`
	BalanceSats  int64               `json:"balance_sats"`
	Entries      []InsiderTipEarning `json:"entries"`
}

func GetInsiderTipEarnings(ctx context.Context, app *config.AppContext, personID string) (*InsiderTipEarnings, error) {
	out := &InsiderTipEarnings{Entries: []InsiderTipEarning{}}
	tx, err := app.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `SELECT coalesce(sum(amount_sats) FILTER(WHERE kind='accrual'),0),-coalesce(sum(amount_sats) FILTER(WHERE kind='reversal'),0),coalesce(sum(amount_sats),0) FROM insider_tip_author_earnings WHERE person_id=$1`, personID).Scan(&out.AccruedSats, &out.ReversedSats, &out.BalanceSats)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT e.tip_id::text,t.title,t.canonical_url,e.kind,e.amount_sats,e.recorded_at FROM insider_tip_author_earnings e JOIN insider_article_tips t ON t.id=e.tip_id WHERE e.person_id=$1 ORDER BY e.recorded_at DESC,e.tip_id,e.kind LIMIT 25`, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e InsiderTipEarning
		if err = rows.Scan(&e.TipID, &e.ArticleTitle, &e.ArticleURL, &e.Kind, &e.AmountSats, &e.RecordedAt); err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, e)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, tx.Commit(ctx)
}
