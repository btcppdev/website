package handlers

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/servicestripe"
	"github.com/google/uuid"
)

const paymentMethodsPath = "/dashboard/payment-methods"
const paymentMethodsNotice = "payment_methods_notice"

type paymentMethodsPage struct {
	InsiderPreferencesPage
	Methods                               *servicestripe.PaymentMethods
	CSRF, Request, Email, Notice, Problem string
	Path, BackURL, BackLabel              string
}

// Only fixed destinations may follow a hosted setup. Refresh the profile
// first so a customer can explicitly assign their new card to a renewal.
func (p *paymentMethodsPage) setOrigin(origin string) {
	p.Path = paymentMethodsPath
	switch origin {
	case "alerts":
		p.BackURL, p.BackLabel = "/services/alerts/manage", "Back to Alerts billing"
	case "insider":
		p.BackURL, p.BackLabel = "https://insider.btcpp.dev/account", "Back to Insider Edition"
	case "beta":
		p.BackURL, p.BackLabel = insiderAccountURL, "Back to Insider Edition"
	default:
		return
	}
	p.Path += "?from=" + origin
}

func parseCardAction(w http.ResponseWriter, r *http.Request, csrf string) (servicestripe.CardAction, bool) {
	var in servicestripe.CardAction
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil || len(r.PostForm["csrf"]) != 1 || !secureTokenEqual(csrf, r.PostForm.Get("csrf")) {
		http.Error(w, "Reload payment methods and try again.", 403)
		return in, false
	}
	f := r.PostForm
	in = servicestripe.CardAction{Action: f.Get("action"), Request: f.Get("request"), Card: f.Get("card"), Renewal: f.Get("renewal")}
	valid := false
	switch in.Action {
	case "add":
		valid = len(f["consent"]) == 1 && f.Get("consent") == "yes"
	case "remove":
		valid = len(f["card"]) == 1 && in.Card != "" && len(f["confirm"]) == 1 && f.Get("confirm") == "yes"
	case "assign":
		valid = len(f["card"]) == 1 && in.Card != "" && len(f["renewal"]) == 1 && in.Renewal != ""
	case "pay":
		valid = len(f["renewal"]) == 1 && in.Renewal != ""
	}
	if _, err := uuid.Parse(in.Request); err != nil || len(f["action"]) != 1 || len(f["request"]) != 1 || !valid {
		http.Error(w, "Check the payment option and try again.", 400)
		return in, false
	}
	return in, true
}

func DashboardPaymentMethods(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", 405)
		return
	}
	id := requirePersonIdentity(w, r, app)
	if id == nil {
		return
	}
	csrf, err := ensureAuthMethodsCSRF(app, r)
	if err != nil {
		http.Error(w, "Unable to prepare payment methods", 500)
		return
	}
	page := paymentMethodsPage{CSRF: csrf, Request: uuid.NewString(), Email: id.PrimaryEmail}
	page.setOrigin(r.URL.Query().Get("from"))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	status := http.StatusOK
	key := ""
	if app.Env != nil {
		key = app.Env.StripeKey
	}
	if !servicestripe.IsLiveKey(key) && !strings.HasPrefix(key, "sk_test_") && !strings.HasPrefix(key, "rk_test_") {
		err = servicestripe.ErrCheckout
	} else if r.Method == http.MethodPost {
		action, ok := parseCardAction(w, r, csrf)
		if !ok {
			return
		}
		var next string
		next, err = getters.ChangeAccountPaymentMethod(ctx, app, id.PersonID, action, strings.TrimRight(app.Env.GetURI(), "/")+page.Path)
		if err == nil {
			if next == "" {
				notice := "Renewal card updated."
				if action.Action == "remove" {
					notice = "Card removed."
				}
				app.Session.Put(r.Context(), paymentMethodsNotice, notice)
				next = page.Path
			}
			http.Redirect(w, r, next, http.StatusSeeOther)
			return
		}
	} else {
		page.Methods, err = getters.AccountPaymentMethods(ctx, app, id.PersonID)
		if err == nil {
			page.Notice = app.Session.PopString(r.Context(), paymentMethodsNotice)
		}
	}
	if err != nil {
		status = http.StatusServiceUnavailable
		page.Problem = "Payment methods are temporarily unavailable. Reload to check your cards before trying again."
		if errors.Is(err, getters.ErrStripeCustomerReview) {
			page.Problem = "We need to verify your billing profile. Please contact bitcoin++ support."
		} else if errors.Is(err, servicestripe.ErrCardChange) {
			status = http.StatusConflict
			page.Problem = "This option is no longer available. Reload to check your cards. A pending invoice or subscription change can prevent removal."
		}
	}
	projects, _ := getters.HasHackathonParticipantProjectsForPerson(app, id.PersonID)
	page.InsiderPreferencesPage = InsiderPreferencesPage{
		Speaker: id.Speaker, IsGlobalAdmin: id.IsGlobalAdmin(), HasHackathonProjects: projects,
		ShowSponsors:          hasManagedSponsorOrganization(app, id.PersonID, paymentMethodsPath),
		PendingOrgInviteCount: pendingOrganizationInviteCount(app, id.PersonID, paymentMethodsPath),
		Year:                  uint(time.Now().Year()),
	}
	var out bytes.Buffer
	if err := app.TemplateCache.ExecuteTemplate(&out, "dashboard_payment_methods.tmpl", page); err != nil {
		app.Err.Printf("payment methods render: %s", err)
		http.Error(w, "Unable to display payment methods", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(out.Bytes())
}
