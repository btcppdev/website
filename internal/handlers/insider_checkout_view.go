package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/jackc/pgx/v5"
	"github.com/skip2/go-qrcode"
	"net/http"
	"strings"
	"time"
)

// Only Insider's server may read this view; the person comes from its session.
func ReadInsiderCheckout(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	if !validInsiderServiceAuthorization(r.Header.Get("Authorization"), app.Env.InsiderServiceToken) {
		writeInsiderServiceError(w, 401, "Authentication required.")
		return
	}
	person, request := r.URL.Query().Get("person_id"), mux.Vars(r)["request"]
	if _, err := uuid.Parse(person); err != nil || len(request) < 16 || len(request) > 128 {
		writeInsiderServiceError(w, 400, "Invalid checkout.")
		return
	}
	v, err := getters.GetInsiderCheckoutView(r.Context(), app, person, request)
	if errors.Is(err, pgx.ErrNoRows) {
		writeInsiderServiceError(w, 404, "Checkout not found.")
		return
	}
	if err != nil {
		writeInsiderServiceError(w, 503, "Checkout is temporarily unavailable.")
		return
	}
	result := struct {
		*getters.InsiderCheckoutView
		PaymentRequest string    `json:"payment_request,omitempty"`
		ExpiresAt      time.Time `json:"expires_at,omitempty"`
		AmountSats     int64     `json:"amount_sats,omitempty"`
		QRPNG          string    `json:"qr_png,omitempty"`
	}{InsiderCheckoutView: v}
	if v.Status == "pending" && v.Provider == "opennode" && v.Reference != "" {
		charge, err := getters.LookupOpenNodeServiceCharge(r.Context(), app, v.Reference)
		if err != nil || charge.AttemptID != v.AttemptID {
			writeInsiderServiceError(w, 503, "Checking your payment. Please try again.")
			return
		}
		switch charge.Status {
		case "paid":
			paid, err := getters.ReconcileOpenNodeServiceCharge(r.Context(), app, v.Reference)
			if err != nil || !paid {
				writeInsiderServiceError(w, 503, "Payment verification is pending.")
				return
			}
			v.Status = "paid"
		case "expired", "refunded":
			v.Status = charge.Status
		case "unpaid":
			invoice := strings.TrimSpace(charge.LightningInvoice.Payreq)
			expires := time.Unix(charge.LightningInvoice.ExpiresAt, 0)
			if !expires.After(time.Now()) {
				v.Status = "expired"
				break
			}
			if len(invoice) < 20 || len(invoice) > 8192 || !strings.HasPrefix(strings.ToLower(invoice), "lnbc") || strings.ContainsAny(invoice, " \t\r\n") || charge.PriceSatoshis <= 0 {
				writeInsiderServiceError(w, 503, "Lightning invoice is unavailable.")
				return
			}
			png, err := qrcode.Encode("LIGHTNING:"+strings.ToUpper(invoice), qrcode.Medium, 320)
			if err != nil {
				writeInsiderServiceError(w, 503, "Lightning invoice is unavailable.")
				return
			}
			result.PaymentRequest, result.ExpiresAt, result.AmountSats, result.QRPNG = invoice, expires, charge.PriceSatoshis, base64.StdEncoding.EncodeToString(png)
		default:
			v.Status = "confirming"
		}
	}
	if v.Status == "paid" && v.AttemptID != "" {
		// Expedite the normal durable fulfillment outbox. A failed delivery stays
		// queued; Insider continues waiting for its own verified access grant.
		_, _ = processServiceFulfillment(r.Context(), app, v.AttemptID, time.Now())
	}
	_ = json.NewEncoder(w).Encode(result)
}
