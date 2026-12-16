package api

import (
	"net/http"

	"btcpp-web/internal/paymenthealth"
)

func (s *server) paymentHealth(w http.ResponseWriter, r *http.Request) {
	principal, r := s.requireScope(w, r, "payments:monitor:read")
	if principal == nil {
		return
	}
	// Operational monitoring is global-admin only. This does not grant accounting APIs.
	if principal.Identity == nil || !principal.Identity.IsGlobalAdmin() {
		s.writeError(w, r, http.StatusForbidden, "forbidden", "Global administrator access is required for payment monitoring.")
		return
	}
	values := r.URL.Query()["window"]
	if len(values) > 1 {
		s.writeError(w, r, http.StatusBadRequest, "invalid_window", "Choose one monitoring window: 1h, 24h, or 7d.")
		return
	}
	window, ok := paymenthealth.Window(r.URL.Query().Get("window"))
	if !ok {
		s.writeError(w, r, http.StatusBadRequest, "invalid_window", "Choose a monitoring window: 1h, 24h, or 7d.")
		return
	}
	product, validProduct := paymenthealth.Product(r.URL.Query().Get("product"))
	if !validProduct || len(r.URL.Query()["product"]) > 1 {
		s.writeError(w, r, http.StatusBadRequest, "invalid_product", "Choose one supported payment product, or all.")
		return
	}
	if s.loadPaymentHealth == nil {
		s.writeError(w, r, http.StatusServiceUnavailable, "monitoring_unavailable", "Payment monitoring is unavailable.")
		return
	}
	report, err := s.loadPaymentHealth(r.Context(), s.now(), window, product)
	if err != nil || report == nil {
		s.writeError(w, r, http.StatusServiceUnavailable, "monitoring_unavailable", "Payment data could not be checked. Try again shortly.")
		return
	}
	s.writePrivate(w, r, http.StatusOK, report)
}
