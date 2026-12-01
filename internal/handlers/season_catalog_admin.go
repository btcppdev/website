package handlers

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/seasonpass"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

type seasonCatalogPage struct {
	Catalog            getters.SeasonCatalog
	CSRF, Error, Flash string
	Year               uint
}

func AdminSeasonCatalog(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	id := requireGlobalAdmin(w, r, app)
	if id == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	p := seasonCatalogPage{Year: helpers.CurrentYear()}
	var e error
	p.Catalog, e = getters.LoadSeasonCatalog(app)
	if e != nil {
		http.Error(w, "Unable to load season passes", 503)
		return
	}
	p.CSRF, e = ensureAuthMethodsCSRF(app, r)
	if e != nil {
		http.Error(w, "Unable to prepare form", 500)
		return
	}
	if r.Method == "POST" {
		if !seasonCSRF(w, r, app) {
			return
		}
		var draft seasonpass.Catalog
		var revision int64
		revision, e = strconv.ParseInt(r.PostForm.Get("revision"), 10, 64)
		if e == nil {
			draft, e = parseSeasonCatalog(r)
		}
		action := r.PostForm.Get("action")
		if action != "save" && action != "preview" && action != "publish" {
			e = fmt.Errorf("choose save, preview or publish")
		}
		if e == nil {
			e = getters.SaveSeasonCatalog(app, id.PersonID, revision, draft, action == "publish")
		}
		if e == nil {
			if action == "preview" {
				http.Redirect(w, r, "/admin/season-passes/preview", 303)
			} else {
				http.Redirect(w, r, "/admin/season-passes?saved="+action, 303)
			}
			return
		}
		p.Error = e.Error()
		if len(draft.Offers) == 3 {
			p.Catalog.Draft = draft
		}
		// Preserve the submitted revision on conflicts; reload is required.
		p.Catalog.Revision = revision
		w.WriteHeader(http.StatusBadRequest)
	}
	switch r.URL.Query().Get("saved") {
	case "save":
		p.Flash = "Draft saved."
	case "publish":
		p.Flash = "Changes published. Existing purchases are unchanged."
	}
	if e = app.TemplateCache.ExecuteTemplate(w, "admin/season_catalog.tmpl", p); e != nil {
		app.Err.Printf("season catalog: %v", e)
	}
}
func parseSeasonCatalog(r *http.Request) (seasonpass.Catalog, error) {
	c := seasonpass.Catalog{Paused: r.PostForm.Get("paused") == "yes"}
	for _, p := range seasonpass.Plans() {
		prefix := p.Key + "."
		o := seasonpass.Offer{Plan: seasonpass.Plan{Key: p.Key, Name: strings.TrimSpace(r.PostForm.Get(prefix + "name"))}, Visible: r.PostForm.Get(prefix+"visible") == "yes", Paused: r.PostForm.Get(prefix+"paused") == "yes"}
		for _, n := range []struct {
			key string
			ptr *int
		}{{"tickets", &o.Tickets}, {"friends", &o.FriendTickets}, {"guests", &o.GuestTickets}} {
			value, e := strconv.Atoi(r.PostForm.Get(prefix + n.key))
			if e != nil {
				return c, fmt.Errorf("enter a whole number for %s %s", p.Name, n.key)
			}
			*n.ptr = value
		}
		price, e := strconv.ParseInt(r.PostForm.Get(prefix+"price"), 10, 64)
		if e != nil || price < 1 || price > 100000 {
			return c, fmt.Errorf("enter a price between $1 and $100,000")
		}
		o.PriceCents = price * 100
		for _, b := range []struct {
			key string
			ptr *bool
		}{{"insider", &o.Insider}, {"alerts", &o.Alerts}, {"canvas", &o.Canvas}, {"merch-discount", &o.MerchDiscount}, {"merch", &o.Merch}, {"recognition", &o.Recognition}, {"recordings", &o.EarlyRecordings}, {"vip", &o.VIP}, {"challenge", &o.Challenge}, {"antarctica", &o.Antarctica}} {
			*b.ptr = r.PostForm.Get(prefix+b.key) == "yes"
		}
		c.Offers = append(c.Offers, o)
	}
	return c, c.Validate()
}
func AdminSeasonCatalogPreview(w http.ResponseWriter, r *http.Request, app *config.AppContext) {
	if requireGlobalAdmin(w, r, app) == nil {
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	c, e := getters.LoadSeasonCatalog(app)
	if e != nil {
		http.Error(w, "Unable to load preview", 503)
		return
	}
	p := &SeasonPassPage{Preview: true, Offers: c.Draft.VisiblePlans(), SocialCardURL: siteSocialCardPath("passes", "", seasonPassSocialCard(app))}
	renderSeasonPage(w, app, "season_passes.tmpl", p)
}
