package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/jackc/pgx/v5/pgxpool"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"
)

func TestInsiderCheckoutViewPostgres(t *testing.T) {
	dsn := os.Getenv("INSIDER_CHECKOUT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated disposable database")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	person, article, key, chargeID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err = pool.Exec(ctx, `INSERT INTO people(id,name) VALUES($1,'Checkout test reader')`, person); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO person_emails(person_id,email,is_primary,verified_at) VALUES($1,$2,true,now())`, person, "checkout-"+person+"@example.test"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	charge := getters.OpenNodeServiceCharge{ID: chargeID, Status: "unpaid", Currency: "USD", SourceFiatValue: json.Number("2.10"), PriceSatoshis: 2100}
	charge.LightningInvoice.Payreq = "lnbc21u1testonlydonotpay000000000000000000000000"
	charge.LightningInvoice.ExpiresAt = time.Now().Add(20 * time.Minute).Unix()
	lookups, deliveries := 0, 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != "GET" || r.URL.Path != "/v2/charge/"+chargeID || r.Header.Get("Authorization") != "test-opennode" {
			t.Error("unexpected provider request")
			w.WriteHeader(400)
			return
		}
		lookups++
		json.NewEncoder(w).Encode(map[string]any{"data": charge})
	}))
	defer provider.Close()
	fulfillment := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		deliveries++
		w.WriteHeader(204)
	}))
	defer fulfillment.Close()
	app := &config.AppContext{DB: pool, Env: &types.EnvConfig{InsiderServiceToken: "test-service", InsiderFulfillmentEndpoint: fulfillment.URL, InsiderFulfillmentToken: "test-fulfillment", InsiderMerchantName: "Test merchant", OpenNode: types.OpenNodeConfig{Key: "test-opennode", Endpoint: provider.URL + "/v1"}}, Err: log.New(io.Discard, "", 0), Infos: log.New(io.Discard, "", 0)}
	purchase, err := getters.CreateServicePurchase(app, person, key, getters.ServiceQuote{ProductCode: "insider.article", ResourceID: article, Provider: "opennode", Name: "Test article", Quantity: 1, UnitCents: 210, TotalCents: 210, ExpiresAt: time.Now().Add(45 * time.Minute), Fulfillment: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := getters.BeginServicePayment(app, person, purchase.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	charge.AttemptID = attempt.ID
	if err = getters.BindServicePayment(app, attempt.ID, "opennode", chargeID); err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	router.HandleFunc("/checkouts/{request}", func(w http.ResponseWriter, r *http.Request) { ReadInsiderCheckout(w, r, app) })
	call := func(buyer, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/checkouts/"+key+"?person_id="+buyer, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call(person, "wrong"); w.Code != 401 {
		t.Fatal("missing service auth", w.Code)
	}
	if w := call(uuid.NewString(), "test-service"); w.Code != 404 {
		t.Fatal("cross-buyer invoice exposed", w.Code, w.Body.String())
	}
	if lookups != 0 {
		t.Fatal("provider called before buyer authorization")
	}
	w := call(person, "test-service")
	var out struct {
		Status, QRPNG, PaymentRequest string
		ExpiresAt                     time.Time
		AmountSats                    int64
	}
	var data map[string]json.RawMessage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	json.Unmarshal(data["qr_png"], &out.QRPNG)
	json.Unmarshal(data["payment_request"], &out.PaymentRequest)
	if err := json.Unmarshal(data["expires_at"], &out.ExpiresAt); err != nil || out.ExpiresAt.Unix() != charge.LightningInvoice.ExpiresAt {
		t.Fatal("provider expiry was not preserved", err)
	}
	qr, err := base64.StdEncoding.DecodeString(out.QRPNG)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = png.Decode(bytes.NewReader(qr)); err != nil || out.PaymentRequest != charge.LightningInvoice.Payreq {
		t.Fatal("invalid inline invoice", err, w.Body.String())
	}
	mu.Lock()
	charge.LightningInvoice.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	mu.Unlock()
	w = call(person, "test-service")
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"status":"expired"`)) || bytes.Contains(w.Body.Bytes(), []byte(`"payment_request"`)) {
		t.Fatal("expired invoice remained payable", w.Code, w.Body.String())
	}
	mu.Lock()
	charge.Status = "paid"
	mu.Unlock()
	w = call(person, "test-service")
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"status":"paid"`)) {
		t.Fatal("paid invoice not reconciled", w.Code, w.Body.String())
	}
	w = call(person, "test-service")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var events int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM service_payment_events WHERE attempt_id=$1`, attempt.ID).Scan(&events); err != nil || events != 1 {
		t.Fatal("duplicate settlement", events, err)
	}
	mu.Lock()
	count := deliveries
	mu.Unlock()
	if count != 1 {
		t.Fatal("fulfillment was not delivered once", count)
	}
}
