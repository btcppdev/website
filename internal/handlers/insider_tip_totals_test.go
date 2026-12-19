package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"testing"

	"btcpp-web/external/getters"
	"github.com/google/uuid"
)

func TestInsiderTipTotalsCountHistoricalPaidLedgerOnly(t *testing.T) {
	app, provider, router, in := tipIntegrationApp(t)
	ctx := context.Background()
	for _, row := range []struct {
		status string
		amount int64
	}{
		{"paid", 1000}, {"paid", 2100}, {"unpaid", 9000}, {"creating", 9000},
		{"expired", 9000}, {"failed", 9000}, {"refunded", 9000},
	} {
		_, err := app.DB.Exec(ctx, `INSERT INTO insider_article_tips
			(request_key_hash,request_digest,publication_id,publication_slug,canonical_url,title,authors,amount_sats,status,created_at)
			VALUES($1,$1,$2,$3,$4,$5,'[]',$6,$7,now()-interval '90 days')`, uuid.NewString(), in.PublicationID, in.PublicationSlug, in.CanonicalURL, in.Title, row.amount, row.status)
		if err != nil {
			t.Fatal(err)
		}
	}
	unknown := uuid.NewString()
	query := url.Values{"publication_id": {in.PublicationID, in.PublicationID, unknown}}
	read := func(wantAmount, wantCount int64) {
		t.Helper()
		w := callTip(router, "GET", "/api/internal/insider/tip-totals?"+query.Encode(), "", nil)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var response struct {
			Totals map[string]getters.InsiderTipTotal `json:"totals"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Totals) != 2 || response.Totals[in.PublicationID] != (getters.InsiderTipTotal{AmountSats: wantAmount, TipCount: wantCount}) {
			t.Fatalf("incorrect totals: %s", w.Body.String())
		}
		if total, ok := response.Totals[unknown]; !ok || total != (getters.InsiderTipTotal{}) {
			t.Fatal("missing explicit zero for untipped article")
		}
	}
	read(3100, 2)
	if _, err := app.DB.Exec(ctx, `UPDATE insider_article_tips SET status='refunded' WHERE publication_id=$1 AND status='paid' AND amount_sats=1000`, in.PublicationID); err != nil {
		t.Fatal(err)
	}
	read(2100, 1)
	provider.Lock()
	defer provider.Unlock()
	if provider.creates != 0 {
		t.Fatal("reading totals created an invoice")
	}
}

func TestInsiderTipTotalsRequireServiceAuthorizationAndBoundedIDs(t *testing.T) {
	_, _, router, in := tipIntegrationApp(t)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/api/internal/insider/tip-totals?publication_id="+in.PublicationID, nil))
	if w.Code != 401 {
		t.Fatal("unauthenticated totals", w.Code)
	}
	tooMany := url.Values{}
	for range 51 {
		tooMany.Add("publication_id", in.PublicationID)
	}
	for _, query := range []string{"", "publication_id=invalid", tooMany.Encode()} {
		w = callTip(router, "GET", "/api/internal/insider/tip-totals?"+query, "", nil)
		if w.Code != 400 {
			t.Fatal("invalid input accepted", w.Code, w.Body.String())
		}
	}
}
