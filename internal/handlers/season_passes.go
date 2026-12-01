package handlers

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"net/http"
	"net/url"
	"strings"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/seasonpass"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type SeasonUpgrade struct {
	Key, Name string
	Dollars   int64
}
type SeasonPassPage struct {
	CatalogID                                                                          int64
	Offers                                                                             []seasonpass.Offer
	Upgrades                                                                           []SeasonUpgrade
	Preview                                                                            bool
	SalesAvailable                                                                     bool
	SocialCardURL                                                                      string
	Destinations                                                                       []seasonPassDestination
	CheckoutEvent                                                                      *types.Conf
	CheckoutImage                                                                      string
	Recognitions                                                                       []getters.SeasonRecognition
	Plans                                                                              []seasonpass.Plan
	Plan                                                                               seasonpass.Plan
	Pass                                                                               *getters.SeasonPass
	Credits                                                                            []getters.SeasonTicketCredit
	Codes                                                                              []getters.SeasonFriendCode
	Events                                                                             []*types.Conf
	Transfers                                                                          []getters.TicketTransfer
	Transfer                                                                           *getters.TicketTransfer
	CSRF, RequestKey, Email, Error, Flash, Terms, Token, ShareURL, TicketRef, CreditID string
	Checkout, TransferPage, CanStripe, CanBitcoin                                      bool
	BitcoinCents, CardCents                                                            int64
	Year                                                                               uint
}

func registerSeasonPassRoutes(r *mux.Router, app *config.AppContext) {
	r.HandleFunc("/admin/season-passes", func(w http.ResponseWriter, r *http.Request) { AdminSeasonCatalog(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/admin/season-passes/preview", func(w http.ResponseWriter, r *http.Request) { AdminSeasonCatalogPreview(w, r, app) }).Methods("GET")
	r.HandleFunc("/{conf}/admin/season-passes", func(w http.ResponseWriter, r *http.Request) { AdminSeasonPasses(w, r, app) }).Methods("GET", "POST")
	for _, path := range []string{"/dashboard/passes/recordings", "/dashboard/passes/recordings/{recording}"} {
		r.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { SeasonRecordings(w, r, app) }).Methods("GET")
	}
	r.HandleFunc("/passes", func(w http.ResponseWriter, r *http.Request) { SeasonPassLanding(w, r, app) }).Methods("GET")
	r.HandleFunc("/passes/terms", func(w http.ResponseWriter, r *http.Request) { seasonPassTerms(w, r, app) }).Methods("GET")
	r.HandleFunc("/passes/checkout", func(w http.ResponseWriter, r *http.Request) { SeasonPassCheckout(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/dashboard/passes", func(w http.ResponseWriter, r *http.Request) { SeasonPassDashboard(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/dashboard/ticket-transfer", func(w http.ResponseWriter, r *http.Request) { TicketTransfer(w, r, app) }).Methods("GET", "POST")
	r.HandleFunc("/tickets/transfer/{token}", func(w http.ResponseWriter, r *http.Request) { TicketTransferAccept(w, r, app) }).Methods("GET", "POST")
}
func seasonIdentity(w http.ResponseWriter, r *http.Request, app *config.AppContext) *auth.Identity {
	id, e := auth.Resolve(r, app)
	if e != nil || id == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return nil
	}
	if id.PersonID == "" {
		http.Redirect(w, r, dashboardProfileURLWithFlash("", "", r.URL.RequestURI(), "Create your profile to use tickets."), 303)
		return nil
	}
	return id
}
func seasonCSRF(w http.ResponseWriter, r *http.Request, app *config.AppContext) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if r.ParseForm() != nil || len(r.PostForm["csrf"]) != 1 || !secureTokenEqual(app.Session.GetString(r.Context(), authMethodsCSRFKey), r.PostForm.Get("csrf")) {
		http.Error(w, "Reload this page and try again", 403)
		return false
	}
	return true
}
func renderSeasonPage(w http.ResponseWriter, app *config.AppContext, name string, p *SeasonPassPage) {
	p.Year = helpers.CurrentYear()
	if name == "season_passes.tmpl" || name == "season_pass_checkout.tmpl" {
		p.Destinations = seasonPassDestinations(app)
		if p.CheckoutImage == "" {
			p.CheckoutImage = p.Destinations[1].Image
		}
	}
	if e := app.TemplateCache.ExecuteTemplate(w, name, p); e != nil {
		app.Err.Printf("season pass render: %v", e)
		http.Error(w, "Unable to load this page", 500)
	}
}
func SeasonPassLanding(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	catalog, e := getters.LoadSeasonCatalog(app)
	if e != nil {
		http.Error(w, "Unable to load season passes", 503)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	p := &SeasonPassPage{Offers: catalog.Published.VisiblePlans(), SocialCardURL: siteSocialCardPath("passes", "", seasonPassSocialCard(app))}
	p.Recognitions, _ = getters.PublicSeasonRecognitions(app)
	if id, e := auth.Resolve(r, app); e == nil && id != nil && id.PersonID != "" {
		p.Pass, _ = getters.PersonSeasonPass(app, id.PersonID)
		w.Header().Set("Cache-Control", "private, no-store")
	}
	renderSeasonPage(w, app, "season_passes.tmpl", p)
}
func seasonPassTerms(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	renderSeasonPage(w, app, "season_pass_terms.tmpl", &SeasonPassPage{Terms: seasonpass.Terms})
}
func SeasonPassCheckout(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	p := &SeasonPassPage{Checkout: true, Email: id.PrimaryEmail, RequestKey: uuid.NewString(), Terms: seasonpass.Terms, CanStripe: app.Env.StripeKey != "", CanBitcoin: app.Env.OpenNode.Key != ""}
	var e error
	p.Pass, e = getters.PersonSeasonPass(app, id.PersonID)
	if e != nil {
		http.Error(w, "Unable to load your pass", 500)
		return
	}
	tier := r.URL.Query().Get("tier")
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		tier = r.PostForm.Get("tier")
		p.RequestKey = r.PostForm.Get("request_key")
	}
	catalog, e := getters.LoadSeasonCatalog(app)
	if e != nil {
		http.Error(w, "Unable to load season passes", 503)
		return
	}
	p.CatalogID = catalog.PublishedID
	if r.Method == "POST" && r.PostForm.Get("catalog_id") != fmt.Sprint(catalog.PublishedID) {
		http.Error(w, "Season-pass options changed. Reload checkout before paying.", 409)
		return
	}
	p.Plan, e = catalog.Published.Available(tier)
	if e != nil {
		http.Redirect(w, r, "/passes", 303)
		return
	}
	var from *seasonpass.Plan
	if p.Pass != nil {
		from = &p.Pass.Plan
	}
	p.BitcoinCents, e = seasonpass.UpgradePrice(from, p.Plan, "opennode")
	if e != nil {
		http.Redirect(w, r, "/dashboard/passes", 303)
		return
	}
	p.CardCents, _ = seasonpass.UpgradePrice(from, p.Plan, "stripe")
	for _, offer := range catalog.Published.VisiblePlans() {
		if _, err := seasonpass.UpgradePrice(from, offer.Plan, "opennode"); !offer.Paused && err == nil {
			p.Offers = append(p.Offers, offer)
		}
	}
	// Event artwork is only a presentation hint. It never changes the pass price
	// or books an event ticket; redemption happens after payment.
	eventTag := r.URL.Query().Get("event")
	if r.Method == "POST" {
		eventTag = r.PostForm.Get("event")
	}
	if eventTag != "" {
		if conf, err := getters.GetConfByTag(app, eventTag); err == nil && conf != nil && conf.IsPublished() && conf.StartDate.Year() == seasonpass.Year && conf.Tag != "antarctica" {
			p.CheckoutEvent = conf
			p.CheckoutImage = conferenceArtwork(conf, "leading")
		}
	}
	p.CSRF, e = ensureAuthMethodsCSRF(app, r)
	if e != nil {
		http.Error(w, "Unable to prepare checkout", 500)
		return
	}
	if r.Method == "POST" {
		provider := r.PostForm.Get("provider")
		if r.PostForm.Get("terms") != "accepted" {
			p.Error = "Accept the season-pass terms to continue."
		} else if (provider == "stripe" && !p.CanStripe) || (provider == "opennode" && !p.CanBitcoin) || (provider != "stripe" && provider != "opennode") {
			p.Error = "This payment method is not available."
		} else {
			purchase, err := getters.CreateSeasonPassPurchase(app, id.PersonID, p.RequestKey, tier, provider, seasonpass.TermsVersion)
			if err == nil {
				http.Redirect(w, r, "/services/orders/"+url.PathEscape(purchase.PublicID), 303)
				return
			}
			app.Err.Printf("season pass checkout: %v", err)
			p.Error = "Unable to start checkout. Check purchases & billing for a pending order before trying again."
		}
	}
	renderSeasonPage(w, app, "season_pass_checkout.tmpl", p)
}
func seasonPassStripeCheckout(ctx context.Context, app *config.AppContext, buyer string, order *getters.ServiceOrderView) (string, error) {
	if order.Quote.ProductCode != seasonpass.ProductCode || order.Quote.Provider != "stripe" || app.Env.StripeKey == "" {
		return "", getters.ErrServicePayment
	}
	return oneTimeServiceStripeCheckout(ctx, app, buyer, order)
}
func SeasonPassDashboard(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	p := &SeasonPassPage{Plans: seasonpass.Plans(), Email: id.PrimaryEmail, Flash: r.URL.Query().Get("flash")}
	var e error
	p.CSRF, e = ensureAuthMethodsCSRF(app, r)
	if e != nil {
		http.Error(w, "Unable to load your tickets", 500)
		return
	}
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		var ref string
		switch r.PostForm.Get("action") {
		case "redeem":
			ref, e = getters.RedeemSeasonTicket(app, id.PersonID, r.PostForm.Get("credit"), r.PostForm.Get("event"))
		case "guest":
			ref, e = getters.RedeemSeasonGuest(app, id.PersonID, r.PostForm.Get("event"))
		case "code":
			_, e = getters.CreateSeasonFriendCode(app, id.PersonID)
		case "cancel-transfer":
			e = getters.CancelTicketTransfer(app, id.PersonID, r.PostForm.Get("transfer"))
		case "recognition":
			name := strings.TrimSpace(r.PostForm.Get("name"))
			if len([]rune(name)) > 120 {
				e = fmt.Errorf("use 120 characters or fewer")
			} else {
				_, e = app.DB.Exec(r.Context(), `UPDATE season_passes SET recognition_name=$2,recognition_public=$3 WHERE person_id=$1 AND (plan_snapshot->>'Recognition')::boolean AND revoked_at IS NULL`, id.PersonID, name, r.PostForm.Get("publish") == "yes")
			}
		default:
			e = fmt.Errorf("choose an available action")
		}
		if e == nil {
			dest := "/dashboard/passes?flash=" + url.QueryEscape("Saved.")
			if ref != "" {
				dest = "/ticket/" + url.PathEscape(ref) + "/details"
			}
			http.Redirect(w, r, dest, 303)
			return
		}
		app.Err.Printf("season pass action: %v", e)
		p.Error = seasonActionError(e)
	}
	p.Pass, e = getters.PersonSeasonPass(app, id.PersonID)
	if e == nil {
		catalog, err := getters.LoadSeasonCatalog(app)
		if err != nil {
			e = err
		} else {
			p.SalesAvailable = catalog.Published.HasSales()
			if p.Pass != nil {
				for _, o := range catalog.Published.Offers {
					if plan, err := catalog.Published.Available(o.Key); err == nil {
						if price, err := seasonpass.UpgradePrice(&p.Pass.Plan, plan, "opennode"); err == nil {
							p.Upgrades = append(p.Upgrades, SeasonUpgrade{plan.Key, plan.Name, price / 100})
						}
					}
				}
			}
		}
	}
	if e == nil {
		p.Credits, e = getters.PersonSeasonTickets(app, id.PersonID)
	}
	if e == nil {
		p.Events, e = getters.SeasonEligibleEvents(app)
	}
	if e == nil {
		p.Codes, e = getters.SeasonFriendCodes(app, id.PersonID)
	}
	if e == nil {
		p.Transfers, e = getters.PendingTicketTransfers(app, id.PersonID)
	}
	if e != nil {
		http.Error(w, "Unable to load your season pass", 500)
		app.Err.Printf("season dashboard: %v", e)
		return
	}
	renderSeasonPage(w, app, "season_pass_dashboard.tmpl", p)
}
func TicketTransfer(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	p := &SeasonPassPage{TransferPage: true, TicketRef: r.URL.Query().Get("ticket"), CreditID: r.URL.Query().Get("credit")}
	var csrfErr error
	p.CSRF, csrfErr = ensureAuthMethodsCSRF(app, r)
	if csrfErr != nil {
		http.Error(w, "Unable to prepare this form", 500)
		return
	}
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		p.Email = r.PostForm.Get("email")
		p.TicketRef = r.PostForm.Get("ticket")
		p.CreditID = r.PostForm.Get("credit")
		token, e := getters.CreateTicketTransfer(app, id.PersonID, p.TicketRef, p.CreditID, p.Email)
		if e != nil {
			p.Error = "Unable to transfer this ticket. Check the recipient email and that the ticket has not been used."
			app.Err.Printf("create ticket transfer: %v", e)
		} else {
			p.ShareURL = strings.TrimRight(app.Env.GetURI(), "/") + "/tickets/transfer/" + token
		}
	}
	renderSeasonPage(w, app, "ticket_transfer.tmpl", p)
}
func TicketTransferAccept(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	p := &SeasonPassPage{Token: mux.Vars(r)["token"]}
	var csrfErr error
	p.CSRF, csrfErr = ensureAuthMethodsCSRF(app, r)
	if csrfErr != nil {
		http.Error(w, "Unable to prepare this form", 500)
		return
	}
	var e error
	p.Transfer, e = getters.TransferForRecipient(app, id.PersonID, p.Token)
	if e != nil {
		http.Error(w, "This transfer is unavailable. Sign in with the recipient email, or ask the sender for a new link.", 404)
		return
	}
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		ref, err := getters.AcceptTicketTransfer(app, id.PersonID, p.Token)
		if err != nil {
			p.Error = "This ticket could not be transferred. Ask the sender to check its status."
		} else {
			dest := "/dashboard/passes"
			if ref != "" {
				dest = "/ticket/" + url.PathEscape(ref) + "/details"
			}
			http.Redirect(w, r, dest, 303)
			return
		}
	}
	renderSeasonPage(w, app, "ticket_transfer.tmpl", p)
}

func (p *SeasonPassPage) BitcoinPrice() string {
	return fmt.Sprintf("$%d.%02d", p.BitcoinCents/100, p.BitcoinCents%100)
}
func (p *SeasonPassPage) CardPrice() string {
	return fmt.Sprintf("$%d.%02d", p.CardCents/100, p.CardCents%100)
}

// Business errors explain how to proceed; database details stay in server logs.
func seasonActionError(err error) string {
	var databaseError *pgconn.PgError
	if errors.As(err, &databaseError) {
		return "Unable to complete this action. Please reload and try again."
	}
	return err.Error()
}
