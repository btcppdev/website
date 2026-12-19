package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"github.com/google/uuid"
)

func TestInsiderTipFundingDurableDeliveryAndReversal(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	ctx := context.Background()
	var mu sync.Mutex
	var events []insiderSettlementEvent
	accept := false
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var event insiderSettlementEvent
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
		}
		if r.Header.Get("Authorization") != "Bearer funding-test-token" || r.Header.Get("Idempotency-Key") != event.EventID {
			t.Error("missing fulfillment authentication/idempotency")
		}
		events = append(events, event)
		if !accept {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}))
	defer receiver.Close()
	app.Env.InsiderFulfillmentEndpoint, app.Env.InsiderFulfillmentToken = receiver.URL, "funding-test-token"
	in.Funding = true
	key := uuid.NewString()
	w := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	tip := decodeTip(t, w)
	if tip.FundingAmountCents == nil || *tip.FundingAmountCents != 210 || tip.FundingStatus != "pending" {
		t.Fatalf("missing frozen quote: %+v", tip)
	}
	if err := deliverInsiderTipFunding(ctx, app, tip.ID); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatal("unpaid invoice contributed")
	}
	state.Lock()
	state.rate = "200000"
	state.Unlock()
	in.ContributorID = in.Authors[0].PersonID // Logging in must not replace the original invoice/identity.
	w = callTip(router, "POST", "/api/internal/insider/tips", key, in)
	replay := decodeTip(t, w)
	if w.Code != 200 || replay.ID != tip.ID || replay.FundingAmountCents == nil || *replay.FundingAmountCents != 210 {
		t.Fatal("retry changed quote", w.Code, w.Body.String())
	}
	state.Lock()
	if state.creates != 1 || state.rateCalls != 1 {
		t.Error("retry created or requoted invoice")
	}
	var charge getters.InsiderTipCharge
	for _, c := range state.charges {
		charge = c
	}
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	for i := 0; i < 2; i++ {
		if err := getters.ReconcileInsiderTip(ctx, app, tip.ID, charge.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Delivery happens from the worker, without any reader polling.
	if err := deliverInsiderTipFunding(ctx, app, ""); err == nil {
		t.Fatal("receiver failure not reported")
	}
	if len(events) != 1 || events[0].AmountCents != 210 || events[0].SettledSats != 2100 || events[0].PersonID != "" || events[0].ProductCode != "insider.article.tip" {
		t.Fatalf("wrong funding event: %+v", events)
	}
	var earnings int64
	if err := app.DB.QueryRow(ctx, `SELECT coalesce(sum(amount_sats),0) FROM insider_tip_author_earnings WHERE tip_id=$1`, tip.ID).Scan(&earnings); err != nil || earnings != 420 {
		t.Fatal("author share changed", earnings, err)
	}
	// A refund can arrive during a delivery outage. Settlement still precedes reversal.
	state.Lock()
	charge.Status = "refunded"
	state.charges[charge.ID] = charge
	state.Unlock()
	if err := getters.ReconcileInsiderTip(ctx, app, tip.ID, charge.ID); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	accept = true
	mu.Unlock()
	if _, err := app.DB.Exec(ctx, `UPDATE insider_tip_funding SET next_attempt_at=now() WHERE tip_id=$1`, tip.ID); err != nil {
		t.Fatal(err)
	}
	if err := deliverInsiderTipFunding(ctx, app, ""); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[1].EventID != events[0].EventID || !events[1].OccurredAt.Equal(events[0].OccurredAt) || events[2].EventKind != "reversed" || events[2].ReversesEventID != events[1].EventID || events[2].AmountCents != 210 {
		t.Fatalf("wrong retry/reversal ordering: %+v", events)
	}
	if err := deliverInsiderTipFunding(ctx, app, ""); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatal("delivered already acknowledged event again")
	}
	if err := app.DB.QueryRow(ctx, `SELECT coalesce(sum(amount_sats),0) FROM insider_tip_author_earnings WHERE tip_id=$1`, tip.ID).Scan(&earnings); err != nil || earnings != 0 {
		t.Fatal("refund did not reverse author share", earnings, err)
	}
	stored, err := getters.GetInsiderTip(ctx, app, tip.ID)
	if err != nil || stored.FundingStatus != "applied" {
		t.Fatal("missing durable acknowledgment", err)
	}
}

func TestInsiderTipFundingLeasePreventsConcurrentClaims(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	app.Env.InsiderFulfillmentEndpoint, app.Env.InsiderFulfillmentToken = "https://unused.example.test", "test"
	in.Funding = true
	w := callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), in)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	tip := decodeTip(t, w)
	state.Lock()
	var charge getters.InsiderTipCharge
	for _, c := range state.charges {
		charge = c
	}
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	ctx := context.Background()
	if err := getters.ReconcileInsiderTip(ctx, app, tip.ID, charge.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first, err := getters.ClaimInsiderTipFunding(ctx, app, tip.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = getters.ClaimInsiderTipFunding(ctx, app, tip.ID, now); err == nil {
		t.Fatal("two workers claimed same invoice")
	}
	second, err := getters.ClaimInsiderTipFunding(ctx, app, tip.ID, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err = getters.FinishInsiderTipFunding(ctx, app, first, true, now); err != nil {
		t.Fatal(err)
	}
	var accepted bool
	if err = app.DB.QueryRow(ctx, `SELECT settlement_accepted_at IS NOT NULL FROM insider_tip_funding WHERE tip_id=$1`, tip.ID).Scan(&accepted); err != nil || accepted {
		t.Fatal("stale worker acknowledged newer lease", err)
	}
	if err = getters.FinishInsiderTipFunding(ctx, app, second, true, now); err != nil {
		t.Fatal(err)
	}
}
