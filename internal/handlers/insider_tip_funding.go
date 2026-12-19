package handlers

import (
	"context"
	"errors"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"github.com/jackc/pgx/v5"
)

func deliverInsiderTipFunding(ctx context.Context, app *config.AppContext, tipID string) error {
	limit := 20
	if tipID != "" {
		limit = 2
	}
	for i := 0; i < limit; i++ {
		job, err := getters.ClaimInsiderTipFunding(ctx, app, tipID, time.Now().UTC())
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		prefix := "opennode:tip:" + job.TipID + ":"
		event := insiderSettlementEvent{
			EventID: prefix + job.Kind, EventKind: job.Kind, ProductCode: "insider.article.tip",
			ResourceID: job.PublicationID, ContributionPublicationID: job.PublicationID,
			SourceReference: "insider-tip:" + job.TipID, PersonID: job.ContributorID,
			Provider: "opennode", ProviderReference: job.ChargeID,
			AmountCents: job.AmountCents, SettledSats: job.AmountSats, Currency: "USD",
			QuotedAt: job.QuotedAt, OccurredAt: job.OccurredAt,
		}
		if job.Kind == "reversed" {
			event.ReversesEventID = prefix + "settled"
		}
		deliveryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = postInsiderSettlement(deliveryCtx, app, event)
		cancel()
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		finishErr := getters.FinishInsiderTipFunding(finishCtx, app, job, err == nil, time.Now().UTC())
		finishCancel()
		if err != nil || finishErr != nil {
			return errors.Join(err, finishErr)
		}
	}
	return nil
}
