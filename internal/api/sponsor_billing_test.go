package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"btcpp-web/internal/types"
)

func TestSponsorDirectoryRequiresScopeAndCurrentAccountsRole(t *testing.T) {
	for _, tc := range []struct {
		role, scope string
		want        int
	}{
		{"accts-admin", "profile:self:read", 403},
		{"global-sponsors", "sponsorships:billing:write", 403},
		{"global-admin", "sponsorships:billing:write", 403},
		{"accts-admin", "sponsorships:billing:write", 503}, // authorized, no database in this fixture
	} {
		person := &types.Speaker{ID: "person", Roles: []string{tc.role}}
		token := &types.PersonAPIToken{PersonID: person.ID, Scopes: []string{tc.scope}}
		router := protectedTestRouter(token, person, nil)
		request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/sponsor-billing", nil)
		request.Header.Set("Authorization", "Bearer test-secret")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.role, tc.scope, response.Code, tc.want)
		}
	}
}
