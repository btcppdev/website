package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"github.com/jackc/pgx/v5"
)

func processSeasonBenefitDelivery(ctx context.Context, app *config.AppContext, client *http.Client) error {
	return processSeasonBenefitDeliveryJob(ctx, app, client, "")
}
func processSeasonBenefitDeliveryJob(ctx context.Context, app *config.AppContext, client *http.Client, passID string) error {
	if strings.TrimSpace(app.Env.InsiderFulfillmentEndpoint) == "" || strings.TrimSpace(app.Env.InsiderFulfillmentToken) == "" {
		return nil
	}
	endpoint, e := url.Parse(app.Env.InsiderFulfillmentEndpoint)
	if e != nil || endpoint.Host == "" || endpoint.User != nil || (app.Env.Prod && endpoint.Scheme != "https") {
		return fmt.Errorf("invalid Insider benefit endpoint")
	}
	endpoint.Path = "/api/internal/benefits/season-pass"
	endpoint.RawPath = ""
	endpoint.RawQuery = ""
	endpoint.Fragment = ""
	var pass, person string
	var attempt int
	var active bool
	e = app.DB.QueryRow(ctx, `WITH state AS (
 SELECT d.pass_id,((p.plan_snapshot->>'Insider')::boolean AND p.revoked_at IS NULL AND o.status='paid' AND NOT EXISTS(
 SELECT 1 FROM season_pass_purchases u JOIN shop_orders changed ON changed.id=u.order_id WHERE u.pass_id=p.id AND changed.status<>'paid')) AS active
 FROM season_benefit_deliveries d JOIN season_passes p ON p.id=d.pass_id JOIN shop_orders o ON o.id=p.source_order_id
 WHERE p.person_id IS NOT NULL AND ($1='' OR p.id::text=$1)
 ), due AS (
 SELECT d.pass_id,s.active FROM season_benefit_deliveries d JOIN state s ON s.pass_id=d.pass_id
 WHERE d.insider_active IS DISTINCT FROM s.active AND d.next_attempt_at<=now() AND d.lease_until<=now()
 ORDER BY d.next_attempt_at FOR UPDATE OF d SKIP LOCKED LIMIT 1
 ) UPDATE season_benefit_deliveries d SET attempts=d.attempts+1,lease_until=now()+interval '2 minutes'
 FROM due,season_passes p WHERE d.pass_id=due.pass_id AND p.id=d.pass_id
 RETURNING d.pass_id::text,p.person_id::text,d.attempts,due.active`, passID).Scan(&pass, &person, &attempt, &active)
	if e == pgx.ErrNoRows {
		return nil
	}
	if e != nil {
		return e
	}
	payload, _ := json.Marshal(map[string]any{"pass_id": pass, "person_id": person, "season": 2027, "active": active})
	requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint.String(), bytes.NewReader(payload))
	if e == nil {
		req.Header.Set("Authorization", "Bearer "+app.Env.InsiderFulfillmentToken)
		req.Header.Set("Content-Type", "application/json")
		// Authorization must never follow a redirect to another host.
		safeClient := *client
		safeClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := safeClient.Do(req)
		e = err
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				e = fmt.Errorf("Insider benefit delivery returned %d", resp.StatusCode)
			}
		}
	}
	if e != nil {
		_, saveErr := app.DB.Exec(ctx, `UPDATE season_benefit_deliveries SET next_attempt_at=now()+interval '5 minutes',lease_until=now() WHERE pass_id=$1 AND attempts=$2`, pass, attempt)
		if saveErr != nil {
			return saveErr
		}
		return e
	}
	_, e = app.DB.Exec(ctx, `UPDATE season_benefit_deliveries SET insider_delivered_at=now(),insider_active=$3,lease_until=now() WHERE pass_id=$1 AND attempts=$2`, pass, attempt, active)
	return e
}
