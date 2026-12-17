package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type insiderBenefitEvent struct {
	Name string `json:"name"`
	Date string `json:"date"`
	Path string `json:"path"`
}
type insiderBenefitResponse struct {
	*getters.InsiderTicketBenefit
	Events []insiderBenefitEvent `json:"events,omitempty"`
}

func ReadInsiderTicketBenefit(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !validInsiderServiceAuthorization(r.Header.Get("Authorization"), app.Env.InsiderServiceToken) {
		writeInsiderServiceError(w, 401, "A valid Insider service token is required.")
		return
	}
	var in struct {
		PersonID string `json:"person_id"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil {
		writeInsiderServiceError(w, 400, "Invalid member.")
		return
	}
	if _, err := uuid.Parse(in.PersonID); err != nil {
		writeInsiderServiceError(w, 400, "Invalid member.")
		return
	}
	if d.Decode(&struct{}{}) != io.EOF {
		writeInsiderServiceError(w, 400, "Invalid request.")
		return
	}
	benefit, err := getters.InsiderTicketBenefitForPerson(app, in.PersonID)
	if err != nil {
		app.Err.Printf("Insider ticket benefit: %v", err)
		writeInsiderServiceError(w, 503, "Ticket benefit temporarily unavailable.")
		return
	}
	out := insiderBenefitResponse{InsiderTicketBenefit: benefit}
	if benefit.Status == "available" {
		confs, e := getters.ListConfs(app)
		if e != nil {
			writeInsiderServiceError(w, 503, "Events temporarily unavailable.")
			return
		}
		for _, conf := range confs {
			if !conf.Active || !conf.IsCurrentlyActive() || strings.Contains(strings.ToLower(conf.Tag), "antarctica") {
				continue
			}
			inventory, e := getters.TicketInventory(app, conf.Ref)
			if e != nil {
				writeInsiderServiceError(w, 503, "Tickets temporarily unavailable.")
				return
			}
			ticket := findCurrTix(conf, inventory.Sold+inventory.Held)
			if ticket == nil || !standardInsiderTicket(ticket) || inventory.Remaining(ticket, conf.Tickets, time.Now()) == 0 {
				continue
			}
			out.Events = append(out.Events, insiderBenefitEvent{Name: conf.Desc, Date: conf.DateDesc, Path: "/insider/ticket-benefit/" + ticket.ID})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func RedeemInsiderTicketBenefit(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	id := seasonIdentity(w, r, app)
	if id == nil {
		return
	}
	benefit, err := getters.InsiderTicketBenefitForPerson(app, id.PersonID)
	if err != nil {
		http.Error(w, "Ticket benefit temporarily unavailable.", 503)
		return
	}
	if benefit.Status != "available" {
		http.Error(w, "Your Insider ticket discount is not available.", 403)
		return
	}
	ticket, conf := findTicket(app, mux.Vars(r)["ticket"])
	if ticket == nil || conf == nil || !standardInsiderTicket(ticket) {
		http.NotFound(w, r)
		return
	}
	if _, _, err = getters.CalcDiscount(app, conf.Ref, benefit.Code, ticket.StandardPrice(), 1, getters.InsiderDiscountBuyer{PersonID: id.PersonID, StandardTicket: true}); err != nil {
		http.Error(w, "This event is not eligible for your Insider discount.", 422)
		return
	}
	http.Redirect(w, r, "/tix/"+ticket.ID+"/checkout?q="+url.QueryEscape(benefit.Code), 303)
}

func standardInsiderTicket(t *types.ConfTicket) bool {
	return t != nil && !t.Evergreen && (t.TicketKind == "" || t.TicketKind == types.TicketTypeGeneral) && t.DiscountsAllowed()
}
func insiderDiscountBuyer(r *http.Request, app *config.AppContext, ticket *types.ConfTicket) getters.InsiderDiscountBuyer {
	buyer := getters.InsiderDiscountBuyer{StandardTicket: standardInsiderTicket(ticket)}
	if id, err := auth.Resolve(r, app); err == nil && id != nil {
		buyer.PersonID = id.PersonID
	}
	return buyer
}
