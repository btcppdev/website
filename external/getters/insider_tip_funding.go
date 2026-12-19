package getters

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"github.com/jackc/pgx/v5"
)

type insiderTipFundingQuote struct {
	Cents    int64
	Rate     string
	QuotedAt time.Time
}

func quoteInsiderTipFunding(ctx context.Context, app *config.AppContext, sats int64) (insiderTipFundingQuote, error) {
	if strings.TrimSpace(app.Env.InsiderFulfillmentEndpoint) == "" || strings.TrimSpace(app.Env.InsiderFulfillmentToken) == "" {
		return insiderTipFundingQuote{}, errors.New("Insider funding fulfillment is not configured")
	}
	var rates struct {
		Data map[string]map[string]json.Number `json:"data"`
	}
	if err := insiderTipOpenNode(ctx, app, "GET", "/v1/rates", nil, &rates); err != nil {
		return insiderTipFundingQuote{}, err
	}
	rate := rates.Data["BTCUSD"]["USD"].String()
	cents, err := insiderTipFundingCents(sats, rate)
	return insiderTipFundingQuote{Cents: cents, Rate: rate, QuotedAt: time.Now().UTC()}, err
}

// Convert using exact decimal arithmetic and round down to the nearest cent.
// Never overstate the goal or change the satoshi allocation to authors.
func insiderTipFundingCents(sats int64, rate string) (int64, error) {
	if sats < 21 || sats > 1_000_000 || len(rate) > 40 {
		return 0, errors.New("invalid funding quote")
	}
	r, ok := new(big.Rat).SetString(rate)
	if !ok || r.Sign() <= 0 || r.Cmp(big.NewRat(1_000_000_000, 1)) > 0 {
		return 0, errors.New("invalid USD exchange rate")
	}
	r.Mul(r, big.NewRat(sats, 1_000_000))
	cents := new(big.Int).Quo(r.Num(), r.Denom())
	if !cents.IsInt64() || cents.Int64() > 100_000_000 {
		return 0, errors.New("funding quote exceeds the supported amount")
	}
	return cents.Int64(), nil
}

func loadInsiderTipFunding(ctx context.Context, app *config.AppContext, tip *InsiderTip) error {
	var cents int64
	var accepted bool
	err := app.DB.QueryRow(ctx, `SELECT amount_cents,settlement_accepted_at IS NOT NULL FROM insider_tip_funding WHERE tip_id=$1`, tip.ID).Scan(&cents, &accepted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	tip.FundingAmountCents = &cents
	tip.FundingStatus = "pending"
	if accepted {
		tip.FundingStatus = "applied"
	}
	return nil
}

type InsiderTipFundingJob struct {
	TipID, PublicationID, ContributorID, ChargeID, Kind string
	AmountCents, AmountSats, Attempt                    int64
	QuotedAt, OccurredAt                                time.Time
}

// Settlement must be accepted before a reversal can be delivered. A lease
// permits multiple web/worker processes; receiver idempotency covers retries.
func ClaimInsiderTipFunding(ctx context.Context, app *config.AppContext, tipID string, now time.Time) (*InsiderTipFundingJob, error) {
	var job InsiderTipFundingJob
	err := app.DB.QueryRow(ctx, `WITH due AS (
 SELECT tip_id FROM insider_tip_funding
 WHERE settled_at IS NOT NULL AND (settlement_accepted_at IS NULL OR (reversed_at IS NOT NULL AND reversal_accepted_at IS NULL))
 AND lease_until<=$2 AND next_attempt_at<=$2 AND ($1='' OR tip_id::text=$1)
 ORDER BY next_attempt_at,tip_id FOR UPDATE SKIP LOCKED LIMIT 1
 ), claimed AS (
 UPDATE insider_tip_funding f SET attempts=attempts+1,lease_until=$3
 FROM due WHERE f.tip_id=due.tip_id RETURNING f.*
 ) SELECT f.tip_id::text,t.publication_id::text,f.contributor_id,t.charge_id,f.amount_cents,t.amount_sats,f.attempts,f.quoted_at,
 CASE WHEN f.settlement_accepted_at IS NULL THEN 'settled' ELSE 'reversed' END,
 CASE WHEN f.settlement_accepted_at IS NULL THEN f.settled_at ELSE f.reversed_at END
 FROM claimed f JOIN insider_article_tips t ON t.id=f.tip_id`, tipID, now, now.Add(time.Minute)).Scan(
		&job.TipID, &job.PublicationID, &job.ContributorID, &job.ChargeID, &job.AmountCents, &job.AmountSats, &job.Attempt, &job.QuotedAt, &job.Kind, &job.OccurredAt)
	return &job, err
}

func FinishInsiderTipFunding(ctx context.Context, app *config.AppContext, job *InsiderTipFundingJob, accepted bool, now time.Time) error {
	delay := time.Minute
	if accepted {
		delay = 0
	} else {
		for i := int64(1); i < job.Attempt && delay < time.Hour; i++ {
			delay *= 2
		}
		if delay > time.Hour {
			delay = time.Hour
		}
	}
	_, err := app.DB.Exec(ctx, `UPDATE insider_tip_funding SET
 settlement_accepted_at=CASE WHEN $3 AND $4='settled' THEN coalesce(settlement_accepted_at,$5) ELSE settlement_accepted_at END,
 reversal_accepted_at=CASE WHEN $3 AND $4='reversed' THEN coalesce(reversal_accepted_at,$5) ELSE reversal_accepted_at END,
 lease_until=$5,next_attempt_at=$6 WHERE tip_id=$1 AND attempts=$2`, job.TipID, job.Attempt, accepted, job.Kind, now, now.Add(delay))
	return err
}
