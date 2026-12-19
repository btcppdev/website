package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/jackc/pgx/v5/pgxpool"
)

type tipMock struct {
	sync.Mutex
	charges   map[string]getters.InsiderTipCharge
	creates   int
	fail      bool
	reject    bool
	rate      string
	rateCalls int
}

func tipIntegrationApp(t *testing.T) (*config.AppContext, *tipMock, *mux.Router, getters.InsiderTipRequest) {
	t.Helper()
	dsn := os.Getenv("INSIDER_TIPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set INSIDER_TIPS_TEST_DATABASE_URL to a migrated disposable database")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	state := &tipMock{charges: map[string]getters.InsiderTipCharge{}}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		state.Lock()
		defer state.Unlock()
		if r.Header.Get("Authorization") != "opennode-test-key" {
			t.Error("missing OpenNode authorization")
		}
		if r.Method == "GET" && r.URL.Path == "/v1/rates" {
			state.rateCalls++
			rate := state.rate
			if rate == "" {
				rate = "100000"
			}
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"BTCUSD": map[string]any{"USD": json.Number(rate)}}})
			return
		}
		if r.Method == "POST" && r.URL.Path == "/v1/charges" {
			if state.reject {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body map[string]json.RawMessage
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				w.WriteHeader(400)
				return
			}
			if _, ok := body["currency"]; ok {
				t.Error("sats charge included a fiat currency")
			}
			var ttl int
			if json.Unmarshal(body["ttl"], &ttl) != nil || ttl != 20 {
				t.Error("tip invoice must request twenty minutes")
			}
			var amount int64
			var id, callback string
			json.Unmarshal(body["amount"], &amount)
			json.Unmarshal(body["order_id"], &id)
			json.Unmarshal(body["callback_url"], &callback)
			if !strings.HasSuffix(callback, "/callback/opennode-insider-tip/"+id) {
				t.Error("wrong callback")
			}
			state.creates++
			chargeID := uuid.NewString()
			state.charges[chargeID] = getters.InsiderTipCharge{ID: chargeID, OrderID: id, Status: "unpaid", Price: amount, Currency: "BTC"}
			if state.fail {
				http.Error(w, "ambiguous provider failure", 500)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": types.OpenNodePayment{ID: chargeID, OrderID: id, Amount: uint64(amount), LNInvoice: types.OpenNodeLightningInvoice{Invoice: "lnbc10u1testonlydonotpay000000000000000000000000", ExpiresAt: uint64(time.Now().Add(time.Duration(ttl) * time.Minute).Unix())}}})
			return
		}
		p, ok := state.charges[strings.TrimPrefix(r.URL.Path, "/v2/charge/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"data": p})
	}))
	t.Cleanup(provider.Close)
	app := &config.AppContext{DB: pool, Env: &types.EnvConfig{Host: "127.0.0.1", Port: "8117", InsiderServiceToken: "insider-test-key", OpenNode: types.OpenNodeConfig{Key: "opennode-test-key", Endpoint: provider.URL + "/v1"}}, Err: log.New(io.Discard, "", 0)}
	person := uuid.NewString()
	pub := uuid.NewString()
	if _, err = pool.Exec(context.Background(), `INSERT INTO people(id,name) VALUES($1,'Tip author')`, person); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM insider_tip_author_earnings WHERE tip_id IN(SELECT id FROM insider_article_tips WHERE publication_id=$1)`, pub)
		pool.Exec(context.Background(), `DELETE FROM insider_article_tip_events WHERE tip_id IN(SELECT id FROM insider_article_tips WHERE publication_id=$1)`, pub)
		pool.Exec(context.Background(), `DELETE FROM insider_article_tips WHERE publication_id=$1`, pub)
		pool.Exec(context.Background(), `DELETE FROM people WHERE id=$1`, person)
	})
	router := mux.NewRouter()
	registerInsiderTipRoutes(router, app)
	in := getters.InsiderTipRequest{PublicationID: pub, PublicationSlug: "tip-article", CanonicalURL: "https://beta.btcpp.dev/p/tip-article", Title: "Tip article", AmountSats: 2100, Authors: []getters.InsiderTipAuthor{{PersonID: person, Name: "Tip author"}}}
	return app, state, router, in
}
func callTip(router http.Handler, method, path, key string, body any) *httptest.ResponseRecorder {
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer insider-test-key")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}
func decodeTip(t *testing.T, w *httptest.ResponseRecorder) getters.InsiderTip {
	t.Helper()
	var tip getters.InsiderTip
	if err := json.Unmarshal(w.Body.Bytes(), &tip); err != nil {
		t.Fatal(err, w.Body.String())
	}
	return tip
}
func TestInsiderTipInvoiceQRReplayAndVerifiedSettlement(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	key := uuid.NewString()
	w := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	tip := decodeTip(t, w)
	if tip.Status != "unpaid" || tip.AmountSats != 2100 || tip.PaymentRequest == "" {
		t.Fatal(tip)
	}
	if tip.ExpiresAt == nil || time.Until(*tip.ExpiresAt) < 19*time.Minute || time.Until(*tip.ExpiresAt) > 20*time.Minute {
		t.Fatal("provider invoice expiry was not preserved")
	}
	replay := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if replay.Code != 200 || decodeTip(t, replay).ID != tip.ID {
		t.Fatal("replay did not reuse invoice", replay.Code, replay.Body.String())
	}
	w = callTip(router, "GET", "/api/internal/insider/tips/"+tip.ID+"/qr", "", nil)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatal("QR unavailable", w.Code)
	}
	if image, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil || image.Bounds().Dx() != 400 {
		t.Fatal("invalid QR image", err)
	}
	state.Lock()
	if state.creates != 1 {
		t.Error("duplicate charge")
	}
	var charge getters.InsiderTipCharge
	for _, p := range state.charges {
		charge = p
	}
	state.Unlock()
	callback := func(signature string) *httptest.ResponseRecorder {
		body := url.Values{"id": {charge.ID}, "hashed_order": {signature}, "status": {"paid"}, "price": {"1"}, "order_id": {"forged"}}
		r := httptest.NewRequest("POST", "/callback/opennode-insider-tip/"+tip.ID, strings.NewReader(body.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if callback("forged").Code != 401 {
		t.Fatal("accepted forged callback")
	}
	mac := hmac.New(sha256.New, []byte(app.Env.OpenNode.Key))
	mac.Write([]byte(charge.ID))
	sig := hex.EncodeToString(mac.Sum(nil))
	if callback(sig).Code != 204 {
		t.Fatal("callback failed")
	}
	stored, _ := getters.GetInsiderTip(context.Background(), app, tip.ID)
	if stored.Status != "unpaid" {
		t.Fatal("trusted unsigned webhook status")
	}
	state.Lock()
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	for i := 0; i < 2; i++ {
		if w = callback(sig); w.Code != 204 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w = callTip(router, "GET", "/api/internal/insider/tips/"+tip.ID, "", nil)
	if decodeTip(t, w).Status != "paid" {
		t.Fatal("settlement missing")
	}
	var events int
	var authors []byte
	if err := app.DB.QueryRow(context.Background(), `SELECT count(*) FROM insider_article_tip_events WHERE tip_id=$1 AND evidence->>'status'='paid'`, tip.ID).Scan(&events); err != nil || events != 1 {
		t.Fatal("duplicate paid event", events, err)
	}
	app.DB.QueryRow(context.Background(), `SELECT authors FROM insider_article_tips WHERE id=$1`, tip.ID).Scan(&authors)
	if !strings.Contains(string(authors), in.Authors[0].PersonID) {
		t.Fatal("author attribution missing")
	}
	if callTip(router, "GET", "/api/internal/insider/tips/"+tip.ID+"/qr", "", nil).Code != 409 {
		t.Fatal("paid QR still offered")
	}
	state.Lock()
	charge.Status = "unpaid"
	state.charges[charge.ID] = charge
	state.Unlock()
	callback(sig)
	stored, _ = getters.GetInsiderTip(context.Background(), app, tip.ID)
	if stored.Status != "paid" {
		t.Fatal("stale callback regressed settlement")
	}
}

func TestInsiderTipDefiniteProviderRejectionDoesNotStayPending(t *testing.T) {
	_, state, router, in := tipIntegrationApp(t)
	state.reject = true
	w := callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), in)
	if w.Code != http.StatusCreated || decodeTip(t, w).Status != "failed" {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestInsiderTipRejectsConflictAndMismatchedEvidence(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	key := uuid.NewString()
	w := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	tip := decodeTip(t, w)
	in.AmountSats++
	if callTip(router, "POST", "/api/internal/insider/tips", key, in).Code != 409 {
		t.Fatal("reused key changed amount")
	}
	state.Lock()
	var original getters.InsiderTipCharge
	for _, p := range state.charges {
		original = p
	}
	state.Unlock()
	for _, change := range []func(*getters.InsiderTipCharge){func(p *getters.InsiderTipCharge) { p.Price++ }, func(p *getters.InsiderTipCharge) { p.OrderID = uuid.NewString() }, func(p *getters.InsiderTipCharge) { p.Currency = "USD" }, func(p *getters.InsiderTipCharge) { missing := int64(1); p.Missing = &missing }} {
		charge := original
		charge.Status = "paid"
		change(&charge)
		state.Lock()
		state.charges[charge.ID] = charge
		state.Unlock()
		if err := getters.ReconcileInsiderTip(context.Background(), app, tip.ID, charge.ID); err == nil {
			t.Fatal("accepted mismatched payment")
		}
	}
	stored, _ := getters.GetInsiderTip(context.Background(), app, tip.ID)
	if stored.Status != "unpaid" {
		t.Fatal("mismatched evidence changed ledger")
	}
	_, err := app.DB.Exec(context.Background(), `UPDATE insider_article_tips SET expires_at=now()-interval '1 minute' WHERE id=$1`, tip.ID)
	if err != nil {
		t.Fatal(err)
	}
	if callTip(router, "GET", "/api/internal/insider/tips/"+tip.ID+"/qr", "", nil).Code != 409 {
		t.Fatal("expired QR was served")
	}
}
func TestInsiderTipConcurrentAndUncertainCreation(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	state.fail = true
	key := uuid.NewString()
	var wait sync.WaitGroup
	ids := make(chan string, 8)
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			w := callTip(router, "POST", "/api/internal/insider/tips", key, in)
			if w.Code != 202 {
				t.Errorf("uncertain response %d %s", w.Code, w.Body.String())
				return
			}
			ids <- decodeTip(t, w).ID
		}()
	}
	wait.Wait()
	close(ids)
	var id string
	for got := range ids {
		if id != "" && id != got {
			t.Fatal("concurrent request made another attempt")
		}
		id = got
	}
	state.Lock()
	if state.creates != 1 {
		t.Fatal("retried uncertain creation", state.creates)
	}
	var charge getters.InsiderTipCharge
	for _, p := range state.charges {
		charge = p
	}
	charge.LNInvoice = types.OpenNodeLightningInvoice{Invoice: "lnbc10u1recoveredtestinvoice", ExpiresAt: uint64(time.Now().Add(time.Minute).Unix())}
	state.charges[charge.ID] = charge
	state.Unlock()
	if err := getters.ReconcileInsiderTip(context.Background(), app, id, charge.ID); err != nil {
		t.Fatal(err)
	}
	recovered, _ := getters.GetInsiderTip(context.Background(), app, id)
	if recovered.Status != "unpaid" || recovered.PaymentRequest != charge.LNInvoice.Invoice || recovered.ExpiresAt == nil {
		t.Fatal("lost invoice was not recovered", recovered)
	}
	state.Lock()
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	// A provider callback can recover settlement even when charge creation's
	// response was lost before Insider ever received the invoice.
	if err := getters.ReconcileInsiderTip(context.Background(), app, id, charge.ID); err != nil {
		t.Fatal(err)
	}
	tip, _ := getters.GetInsiderTip(context.Background(), app, id)
	if tip.Status != "paid" {
		t.Fatal("lost response settlement not recovered")
	}
}
func TestInsiderTipAuthorizationAndValidation(t *testing.T) {
	app, _, router, in := tipIntegrationApp(t)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/api/internal/insider/tips", strings.NewReader(`{}`)))
	if w.Code != 401 {
		t.Fatal("missing service auth accepted")
	}
	for _, change := range []func(*getters.InsiderTipRequest){func(p *getters.InsiderTipRequest) { p.AmountSats = 20 }, func(p *getters.InsiderTipRequest) { p.CanonicalURL = "https://other.example/p/tip-article" }, func(p *getters.InsiderTipRequest) { p.Authors = nil }} {
		bad := in
		change(&bad)
		if callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), bad).Code != 400 {
			t.Fatal("invalid request accepted", fmt.Sprintf("%+v", bad))
		}
	}
	in.Authors[0].PersonID = uuid.NewString()
	if callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), in).Code != 422 {
		t.Fatal("unknown author accepted")
	}
	_ = app
}

func TestInsiderTipAuthorAccrualUsesFrozenGrossSplitOnce(t *testing.T) {
	app, state, router, in := tipIntegrationApp(t)
	second := uuid.NewString()
	if _, err := app.DB.Exec(context.Background(), `INSERT INTO people(id,name) VALUES($1,'Second writer')`, second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.DB.Exec(context.Background(), `DELETE FROM people WHERE id=$1`, second) })
	in.Authors = append(in.Authors, getters.InsiderTipAuthor{PersonID: second, Name: "Second writer"})
	in.AmountSats = 1000
	key := uuid.NewString()
	w := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	tip := decodeTip(t, w)
	if tip.AuthorPoolBPS != 2000 {
		t.Fatal("wrong default pool", tip)
	}
	state.Lock()
	var charge getters.InsiderTipCharge
	for _, p := range state.charges {
		charge = p
	}
	fee := int64(100)
	charge.Fee = &fee
	state.charges[charge.ID] = charge
	state.Unlock()
	pending, err := getters.GetInsiderTipEarnings(context.Background(), app, second)
	if err != nil || pending.BalanceSats != 0 {
		t.Fatal("unpaid invoice earned money", pending, err)
	}
	// Editing the policy while a QR is open does not alter this attempt.
	in.Allocation = &getters.InsiderTipAllocation{Basis: "gross", PolicyVersion: 8, PoolBPS: 4000, PoolSats: 400, Authors: []getters.InsiderTipAuthorAllocation{{PersonID: in.Authors[0].PersonID, Weight: 1, AmountSats: 200}, {PersonID: second, Weight: 1, AmountSats: 200}}}
	replay := callTip(router, "POST", "/api/internal/insider/tips", key, in)
	if replay.Code != 200 || decodeTip(t, replay).AuthorPoolBPS != 2000 {
		t.Fatal("replay changed promised rate", replay.Code, replay.Body.String())
	}
	state.Lock()
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	for range 3 {
		if err = getters.ReconcileInsiderTip(context.Background(), app, tip.ID, charge.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range in.Authors {
		earnings, err := getters.GetInsiderTipEarnings(context.Background(), app, a.PersonID)
		if err != nil || earnings.BalanceSats != 100 || earnings.AccruedSats != 100 || len(earnings.Entries) != 1 {
			t.Fatal("fee deduction or duplicate accrual", earnings, err)
		}
	}
	fresh := callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), in)
	if fresh.Code != 201 || decodeTip(t, fresh).AuthorPoolBPS != 4000 {
		t.Fatal("new invoice missed edited policy")
	}
	state.Lock()
	charge.Status = "refunded"
	state.charges[charge.ID] = charge
	state.Unlock()
	for range 2 {
		if err = getters.ReconcileInsiderTip(context.Background(), app, tip.ID, charge.ID); err != nil {
			t.Fatal(err)
		}
	}
	state.Lock()
	charge.Status = "paid"
	state.charges[charge.ID] = charge
	state.Unlock()
	if err = getters.ReconcileInsiderTip(context.Background(), app, tip.ID, charge.ID); err != nil {
		t.Fatal(err)
	}
	earnings, err := getters.GetInsiderTipEarnings(context.Background(), app, second)
	if err != nil || earnings.BalanceSats != 0 || earnings.AccruedSats != 100 || earnings.ReversedSats != 100 || len(earnings.Entries) != 2 {
		t.Fatal("reversal or stale-event replay changed earnings", earnings, err)
	}
	out := callTip(router, "GET", "/api/internal/insider/tip-earnings/"+second, "", nil)
	if out.Code != 200 || !strings.Contains(out.Body.String(), `"balance_sats":0`) {
		t.Fatal(out.Code, out.Body.String())
	}
	unauth := httptest.NewRecorder()
	router.ServeHTTP(unauth, httptest.NewRequest("GET", "/api/internal/insider/tip-earnings/"+second, nil))
	if unauth.Code != 401 {
		t.Fatal("earnings leaked")
	}
}

func TestInsiderTipRejectsInvalidAllocationBeforeCharging(t *testing.T) {
	_, state, router, in := tipIntegrationApp(t)
	in.AmountSats = 1000
	in.Allocation = &getters.InsiderTipAllocation{Basis: "gross", PoolBPS: 2000, PoolSats: 200, Authors: []getters.InsiderTipAuthorAllocation{{PersonID: in.Authors[0].PersonID, Weight: 1, AmountSats: 1000}}}
	w := callTip(router, "POST", "/api/internal/insider/tips", uuid.NewString(), in)
	if w.Code != 400 {
		t.Fatal("accepted over-allocation", w.Code)
	}
	state.Lock()
	defer state.Unlock()
	if state.creates != 0 {
		t.Fatal("charged with invalid split")
	}
}
