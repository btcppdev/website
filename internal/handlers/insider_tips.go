package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/jackc/pgx/v5"
	"github.com/skip2/go-qrcode"
)

func registerInsiderTipRoutes(r *mux.Router, app *config.AppContext) {
	r.HandleFunc("/api/internal/insider/tip-totals", func(w http.ResponseWriter, r *http.Request) {
		if !insiderTipAuthorized(w, r, app) {
			return
		}
		ids := r.URL.Query()["publication_id"]
		if len(ids) == 0 || len(ids) > 50 {
			writeInsiderServiceError(w, 400, "Request between one and fifty articles.")
			return
		}
		seen := make(map[string]bool)
		unique := make([]string, 0, len(ids))
		for _, id := range ids {
			if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
				writeInsiderServiceError(w, 400, "Invalid publication ID.")
				return
			}
			if !seen[id] {
				unique = append(unique, id)
				seen[id] = true
			}
		}
		totals, err := getters.GetInsiderTipTotals(r.Context(), app, unique)
		if err != nil {
			writeInsiderServiceError(w, 503, "Tip totals are temporarily unavailable.")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"totals": totals})
	}).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/tip-earnings/{person}", func(w http.ResponseWriter, r *http.Request) {
		if !insiderTipAuthorized(w, r, app) {
			return
		}
		id := mux.Vars(r)["person"]
		if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
			writeInsiderServiceError(w, 400, "Invalid author ID.")
			return
		}
		result, err := getters.GetInsiderTipEarnings(r.Context(), app, id)
		if err != nil {
			writeInsiderServiceError(w, 503, "Earnings are temporarily unavailable.")
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/tips", func(w http.ResponseWriter, r *http.Request) { createInsiderTip(w, r, app) }).Methods(http.MethodPost)
	r.HandleFunc("/api/internal/insider/tips/{tip}", func(w http.ResponseWriter, r *http.Request) { readInsiderTip(w, r, app, false) }).Methods(http.MethodGet)
	r.HandleFunc("/api/internal/insider/tips/{tip}/qr", func(w http.ResponseWriter, r *http.Request) { readInsiderTip(w, r, app, true) }).Methods(http.MethodGet)
	r.HandleFunc("/callback/opennode-insider-tip/{tip}", func(w http.ResponseWriter, r *http.Request) { insiderTipCallback(w, r, app) }).Methods(http.MethodPost)
}
func insiderTipAuthorized(w http.ResponseWriter, r *http.Request, app *config.AppContext) bool {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	if app == nil || app.Env == nil || !validInsiderServiceAuthorization(r.Header.Get("Authorization"), app.Env.InsiderServiceToken) {
		writeInsiderServiceError(w, 401, "A valid Insider service token is required.")
		return false
	}
	if app.DB == nil || app.Env.OpenNode.Key == "" {
		writeInsiderServiceError(w, 503, "Lightning payments are unavailable.")
		return false
	}
	return true
}
func createInsiderTip(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	if !insiderTipAuthorized(w, r, app) {
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeInsiderServiceError(w, 415, "Expected JSON.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	var in getters.InsiderTipRequest
	if err = d.Decode(&in); err != nil {
		writeInsiderServiceError(w, 400, "Invalid tip request.")
		return
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		writeInsiderServiceError(w, 400, "Invalid tip request.")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if err = getters.ValidateInsiderTip(in, key, app.Env.Prod); err != nil {
		writeInsiderServiceError(w, 400, err.Error())
		return
	}
	// Finish binding the invoice even if the reader closes their page mid-request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Second)
	defer cancel()
	tip, created, err := getters.BeginInsiderTip(ctx, app, in, key)
	if err != nil {
		status := http.StatusUnprocessableEntity
		if errors.Is(err, getters.ErrInsiderTipConflict) {
			status = http.StatusConflict
		}
		writeInsiderServiceError(w, status, "This tip attempt could not be prepared. Keep the same request ID when retrying.")
		return
	}
	if created {
		if err = getters.CreateInsiderTipCharge(ctx, app, tip); err != nil {
			app.Err.Printf("Insider tip creation requires reconciliation tip=%s: %v", tip.ID, err)
		}
	}
	tip, err = getters.GetInsiderTip(ctx, app, tip.ID)
	if err != nil {
		writeInsiderServiceError(w, 503, "Tip status is temporarily unavailable.")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	if tip.Status == "creating" {
		status = http.StatusAccepted
	}
	if tip.Status == "refunded" {
		tip.Status = "failed"
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(tip)
}

func readInsiderTip(w http.ResponseWriter, r *http.Request, app *config.AppContext, qr bool) {
	if !insiderTipAuthorized(w, r, app) {
		return
	}
	id := mux.Vars(r)["tip"]
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		writeInsiderServiceError(w, 404, "Tip not found.")
		return
	}
	tip, err := getters.GetInsiderTip(r.Context(), app, id)
	if errors.Is(err, pgx.ErrNoRows) {
		writeInsiderServiceError(w, 404, "Tip not found.")
		return
	}
	if err != nil {
		writeInsiderServiceError(w, 503, "Tip status is unavailable.")
		return
	}
	if !qr && tip.ChargeID != "" && tip.Status != "paid" && tip.Status != "refunded" {
		if err = getters.ReconcileInsiderTip(r.Context(), app, id, tip.ChargeID); err != nil {
			writeInsiderServiceError(w, 503, "Payment verification is temporarily unavailable.")
			return
		}
		tip, err = getters.GetInsiderTip(r.Context(), app, id)
		if err != nil {
			writeInsiderServiceError(w, 503, "Tip status is unavailable.")
			return
		}
	}
	if !qr && tip.FundingAmountCents != nil && (tip.Status == "paid" || tip.Status == "refunded") {
		if err := deliverInsiderTipFunding(r.Context(), app, id); err != nil {
			app.Err.Printf("Insider tip funding delivery tip=%s: %v", id, err)
		}
		if refreshed, err := getters.GetInsiderTip(r.Context(), app, id); err == nil {
			tip = refreshed
		}
	}
	if qr {
		if tip.Status != "unpaid" || tip.PaymentRequest == "" || tip.ExpiresAt == nil || !time.Now().Before(*tip.ExpiresAt) {
			writeInsiderServiceError(w, 409, "This invoice is no longer payable.")
			return
		}
		png, err := qrcode.Encode("LIGHTNING:"+strings.ToUpper(tip.PaymentRequest), qrcode.Medium, 400)
		if err != nil {
			writeInsiderServiceError(w, 500, "QR code unavailable.")
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
		return
	}
	if tip.Status == "refunded" {
		tip.Status = "failed"
	}
	_ = json.NewEncoder(w).Encode(tip)
}

func insiderTipCallback(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "no-store")
	if app == nil || app.Env == nil || app.Env.OpenNode.Key == "" || app.DB == nil {
		http.Error(w, "Payment service unavailable", 503)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" {
		http.Error(w, "Expected form payload", 415)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err = r.ParseForm(); err != nil {
		http.Error(w, "Invalid callback", 400)
		return
	}
	id := mux.Vars(r)["tip"]
	chargeIDs, signatures := r.PostForm["id"], r.PostForm["hashed_order"]
	if _, err = uuid.Parse(id); err != nil || len(chargeIDs) != 1 || len(signatures) != 1 || !validHash(app.Env.OpenNode.Key, chargeIDs[0], signatures[0]) {
		http.Error(w, "Invalid signature", 401)
		return
	}
	// The signature covers only the charge ID. Fetch status, amount and order
	// independently; never trust a webhook's claimed paid status.
	if err = getters.ReconcileInsiderTip(r.Context(), app, id, chargeIDs[0]); err != nil {
		http.Error(w, "Payment verification pending", 503)
		return
	}
	if err := deliverInsiderTipFunding(r.Context(), app, id); err != nil {
		app.Err.Printf("Insider tip funding delivery tip=%s: %v", id, err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func StartInsiderTipReconciliation(app *config.AppContext) {
	if app == nil || app.Env == nil || !app.Env.Prod || app.Env.OpenNode.Key == "" || app.DB == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			err := getters.ReconcileDueInsiderTips(ctx, app)
			err = errors.Join(err, deliverInsiderTipFunding(ctx, app, ""))
			cancel()
			if err != nil {
				app.Err.Printf("Insider tip reconciliation: %v", err)
			}
		}
	}()
}
