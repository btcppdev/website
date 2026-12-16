package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/auth"
	"btcpp-web/internal/paymenthealth"
	"btcpp-web/internal/types"

	"github.com/gorilla/mux"
)

func TestPaymentHealthRequiresScopeAndCurrentGlobalAdmin(t *testing.T) {
	person := &types.Speaker{ID: "admin", Roles: []string{"global-admin"}}
	scopes := []string{"payments:monitor:read"}
	calls := 0
	failed := false
	var loadedProduct string
	var loadedWindow time.Duration
	s := &server{now: time.Now, authenticateToken: func(raw string) (*auth.BearerGrant, error) {
		if raw != "test-token" {
			return nil, nil
		}
		return &auth.BearerGrant{PersonID: person.ID, Scopes: scopes}, nil
	}, loadPerson: func(string) (*types.Speaker, error) { return person, nil }, loadPaymentHealth: func(_ context.Context, now time.Time, window time.Duration, product string) (*paymenthealth.Report, error) {
		calls++
		loadedProduct, loadedWindow = product, window
		if failed {
			return nil, errors.New("private database details")
		}
		return &paymenthealth.Report{GeneratedAt: now}, nil
	}}
	root := mux.NewRouter()
	s.register(root.PathPrefix("/api/v1").Subrouter())
	request := func(token, query string, want int) {
		t.Helper()
		before := calls
		r := httptest.NewRequest("GET", "/api/v1/admin/payment-health"+query, nil)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		root.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d want %d: %s", w.Code, want, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("cacheable admin data")
		}
		if strings.Contains(w.Body.String(), "private database") {
			t.Fatal("leaked database error")
		}
		if want != 200 && want != 503 && calls != before {
			t.Fatal("unauthorized or invalid request loaded payment data")
		}
	}
	request("", "", 401)
	request("revoked", "", 401)
	request("test-token", "?window=24h", 200)
	if loadedProduct != "all" || loadedWindow != 24*time.Hour {
		t.Fatal("default product and requested window were not forwarded")
	}
	for _, roles := range [][]string{{"berlin26-admin"}, {"accts-admin"}, {}} {
		person.Roles = roles
		request("test-token", "", 403)
	}
	person.Roles = []string{"global-admin"}
	scopes = []string{"identity:self:read"}
	request("test-token", "", 403)
	scopes = []string{"payments:monitor:read"}
	request("test-token", "?window=forever", 400)
	request("test-token", "?window=1h&window=7d", 400)
	request("test-token", "?product=not-a-product", 400)
	request("test-token", "?product=shop&product=insider", 400)
	request("test-token", "?product=antarctica&window=1h", 200)
	if loadedProduct != "antarctica" || loadedWindow != time.Hour {
		t.Fatal("product and window filters were not forwarded")
	}
	failed = true
	request("test-token", "", 503)
}

func TestMonitoringScopeIsAvailable(t *testing.T) {
	if !types.ValidAPITokenScopes([]string{"payments:monitor:read"}) {
		t.Fatal("missing monitor scope")
	}
}
