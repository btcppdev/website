package handlers

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/external/spaces"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/config"
	"btcpp-web/internal/emails"
	"btcpp-web/internal/helpers"
	"btcpp-web/internal/imgproc"
	"btcpp-web/internal/missives"
	"btcpp-web/internal/payoutdocs"
	"btcpp-web/internal/types"

	"github.com/gorilla/mux"
)

// OrgSearch returns orgs whose name contains the `q` query parameter, as JSON
// `[{id, name, website}, ...]`. The optional `limit` parameter is capped at 50.
// Used by org autocomplete inputs.
//
// Public (no HMAC) — org names + websites are already shown publicly on
// conf pages. Empty queries return the first page of orgs by name.
func OrgSearch(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	q := r.URL.Query().Get("q")
	limit := 10
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err == nil && n > 0 {
			limit = min(n, 50)
		}
	}
	orgs, err := getters.SearchOrgsByName(ctx, q, limit)
	if err != nil {
		ctx.Err.Printf("/api/orgs/search: %s", err)
		http.Error(w, "search failed", http.StatusInternalServerError)
		return
	}
	type orgHit struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Website string `json:"website,omitempty"`
	}
	out := make([]orgHit, 0, len(orgs))
	for _, o := range orgs {
		out = append(out, orgHit{ID: o.Ref, Name: o.Name, Website: o.Website})
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		ctx.Err.Printf("/api/orgs/search encode: %s", err)
	}
}

// SpeakerSearch returns up to 10 speakers whose name or email contains
// the `q` query parameter, as JSON `[{id, name, email, company}, ...]`.
// Used by the admin invite-speaker autocomplete to dedupe against
// existing speakers before creating new rows, and by the dashboard
// role manager.
//
// Gated to any user with at least one admin or volcoord role — the
// response leaks email addresses, which shouldn't be exposed publicly.
// Returns 401 (rather than 302→/login) so the autocomplete XHR
// surfaces the error inline.
func SpeakerSearch(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := auth.RequireOptional(r, ctx)
	if id == nil || len(id.Roles) == 0 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	q := r.URL.Query().Get("q")
	speakers, err := getters.SearchSpeakersByNameOrEmail(ctx, q, 10)
	if err != nil {
		ctx.Err.Printf("/api/speakers/search: %s", err)
		http.Error(w, "search failed", http.StatusInternalServerError)
		return
	}
	type speakerHit struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Email   string `json:"email"`
		Company string `json:"company,omitempty"`
	}
	out := make([]speakerHit, 0, len(speakers))
	for _, s := range speakers {
		out = append(out, speakerHit{ID: s.ID, Name: s.Name, Email: s.Email, Company: s.Company})
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		ctx.Err.Printf("/api/speakers/search encode: %s", err)
	}
}

// PersonSearch returns up to 10 people whose name, email, or phone contains
// the `q` query parameter. It is restricted to global admins and returns only
// enough display data to choose a person, not raw private contact fields.
func PersonSearch(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := auth.RequireOptional(r, ctx)
	if id == nil || !id.IsGlobalAdmin() {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	writePersonSearchResults(w, r, ctx)
}

func writePersonSearchResults(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 3 {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]\n"))
		return
	}
	people, err := getters.SearchPeopleByNameEmailOrPhone(ctx, q, 10)
	if err != nil {
		ctx.Err.Printf("/api/people/search: %s", err)
		http.Error(w, "search failed", http.StatusInternalServerError)
		return
	}
	type personHit struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		MaskedEmail string `json:"maskedEmail,omitempty"`
		Company     string `json:"company,omitempty"`
		PhotoURL    string `json:"photoUrl"`
	}
	out := make([]personHit, 0, len(people))
	for _, person := range people {
		out = append(out, personHit{
			ID:          person.ID,
			Name:        person.Name,
			MaskedEmail: maskEmailForPicker(person.Email),
			Company:     person.Company,
			PhotoURL:    personPickerPhotoURL(person.Photo),
		})
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		ctx.Err.Printf("/api/people/search encode: %s", err)
	}
}

func maskEmailForPicker(email string) string {
	email = strings.TrimSpace(email)
	local, domain, ok := strings.Cut(email, "@")
	if !ok || local == "" || domain == "" {
		return ""
	}
	chars := []rune(local)
	if len(chars) == 1 {
		return "*@" + domain
	}
	return string(chars[0]) + "***@" + domain
}

func personPickerPhotoURL(photo string) string {
	photo = strings.TrimSpace(photo)
	if photo == "" {
		return spaces.PublicURL("speakers/default.avif")
	}
	if strings.HasPrefix(photo, "http://") || strings.HasPrefix(photo, "https://") {
		return photo
	}
	return spaces.PublicURL("speakers/" + photo)
}

// SpeakerRolesGet returns the Roles slice for a speaker by ID, as
// JSON `{roles: [...]}`. Used by the admin role-manager autocomplete
// to pre-fill existing tags. Caller must be a global-admin — this
// leaks role memberships otherwise.
func SpeakerRolesGet(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := auth.RequireOptional(r, ctx)
	if id == nil || !id.IsGlobalAdmin() {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	speakerID := mux.Vars(r)["speakerID"]
	speaker, err := getters.FetchSpeakerByID(ctx, speakerID)
	if err != nil {
		ctx.Err.Printf("/api/speakers/%s/roles: %s", speakerID, err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if speaker != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"roles": speaker.Roles})
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// SpeakerRolesUpdate writes the Roles multi-select on a Speakers row.
// POST form: speakerID + roles (comma-separated tags). Caller must be
// global-admin. Redirects back to the global admin dashboard with a flash.
func SpeakerRolesUpdate(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id := auth.RequireOptional(r, ctx)
	if id == nil || !id.IsGlobalAdmin() {
		http.Error(w, "Forbidden — only a global-admin can edit roles.", http.StatusForbidden)
		return
	}
	limitRequestBody(w, r, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if !secureTokenEqual(ctx.Session.GetString(r.Context(), authMethodsCSRFKey), r.PostFormValue("csrf")) {
		http.Error(w, "Reload the role editor and try again.", http.StatusForbidden)
		return
	}
	speakerID := strings.TrimSpace(r.FormValue("speakerID"))
	if speakerID == "" {
		http.Error(w, "missing speakerID", http.StatusBadRequest)
		return
	}
	rolesRaw := r.FormValue("roles")
	var roles []string
	for _, t := range strings.Split(rolesRaw, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		roles = append(roles, t)
	}
	target, err := getters.FetchSpeakerByID(ctx, speakerID)
	if err != nil {
		ctx.Err.Printf("%s load roles for %s: %s", r.URL.Path, speakerID, err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if target == nil {
		http.Error(w, "profile not found", http.StatusNotFound)
		return
	}
	if !accountsAdminRoleUpdateAllowed(id, target.Roles, roles) {
		http.Error(w, "Forbidden — only nifty@btcpp.dev can assign accts-admin.", http.StatusForbidden)
		return
	}
	if err := getters.UpdateSpeakerRoles(ctx, speakerID, roles); err != nil {
		ctx.Err.Printf("%s update roles %s: %s", r.URL.Path, speakerID, err)
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	ctx.Infos.Printf("%s %s set roles for %s → %v", r.URL.Path, id.Email, speakerID, roles)
	http.Redirect(w, r, "/admin?flash="+url.QueryEscape("Roles updated."), http.StatusSeeOther)
}

const accountsAdminRoleAssignerEmail = "nifty@btcpp.dev"

func canAssignAccountsAdmin(id *auth.Identity) bool {
	return id != nil && strings.EqualFold(strings.TrimSpace(id.PrimaryEmail), accountsAdminRoleAssignerEmail)
}

func accountsAdminRoleUpdateAllowed(id *auth.Identity, existingRoles, requestedRoles []string) bool {
	return !hasRoleTag(requestedRoles, auth.AccountsAdminTag) ||
		hasRoleTag(existingRoles, auth.AccountsAdminTag) ||
		canAssignAccountsAdmin(id)
}

func hasRoleTag(roles []string, wanted string) bool {
	for _, role := range roles {
		if strings.TrimSpace(role) == wanted {
			return true
		}
	}
	return false
}

// inviteLinkBail redirects an unusable /invite-speaker click to the
// dashboard with an explanatory red error banner, instead of dropping
// the recipient on a bare http.Error page. Used by the InviteSpeaker
// handler's pre-flight checks (proposal not found, expired token,
// terminal status, conf too close).
func inviteLinkBail(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r,
		"/dashboard?error="+url.QueryEscape(msg),
		http.StatusSeeOther)
}

// dashboardAuthForProposal validates the magic-link HMAC and confirms the
// authed email is one of the speakers on the given proposal. Returns the
// proposal, the user's SpeakerConf for it, and the encoded HMAC/email so
// callers can build redirect URLs.
//
// Errors are written to `w` directly — callers can return immediately on a
// non-nil error.
func dashboardAuthForProposal(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, proposalID string) (*types.Proposal, *types.SpeakerConf, string, string, error) {
	email, encHMAC, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return nil, nil, "", "", fmt.Errorf("auth: %w", err)
	}
	encEmail := r.URL.Query().Get("em")

	proposal, err := getters.GetProposal(ctx, proposalID)
	if err != nil {
		http.Error(w, "proposal not found", http.StatusNotFound)
		return nil, nil, "", "", fmt.Errorf("load proposal %s: %w", proposalID, err)
	}

	_, scs, err := getters.GetSpeakerConfsByEmail(ctx, email)
	if err != nil {
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return nil, nil, "", "", fmt.Errorf("speakerconfs by email: %w", err)
	}
	for _, sc := range scs {
		for _, p := range sc.Proposals {
			if p != nil && p.ID == proposalID {
				return proposal, sc, encHMAC, encEmail, nil
			}
		}
	}
	http.Error(w, "you don't have access to this talk", http.StatusForbidden)
	return nil, nil, "", "", fmt.Errorf("email %s not on proposal %s", email, proposalID)
}

// DashboardTalkDetails renders a read-only summary of a proposal —
// surfaced from the dashboard for talks in a terminal status
// (TheyDecline / WeDecline / Rejected) where editing is no longer
// applicable but the user may still want to look back at what they
// submitted: title / type / duration / description / setup notes /
// comments / fellow speakers / scheduled time (if any).
func DashboardTalkDetails(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard details: %s", err)
		return
	}
	// Attach ConfTalk + Recording for accepted-but-then-canceled cases —
	// if a talk got scheduled before being declined, the details page
	// should still show the time.
	if ct, err := getters.GetConfTalkByProposal(ctx, proposalID); err == nil && ct != nil {
		proposal.ConfTalk = ct
	}
	page := &TalkDetailsPage{
		Proposal: proposal,
		Conf:     proposal.ScheduleFor,
		Speakers: resolveProposalSpeakers(proposal, ctx),
		HMAC:     encHMAC,
		Email:    encEmail,
		Year:     helpers.CurrentYear(),
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_talk_details.tmpl", page); err != nil {
		ctx.Err.Printf("/dashboard details render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func DashboardTalkResources(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard talk resources auth: %s", err)
		return
	}
	if r.Method != http.MethodPost {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, ""), http.StatusSeeOther)
		return
	}

	confTalk, err := getters.GetConfTalkByProposal(ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard talk resources get conftalk: %s", err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if confTalk == nil {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Resources can be added once the talk is accepted."), http.StatusSeeOther)
		return
	}
	confTag := ""
	if proposal.ScheduleFor != nil {
		confTag = proposal.ScheduleFor.Tag
	}
	if confTag == "" && confTalk.Conf != nil {
		confTag = confTalk.Conf.Tag
	}
	saveDashboardTalkResources(w, r, ctx, confTalk, confTag, proposal.Title, encHMAC, encEmail)
}

func DashboardConfTalkResources(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	confTalkID := strings.TrimSpace(mux.Vars(r)["confTalkID"])
	email, encHMAC, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		ctx.Err.Printf("/dashboard conftalk resources auth: %s", err)
		return
	}
	encEmail := r.URL.Query().Get("em")
	if r.Method != http.MethodPost {
		http.Redirect(w, r, dashboardResourceRedirect(r, encHMAC, encEmail, ""), http.StatusSeeOther)
		return
	}
	confTalk, err := getters.GetConfTalkByID(ctx, confTalkID)
	if err != nil {
		ctx.Err.Printf("/dashboard conftalk resources get conftalk: %s", err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if confTalk == nil {
		http.Error(w, "talk not found", http.StatusNotFound)
		return
	}
	ok, title, err := emailCanEditConfTalkResources(ctx, email, confTalkID)
	if err != nil {
		ctx.Err.Printf("/dashboard conftalk resources ownership: %s", err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "you don't have access to this talk", http.StatusForbidden)
		return
	}
	confTag := ""
	if confTalk.Conf != nil {
		confTag = confTalk.Conf.Tag
	}
	saveDashboardTalkResources(w, r, ctx, confTalk, confTag, title, encHMAC, encEmail)
}

func saveDashboardTalkResources(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, confTalk *types.ConfTalk, confTag, title, encHMAC, encEmail string) {
	if confTalk == nil {
		http.Error(w, "talk not found", http.StatusNotFound)
		return
	}
	limitRequestBody(w, r, maxPresentationBodyBytes)
	if err := r.ParseMultipartForm(maxPresentationBytes); err != nil {
		ctx.Err.Printf("/dashboard talk resources parseform: %s", err)
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	githubURL := strings.TrimSpace(r.PostForm.Get("GithubRepoURL"))
	slidesURL := confTalk.SlidesURL
	slidesObjectKey := confTalk.SlidesObjectKey
	removeSlides := r.PostForm.Get("RemoveSlides") == "1"
	if removeSlides {
		if slidesObjectKey != "" {
			if err := spaces.Delete(slidesObjectKey); err != nil {
				ctx.Err.Printf("/dashboard talk resources delete slides %s: %s", slidesObjectKey, err)
				http.Error(w, "slides delete failed", http.StatusInternalServerError)
				return
			}
		}
		slidesURL = ""
		slidesObjectKey = ""
	} else if _, ok := r.PostForm["SlidesURL"]; ok {
		slidesURL = strings.TrimSpace(r.PostForm.Get("SlidesURL"))
		slidesObjectKey = ""
	}
	if githubURL != "" && !isGithubRepoURL(githubURL) {
		http.Error(w, "GitHub URL must be a github.com link", http.StatusBadRequest)
		return
	}
	if slidesURL != "" && !isHTTPURL(slidesURL) {
		http.Error(w, "slides link must be an http(s) URL", http.StatusBadRequest)
		return
	}

	raw, contentType, ext, uploadErr := readMultipartPresentationFile(r, "SlidesFile")
	if uploadErr != nil && uploadErr != http.ErrMissingFile {
		ctx.Err.Printf("/dashboard talk resources read slides: %s", uploadErr)
		http.Error(w, "slides upload failed", http.StatusBadRequest)
		return
	}
	if uploadErr == nil && len(raw) > 0 && !removeSlides {
		if !spaces.IsConfigured() {
			http.Error(w, "slides upload is not configured", http.StatusServiceUnavailable)
			return
		}
		if confTag == "" {
			confTag = "unknown"
		}
		base := sanitizeClipartName(title)
		if base == "" {
			base = "presentation"
		}
		key := fmt.Sprintf("%s/presentations/%s-%d-%s%s", confTag, base, time.Now().UTC().UnixNano(), imgproc.ShortID(raw), ext)
		uploadedURL, uploadErr := spaces.Upload(key, raw, contentType, "")
		if uploadErr != nil {
			ctx.Err.Printf("/dashboard talk resources upload slides: %s", uploadErr)
			http.Error(w, "slides upload failed", http.StatusInternalServerError)
			return
		}
		slidesURL = uploadedURL
		slidesObjectKey = key
	}

	if err := getters.UpdateConfTalkResources(ctx, confTalk.ID, githubURL, slidesURL, slidesObjectKey); err != nil {
		ctx.Err.Printf("/dashboard talk resources update: %s", err)
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	invalidateWhoIsDirectoryCache()
	http.Redirect(w, r, dashboardResourceRedirect(r, encHMAC, encEmail, "Talk resources updated."), http.StatusSeeOther)
}

func emailCanEditConfTalkResources(ctx *config.AppContext, email, confTalkID string) (bool, string, error) {
	resolution, err := getters.ResolvePersonByEmail(ctx, email)
	if err != nil {
		return false, "", err
	}
	if resolution.IsConflict() || resolution.Alias == nil {
		return false, "", nil
	}
	people, err := buildWhoIsDirectory(ctx)
	if err != nil {
		return false, "", err
	}
	for _, person := range people {
		if person == nil || person.Speaker == nil || person.Speaker.ID != resolution.Alias.PersonID {
			continue
		}
		for _, row := range person.Talks {
			if row == nil || row.Talk == nil {
				continue
			}
			if row.Talk.ID == confTalkID {
				return true, row.Talk.Name, nil
			}
		}
	}
	return false, "", nil
}

func isHTTPURL(raw string) bool {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func isGithubRepoURL(raw string) bool {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return (u.Scheme == "http" || u.Scheme == "https") && (host == "github.com" || host == "www.github.com")
}

// DashboardEditProposal renders / handles the speaker-side proposal editor.
//
// GET: load the proposal, check the edit-lock, render the edit form.
// POST: same auth/lock checks, then UpdateProposal and redirect to the
// dashboard with a flash.
func DashboardEditProposal(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard edit: %s", err)
		return
	}

	confTalk, err := getters.GetConfTalkByProposal(ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard edit get conftalk: %s", err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	proposal.ConfTalk = confTalk
	locked, lockReason := proposalEditLocked(proposal, confTalk)

	if r.Method == http.MethodPost {
		if locked {
			http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Edits are locked: "+lockReason), http.StatusSeeOther)
			return
		}
		limitRequestBody(w, r, maxFormBodyBytes)
		if err := r.ParseForm(); err != nil {
			ctx.Err.Printf("/dashboard edit parseform: %s", err)
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		desiredDur, _ := strconv.Atoi(r.PostForm.Get("DesiredDuration"))
		availDur := desiredDur
		if a, err := strconv.Atoi(r.PostForm.Get("AvailDuration")); err == nil && a > 0 {
			availDur = a
		}
		in := getters.ProposalInput{
			Title:           r.PostForm.Get("Title"),
			Description:     r.PostForm.Get("Description"),
			Setup:           r.PostForm.Get("Setup"),
			Comments:        r.PostForm.Get("Comments"),
			TalkType:        r.PostForm.Get("TalkType"),
			DesiredDuration: desiredDur,
			AvailDuration:   availDur,
		}
		if err := getters.UpdateProposal(ctx, proposalID, in); err != nil {
			ctx.Err.Printf("/dashboard edit update: %s", err)
			http.Error(w, "update failed", http.StatusInternalServerError)
			return
		}
		destination := dashboardRedirect(encHMAC, encEmail, "Talk updated.")
		if proposal.ScheduleFor != nil {
			destination = "/dashboard/events/" + url.PathEscape(proposal.ScheduleFor.Tag) + "/talks?flash=" + url.QueryEscape("Talk updated.")
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
		return
	}

	// Speakers can self-select talk / workshop / panel. Keynote and
	// hackathon are admin-set; if the proposal already has one of those
	// types, prepend it so saving the form doesn't silently downgrade it.
	talkTypes := []string{"talk", "workshop", "panel"}
	if t := proposal.TalkType; t != "" {
		known := false
		for _, allowed := range talkTypes {
			if allowed == t {
				known = true
				break
			}
		}
		if !known {
			talkTypes = append([]string{t}, talkTypes...)
		}
	}

	err = ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_talk.tmpl", &EditProposalPage{
		FlashMessage: r.URL.Query().Get("flash"),
		Proposal:     proposal,
		Conf:         proposal.ScheduleFor,
		HMAC:         encHMAC,
		Email:        encEmail,
		Locked:       locked,
		LockReason:   lockReason,
		TalkTypes:    talkTypes,
		Durations:    []int{5, 20, 30, 45, 60, 90, 120, 180},
		Year:         helpers.CurrentYear(),
	})
	if err != nil {
		ctx.Err.Printf("/dashboard edit render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

// DashboardEditSpeakerConf renders / handles the per-conference speaker-info
// editor: the user's per-conf SpeakerConf data (hometown, avails, recording
// OK, company, dietary, etc.), shared across all their talks at that conf.
//
// GET shows the form; POST writes the update via UpdateSpeakerConf. Same
// 7-day edit lock as the proposal editor, but conf-wide rather than
// per-talk: once the conf is within a week, speaker info is frozen.
func DashboardEditSpeakerConf(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	confTag := mux.Vars(r)["confTag"]
	email, encHMAC, err := validateVolEmail(r, ctx)
	if err != nil {
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		ctx.Err.Printf("/dashboard edit-conf auth: %s", err)
		return
	}
	encEmail := r.URL.Query().Get("em")

	_, scs, err := getters.GetSpeakerConfsByEmail(ctx, email)
	if err != nil {
		ctx.Err.Printf("/dashboard edit-conf load: %s", err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	var target *types.SpeakerConf
	var conf *types.Conf
	for _, sc := range scs {
		if c := speakerConfConf(sc); c != nil && c.Tag == confTag {
			target = sc
			conf = c
			break
		}
	}
	if target == nil {
		http.Error(w, "no speaker record at that conf", http.StatusForbidden)
		return
	}

	// Same gate the dashboard template uses to hide the "Edit speaker
	// info" link — keep them aligned so a link the user can see is
	// always backed by a form they can actually submit.
	locked := false
	lockReason := ""
	if conf == nil || !conf.CanInvite() {
		locked = true
		lockReason = "the conference is within 4 days (or no longer active) — speaker info is locked"
	}

	if r.Method == http.MethodPost {
		if locked {
			http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Edits are locked: "+lockReason), http.StatusSeeOther)
			return
		}
		// Multipart so we can accept an optional OrgLogoFile upload along
		// with the other fields. 10MB cap mirrors the apply form.
		limitRequestBody(w, r, maxMultipartBodyBytes)
		if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
			ctx.Err.Printf("/dashboard edit-conf parseform: %s", err)
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		fields := getters.SpeakerConfFields{
			Company:      r.PostForm.Get("Company"),
			OrgID:        r.PostForm.Get("OrgID"),
			ComingFrom:   r.PostForm.Get("ComingFrom"),
			Availability: r.PostForm["Availability"],
			RecordOK:     r.PostForm.Get("RecordOK"),
			Visa:         r.PostForm.Get("Visa"),
			FirstEvent:   r.PostForm.Get("FirstEvent") == "on",
			DinnerRSVP:   r.PostForm.Get("DinnerRSVP") == "on",
			Sponsor:      r.PostForm.Get("Sponsor") == "on",
		}
		// Optional org logo upload — present only if the user picked a
		// file. Empty fields.OrgPhoto leaves the existing filename intact.
		logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
		hasLogo := logoErr == nil && len(logoRaw) > 0
		if logoErr != nil && logoErr != http.ErrMissingFile {
			ctx.Err.Printf("/dashboard edit-conf read logo: %s", logoErr)
			http.Error(w, "logo upload failed", http.StatusBadRequest)
			return
		}
		if hasLogo {
			fields.OrgPhoto = imgproc.ShortID(logoRaw) + logoExt
		}
		if err := getters.UpdateSpeakerConf(ctx, target.ID, fields); err != nil {
			ctx.Err.Printf("/dashboard edit-conf update: %s", err)
			http.Error(w, "update failed", http.StatusInternalServerError)
			return
		}
		// Mirror the new logo to Spaces — fire-and-forget to keep the
		// redirect snappy. Spaces upload is the slow part; the Notion
		// write already completed.
		if hasLogo {
			go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
		}
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Speaker info updated."), http.StatusSeeOther)
		return
	}

	// Hide the "first bitcoin++" checkbox when the speaker has any prior
	// purchase row — same logic the apply form uses. Best-effort.
	var returning bool
	if reg, err := getters.EmailHasRegistration(ctx, email); err == nil {
		returning = reg
	}

	// DaysList[0] is the setup day (one before StartDate) — this is
	// when the speakers' dinner happens, so it's what we surface in
	// the RSVP label. Mirrors the apply form's RSVPFor wiring.
	rsvpDayList := conf.DaysList("", true)
	rsvpFor := ""
	if len(rsvpDayList) > 0 {
		rsvpFor = rsvpDayList[0].ItemDesc
	}

	err = ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_speakerconf.tmpl", &EditSpeakerConfPage{
		SpeakerConf: target,
		Conf:        conf,
		HMAC:        encHMAC,
		Email:       encEmail,
		Locked:      locked,
		LockReason:  lockReason,
		// No prefix — Notion stores Avails option values as bare dates
		// (the apply form strips its "days-" prefix before saving), so
		// the edit form matches that format directly for both the
		// pre-check and the round-trip.
		DaysList:            conf.DaysList("", false),
		RecordingOptions:    helpers.GetRecordingOptions(),
		IsReturningAttendee: returning,
		RSVPFor:             rsvpFor,
		Year:                helpers.CurrentYear(),
	})
	if err != nil {
		ctx.Err.Printf("/dashboard edit-conf render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

// DashboardEditSpeaker edits the person established by the session. A new
// magic-link or OAuth email remains pending until this form creates its row.
func DashboardEditSpeaker(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	w.Header().Set("Cache-Control", "private, no-store")
	email, encHMAC, err := validateVolEmail(r, ctx)
	encEmail := ""
	if err != nil {
		ctx.Infos.Printf("/dashboard/profile auth: %s", err)
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
		return
	}
	nextURL := safeReturnTo(r.URL.Query().Get("next"))

	resolution, err := getters.ResolvePersonByEmail(ctx, email)
	if err != nil {
		ctx.Err.Printf("/dashboard/profile resolve %s: %s", email, err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if resolution.IsConflict() {
		http.Error(w, "This email matches multiple profiles. An administrator must merge them before the profile can be edited.", http.StatusConflict)
		return
	}
	sp := resolution.Person
	if sp != nil && ctx.Session.GetString(r.Context(), auth.SessionPersonIDKey) == "" {
		if err := auth.LoginPersonWithEmail(ctx, r, sp.ID, email); err != nil {
			ctx.Err.Printf("/dashboard/profile establish person session %s: %s", sp.ID, err)
			http.Error(w, "session error", http.StatusInternalServerError)
			return
		}
	}

	if r.Method == http.MethodPost {
		limitRequestBody(w, r, maxMultipartBodyBytes)
		if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
		}
		if sp == nil {
			handleCreateSpeakerPOST(w, r, ctx, email, encHMAC, encEmail)
			return
		}
		handleUpdateSpeakerPOST(w, r, ctx, sp, encHMAC, encEmail)
		return
	}

	mode := "create"
	if sp != nil {
		mode = "edit"
	}
	cancelCSRF := ""
	if mode == "create" {
		cancelCSRF, err = ensureAuthMethodsCSRF(ctx, r)
		if err != nil {
			ctx.Err.Printf("/dashboard/profile cancel CSRF: %s", err)
			http.Error(w, "session error", http.StatusInternalServerError)
			return
		}
	}
	page := &EditSpeakerPage{
		Speaker:      sp,
		HMAC:         encHMAC,
		Email:        encEmail,
		EmailPlain:   email,
		Mode:         mode,
		FlashMessage: r.URL.Query().Get("flash"),
		FormAction:   dashboardProfileURL(encHMAC, encEmail, nextURL),
		NextURL:      nextURL,
		CancelCSRF:   cancelCSRF,
		Year:         helpers.CurrentYear(),
	}
	if sp != nil {
		page.AttendeePreferences, err = getters.GetPersonAttendeePreferences(ctx, sp.ID)
		if err != nil {
			http.Error(w, "Unable to load preferences", http.StatusInternalServerError)
			return
		}
	}
	if mode == "create" && isOAuthProfileSetup(nextURL) {
		page.SetupPurpose = "oauth"
	}
	if mode == "create" {
		if strings.HasPrefix(nextURL, "/sponsor-invites/") {
			page.SetupPurpose = "sponsor"
			if parsedNext, parseErr := url.Parse(nextURL); parseErr == nil {
				page.SetupName = strings.TrimSpace(parsedNext.Query().Get("name"))
			}
		}
		for _, provider := range auth.OAuthProviders(ctx.Env) {
			if nextURL == "/auth/oauth/"+provider.Key()+"/confirm" {
				page.SetupProvider = provider.Label()
				break
			}
		}
	}
	page.RequireFullProfile = mode == "edit" || (page.SetupPurpose != "sponsor" && page.SetupPurpose != "oauth")
	if hasPublicWhoIsProfile(ctx, sp) {
		page.PublicURL = whoIsPublicPath(ctx, sp)
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_edit_speaker.tmpl", page); err != nil {
		ctx.Err.Printf("/dashboard/profile render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

func DashboardClaimHackathonTicket(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	id, resolveErr := auth.Resolve(r, ctx)
	if resolveErr != nil || id == nil || id.Speaker == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/dashboard/tickets"), http.StatusSeeOther)
		return
	}
	email := strings.TrimSpace(id.PrimaryEmail)
	if email == "" {
		email = strings.TrimSpace(id.LoginEmail)
	}
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/dashboard/tickets?error="+url.QueryEscape("Bad claim form"), http.StatusSeeOther)
		return
	}
	conferenceID := strings.TrimSpace(r.FormValue("ConferenceID"))
	entitlementID := mux.Vars(r)["entitlementID"]
	entitlements, err := getters.ListTicketEntitlementsForPerson(ctx, id.PersonID)
	if err != nil {
		http.Redirect(w, r, "/dashboard/tickets?error="+url.QueryEscape("Unable to load ticket awards"), http.StatusSeeOther)
		return
	}
	found := false
	for _, entitlement := range entitlements {
		if entitlement != nil && entitlement.ID == entitlementID {
			found = true
			break
		}
	}
	if !found {
		http.Redirect(w, r, "/dashboard/tickets?error="+url.QueryEscape("Ticket award not found"), http.StatusSeeOther)
		return
	}
	if err := getters.ClaimTicketEntitlement(ctx, entitlementID, id.PersonID, conferenceID, email); err != nil {
		http.Redirect(w, r, "/dashboard/tickets?error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	if conf, err := getters.GetConfByRef(ctx, conferenceID); err == nil && conf != nil {
		if err := missives.NewTicketSub(ctx, email, conf.Tag, "genpop", false); err != nil {
			ctx.Err.Printf("ticket entitlement newsletter %s/%s: %s", email, conf.Tag, err)
		}
	}
	http.Redirect(w, r, "/dashboard/tickets?flash="+url.QueryEscape("Conference ticket claimed. Your ticket will arrive by email and is now on your dashboard."), http.StatusSeeOther)
}

// handleUpdateSpeakerPOST updates the authenticated person's shared profile.
func handleUpdateSpeakerPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, sp *types.Speaker, encHMAC, encEmail string) {
	nextURL := safeReturnTo(r.FormValue("next"))
	picRaw, picContentType, picExt, picErr := readMultipartFile(r, "PicFile")
	hasNewPic := picErr == nil && len(picRaw) > 0
	if picErr != nil && picErr != http.ErrMissingFile {
		ctx.Err.Printf("/dashboard/profile read pic: %s", picErr)
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Photo upload failed."),
			http.StatusSeeOther)
		return
	}
	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	if logoErr != nil && logoErr != http.ErrMissingFile {
		http.Error(w, "Invalid organization logo. Please upload an image up to 10 MB.", http.StatusBadRequest)
		return
	}
	logoPath := ""
	if len(logoRaw) > 0 {
		logoPath = imgproc.ShortID(logoRaw) + logoExt
	}
	name := strings.TrimSpace(r.FormValue("Name"))
	if name == "" {
		http.Error(w, "Display name is required.", http.StatusBadRequest)
		return
	}
	up := getters.SpeakerUpdate{
		AttendeePreferences: profileAttendeePreferences(r),
		OrgLogo:             logoPath,
		AvailToHire:         r.FormValue("AvailToHire") == "on",
		LookingToHire:       r.FormValue("LookingToHire") == "on",
		HiringFieldsSet:     r.PostForm.Has("HiringFieldsSet"),
		Name:                name,
		Company:             strings.TrimSpace(r.FormValue("Company")),
		CompanySet:          r.PostForm.Has("Company"),
		Phone:               strings.TrimSpace(r.FormValue("Phone")),
		Signal:              strings.TrimSpace(r.FormValue("Signal")),
		Telegram:            strings.TrimSpace(r.FormValue("Telegram")),
		Twitter:             strings.TrimSpace(r.FormValue("Twitter")),
		Nostr:               strings.TrimSpace(r.FormValue("Nostr")),
		Github:              strings.TrimSpace(r.FormValue("Github")),
		Instagram:           strings.TrimSpace(r.FormValue("Instagram")),
		LinkedIn:            strings.TrimSpace(r.FormValue("LinkedIn")),
		LeetCode:            strings.TrimSpace(r.FormValue("LeetCode")),
		Website:             strings.TrimSpace(r.FormValue("Website")),
		Bio:                 strings.TrimSpace(r.FormValue("Bio")),
		BioSet:              true,
		TShirt:              validShirtCode(strings.TrimSpace(r.FormValue("TShirt"))),
		LightningAddress:    strings.TrimSpace(r.FormValue("LightningAddress")),
		BitcoinAddress:      strings.TrimSpace(r.FormValue("BitcoinAddress")),
		PayoutFieldsSet:     true,
	}
	if hasNewPic {
		up.Photo = imgproc.ShortID(picRaw) + picExt
	}
	if err := getters.UpdateSpeaker(ctx, sp.ID, up); err != nil {
		ctx.Err.Printf("/dashboard/profile update %s: %s", sp.ID, err)
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Update failed: "+err.Error()),
			http.StatusSeeOther)
		return
	}
	if len(logoRaw) > 0 {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}
	if uploaded, err := savePersonTaxFormFromRequest(ctx, r, sp); err != nil {
		ctx.Err.Printf("/dashboard/profile tax form %s: %s", sp.ID, err)
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Profile saved, but tax form upload failed: "+err.Error()),
			http.StatusSeeOther)
		return
	} else if uploaded {
		sp.TaxFormType = strings.ToLower(strings.TrimSpace(r.FormValue("TaxFormType")))
	}
	invalidateWhoIsDirectoryCache()
	if hasNewPic {
		// Persisted above; mirror the uploaded photo in the background.
		go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
	}
	http.Redirect(w, r, dashboardProfileSuccessRedirect(encHMAC, encEmail, nextURL, "Speaker info updated."), http.StatusSeeOther)
}

func savePersonTaxFormFromRequest(ctx *config.AppContext, r *http.Request, person *types.Speaker) (bool, error) {
	file, header, err := r.FormFile("TaxFormFile")
	if err == http.ErrMissingFile {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxUploadFileBytes+1))
	if err != nil {
		return false, err
	}
	if len(raw) == 0 {
		return false, fmt.Errorf("tax form is empty")
	}
	if int64(len(raw)) > maxUploadFileBytes {
		return false, fmt.Errorf("tax form is larger than 10 MB")
	}
	formType := strings.ToLower(strings.TrimSpace(r.FormValue("TaxFormType")))
	if formType != "w9" && formType != "w8ben" {
		return false, fmt.Errorf("choose W-9 or W-8BEN")
	}
	originalName := filepath.Base(header.Filename)
	ext := strings.ToLower(filepath.Ext(originalName))
	contentType := http.DetectContentType(raw)
	allowed := contentType == "application/pdf" || contentType == "image/png" || contentType == "image/jpeg"
	if !allowed || (ext != ".pdf" && ext != ".png" && ext != ".jpg" && ext != ".jpeg") {
		return false, fmt.Errorf("tax form must be a PDF, PNG, or JPEG")
	}
	encrypted, err := payoutdocs.Encrypt(ctx.Env.TaxFormEncryptionKey, raw)
	if err != nil {
		return false, err
	}
	objectKey := "private/tax-forms/" + person.ID + "/" + imgproc.ShortID(encrypted) + ".enc"
	if err := spaces.PutPrivate(objectKey, encrypted, "application/octet-stream"); err != nil {
		return false, err
	}
	if err := getters.SetPersonTaxForm(ctx, person.ID, formType, objectKey, originalName); err != nil {
		_ = spaces.DeletePrivate(objectKey)
		return false, err
	}
	if oldKey := strings.TrimSpace(person.TaxFormObjectKey); oldKey != "" && oldKey != objectKey {
		_ = spaces.DeletePrivate(oldKey)
	}
	return true, nil
}

// handleCreateSpeakerPOST mints a new Speakers row for an
// authenticated user who didn't have one yet. The email is forced to
// the magic-link-authed value so a user can't create a profile with
// someone else's email.
func handleCreateSpeakerPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, email, encHMAC, encEmail string) {
	nextURL := safeReturnTo(r.FormValue("next"))
	name := strings.TrimSpace(r.FormValue("Name"))
	if name == "" {
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Name is required."),
			http.StatusSeeOther)
		return
	}
	picRaw, picContentType, picExt, picErr := readMultipartFile(r, "PicFile")
	hasNewPic := picErr == nil && len(picRaw) > 0
	if picErr != nil && picErr != http.ErrMissingFile {
		ctx.Err.Printf("/dashboard/profile (create) read pic: %s", picErr)
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Photo upload failed."),
			http.StatusSeeOther)
		return
	}
	// Account setup requires a name, Signal contact and profile photo.
	// Phone numbers are optional; retain one when the person provides it.
	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	if logoErr != nil && logoErr != http.ErrMissingFile {
		http.Error(w, "Invalid organization logo. Please upload an image up to 10 MB.", http.StatusBadRequest)
		return
	}
	logoPath := ""
	if len(logoRaw) > 0 {
		logoPath = imgproc.ShortID(logoRaw) + logoExt
	}
	in := getters.SpeakerInput{
		AttendeePreferences: profileAttendeePreferences(r),
		OrgLogo:             logoPath,
		AvailToHire:         r.FormValue("AvailToHire") == "on",
		LookingToHire:       r.FormValue("LookingToHire") == "on",
		Company:             strings.TrimSpace(r.FormValue("Company")),
		Name:                name,
		Email:               email,
		Phone:               strings.TrimSpace(r.FormValue("Phone")),
		Signal:              strings.TrimSpace(r.FormValue("Signal")),
		Telegram:            strings.TrimSpace(r.FormValue("Telegram")),
		Twitter:             strings.TrimSpace(r.FormValue("Twitter")),
		Nostr:               strings.TrimSpace(r.FormValue("Nostr")),
		Github:              strings.TrimSpace(r.FormValue("Github")),
		Instagram:           strings.TrimSpace(r.FormValue("Instagram")),
		LinkedIn:            strings.TrimSpace(r.FormValue("LinkedIn")),
		LeetCode:            strings.TrimSpace(r.FormValue("LeetCode")),
		Website:             strings.TrimSpace(r.FormValue("Website")),
		Bio:                 strings.TrimSpace(r.FormValue("Bio")),
		TShirt:              validShirtCode(strings.TrimSpace(r.FormValue("TShirt"))),
	}
	if !strings.HasPrefix(nextURL, "/sponsor-invites/") && !isOAuthProfileSetup(nextURL) {
		if missing := firstMissingProfileField(in.Signal, hasNewPic); missing != "" {
			http.Redirect(w, r,
				dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, missing+" is required."),
				http.StatusSeeOther)
			return
		}
	}
	if hasNewPic {
		in.Photo = imgproc.ShortID(picRaw) + picExt
	}
	personID, err := getters.CreateSpeaker(ctx, in)
	if err != nil {
		ctx.Err.Printf("/dashboard/profile create %s: %s", email, err)
		http.Redirect(w, r,
			dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, "Create failed: "+err.Error()),
			http.StatusSeeOther)
		return
	}
	if len(logoRaw) > 0 {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}
	flash := "Profile created."
	// Only the signup form's opt-in can subscribe the authenticated email.
	// An unchecked checkbox must not change an existing subscription.
	if r.PostFormValue("Subscribe") == "on" {
		if _, err := getters.SubscribeEmail(ctx, email, "newsletter"); err != nil {
			ctx.Err.Printf("/dashboard/profile newsletter signup for %s: %s", personID, err)
			flash = "Profile created, but newsletter signup failed. Please try subscribing from the newsletter page."
		}
	}
	if err := auth.LoginPersonWithEmail(ctx, r, personID, email); err != nil {
		ctx.Err.Printf("/dashboard/profile login new person %s: %s", personID, err)
		http.Error(w, "Profile created, but the session could not be updated. Sign in again.", http.StatusInternalServerError)
		return
	}
	if hasNewPic {
		go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
	}
	http.Redirect(w, r, dashboardProfileSuccessRedirect(encHMAC, encEmail, nextURL, flash), http.StatusSeeOther)
}

func profileAttendeePreferences(r *http.Request) *types.AttendeePreferences {
	if !r.PostForm.Has("AttendeePreferencesSet") {
		return nil
	}
	return &types.AttendeePreferences{
		TShirt: r.PostForm.Get("TShirt"), Diet: r.PostForm.Get("DietaryPreference"),
		DietOther: r.PostForm.Get("DietaryOther"), Allergies: r.PostForm.Get("FoodAllergies"),
	}
}

// firstMissingProfileField returns the user-facing label of the first
// required profile field that's empty, or "" when all are filled.
// hasPhoto is the boolean form because the photo lives outside the
// form's text values (multipart blob).
func firstMissingProfileField(signal string, hasPhoto bool) string {
	if signal == "" {
		return "Signal"
	}
	if !hasPhoto {
		return "Photo"
	}
	return ""
}

// DashboardWithdraw lets a logged-in speaker withdraw from a proposal.
//
// For panels, only that speaker is removed (proposal stays). For every
// other talk type, the whole proposal flips to TheyDecline since one speaker
// withdrawing kills a single-presenter talk and is also taken to mean the
// session as a whole isn't happening.
//
// Refuses to act on already-terminal proposals (Accepted/declined/rejected).
func DashboardWithdraw(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, speakerConf, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard withdraw: %s", err)
		return
	}
	if isTerminalProposalStatus(proposal.Status) {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Talk is already in a final state."), http.StatusSeeOther)
		return
	}

	flash := ""
	conf := proposal.ScheduleFor
	if proposal.TalkType == "panel" {
		// Capture the withdrawing speaker's email + name BEFORE
		// the removal lands so we can address them in the
		// CANCEL ICS.
		var leavingEmail, leavingName string
		if speakerConf != nil && speakerConf.Speaker != nil {
			leavingEmail = speakerConf.Speaker.Email
			leavingName = speakerConf.Speaker.Name
		}
		if err := getters.RemoveProposalFromSpeakerConf(ctx, speakerConf.ID, proposalID); err != nil {
			ctx.Err.Printf("/dashboard withdraw remove panelist: %s", err)
			http.Error(w, "withdraw failed", http.StatusInternalServerError)
			return
		}
		// CANCEL for the leaver + REQUEST(force=true) for the
		// remaining panelists. Re-fetch the proposal so the
		// trimmed speaker list is what we send the update with.
		if conf != nil {
			if updated, perr := getters.GetProposal(ctx, proposalID); perr == nil && updated != nil {
				remaining, serr := proposalSpeakers(ctx, updated)
				if serr != nil {
					ctx.Err.Printf("/dashboard withdraw panel speakers: %s", serr)
				} else if dErr := DispatchTalkICSRemoved(ctx, updated, conf, leavingEmail, leavingName, remaining); dErr != nil {
					ctx.Err.Printf("/dashboard withdraw panel cal-fire: %s", dErr)
				}
			}
		}
		flash = "You've been removed from the panel."
	} else {
		if err := getters.UpdateProposalStatus(ctx, proposalID, "TheyDecline"); err != nil {
			ctx.Err.Printf("/dashboard withdraw update status: %s", err)
			http.Error(w, "withdraw failed", http.StatusInternalServerError)
			return
		}
		// Solo talk withdrawn: pull the event off every
		// attendee's calendar.
		if conf != nil {
			speakers, serr := proposalSpeakers(ctx, proposal)
			if serr != nil {
				ctx.Err.Printf("/dashboard withdraw solo speakers: %s", serr)
			} else if dErr := DispatchTalkICSCancelForProposal(ctx, proposal, conf, speakers); dErr != nil {
				ctx.Err.Printf("/dashboard withdraw solo cal-fire: %s", dErr)
			}
		}
		flash = "Your talk has been withdrawn."
	}
	http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, flash), http.StatusSeeOther)
}

// DashboardRemoveCoSpeaker drops one co-speaker from a talk's speakers
// list. Called from the × button on each non-self speaker pill on the
// dashboard.
//
// Removing yourself goes through DashboardWithdraw instead (which has
// the panel-vs-talk logic for what to do with the proposal). Refuses
// to remove the last speaker (would orphan the proposal — better to
// withdraw the talk outright). Refuses on terminal proposals and
// outside the conf's CanInvite window so the speaker list can't be
// edited after the program is locked in.
func DashboardRemoveCoSpeaker(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	vars := mux.Vars(r)
	proposalID := vars["proposalID"]
	targetSpeakerConfID := vars["speakerConfID"]

	proposal, requestingSC, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard remove co-speaker: %s", err)
		return
	}
	if targetSpeakerConfID == requestingSC.ID {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Use Withdraw to remove yourself from a talk."), http.StatusSeeOther)
		return
	}
	if isTerminalProposalStatus(proposal.Status) {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This talk is finalized — co-speakers can't be removed."), http.StatusSeeOther)
		return
	}
	if proposal.ScheduleFor == nil || !proposal.ScheduleFor.CanInvite() {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "It's too close to the conference — contact us to remove a co-speaker."), http.StatusSeeOther)
		return
	}
	if len(proposal.SpeakerConfRefs) <= 1 {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Can't remove the last speaker — withdraw the talk instead."), http.StatusSeeOther)
		return
	}
	// Defend against tampered IDs: target must actually be on this proposal.
	onProposal := false
	for _, ref := range proposal.SpeakerConfRefs {
		if ref == targetSpeakerConfID {
			onProposal = true
			break
		}
	}
	if !onProposal {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "That speaker isn't on this talk."), http.StatusSeeOther)
		return
	}

	// Capture the target's email + name BEFORE the relation is
	// dropped — after RemoveProposalFromSpeakerConf the cache may
	// not link them back if they had only the one proposal.
	var removedEmail, removedName string
	if sc, err := getters.GetSpeakerConfByID(ctx, targetSpeakerConfID); err != nil {
		ctx.Err.Printf("/dashboard remove co-speaker target speakerconf: %s", err)
	} else if sc != nil && sc.Speaker != nil {
		removedEmail = sc.Speaker.Email
		removedName = sc.Speaker.Name
	}

	if err := getters.RemoveProposalFromSpeakerConf(ctx, targetSpeakerConfID, proposalID); err != nil {
		ctx.Err.Printf("/dashboard remove co-speaker %s from %s: %s", targetSpeakerConfID, proposalID, err)
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Couldn't remove co-speaker — please try again."), http.StatusSeeOther)
		return
	}

	// CANCEL for the removed speaker + REQUEST(force=true) for
	// the remaining co-speakers so their attendee list updates.
	if proposal.ScheduleFor != nil {
		if updated, perr := getters.GetProposal(ctx, proposalID); perr == nil && updated != nil {
			remaining, serr := proposalSpeakers(ctx, updated)
			if serr != nil {
				ctx.Err.Printf("/dashboard remove co-speaker speakers: %s", serr)
			} else if dErr := DispatchTalkICSRemoved(ctx, updated, proposal.ScheduleFor, removedEmail, removedName, remaining); dErr != nil {
				ctx.Err.Printf("/dashboard remove co-speaker cal-fire: %s", dErr)
			}
		}
	}

	http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Co-speaker removed."), http.StatusSeeOther)
}

// DashboardConfirmTalk is the GET-friendly one-click variant of
// DashboardAcceptInvite — clicked from the talkinvited email's
// "Confirm Attendance" button. Validates the magic-link, runs the
// accept pipeline, redirects to /dashboard with a flash. Idempotent
// against re-clicks (already-accepted talks just flash a "thanks,
// already done" message).
func DashboardConfirmTalk(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard confirm: %s", err)
		return
	}
	if proposal.Status == StatusAccepted {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Already confirmed — thanks!"), http.StatusSeeOther)
		return
	}
	if isTerminalProposalStatus(proposal.Status) {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This talk is no longer pending — please reach out if that's a surprise."), http.StatusSeeOther)
		return
	}
	res, err := newAcceptPipeline(ctx).AcceptProposal(proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard confirm pipeline: %s", err)
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Something went wrong confirming — please use the Accept button on your dashboard."), http.StatusSeeOther)
		return
	}
	// Side effects only on the fresh-accept path — re-clicks of the
	// email link have AlreadyAccepted=true and shouldn't re-send the
	// letter or re-issue tickets.
	if !res.AlreadyAccepted {
		fanoutAcceptedProposal(ctx, proposal, proposal.ScheduleFor)
	}
	http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Talk confirmed! Your speaker ticket is on the way."), http.StatusSeeOther)
}

// DashboardAcceptInvite promotes an Invited proposal to Accepted, creating
// the ConfTalk row via the existing acceptPipeline. First speaker to click
// promotes the whole talk; subsequent clicks short-circuit because
// AcceptProposal returns AlreadyAccepted.
func DashboardAcceptInvite(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard accept: %s", err)
		return
	}
	if proposal.Status != "Invited" && proposal.Status != StatusAccepted {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This talk isn't currently invited — nothing to accept."), http.StatusSeeOther)
		return
	}
	if proposal.Status == "Invited" && strings.HasPrefix(proposal.Title, types.PlaceholderTitlePrefix) {
		if proposal.InviteToken == "" {
			http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This invitation is missing its setup link. Please contact the organizers."), http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, helpers.InviteLink(ctx, proposal.ID, proposal.InviteToken), http.StatusSeeOther)
		return
	}
	res, err := newAcceptPipeline(ctx).AcceptProposal(proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard accept pipeline: %s", err)
		http.Error(w, "accept failed", http.StatusInternalServerError)
		return
	}
	flash := "Talk accepted! Your speaker ticket is on the way."
	if res.AlreadyAccepted {
		flash = "Talk was already accepted."
	} else {
		fanoutAcceptedProposal(ctx, proposal, proposal.ScheduleFor)
	}
	http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, flash), http.StatusSeeOther)
}

// DashboardDeclineInvite is the speaker-side counterpart to
// DashboardAcceptInvite: the speaker received an invite letter and
// chose to decline it. Flips the proposal to TheyDecline and fans out
// the `talkselfdecline` letter to every speaker on the proposal so
// the rest of the panel knows the talk is off.
//
// Refuses on anything other than `Invited` to keep the action
// idempotent — re-clicks of an emailed link, or clicks after admin
// already moved the proposal, hit the dashboard with an explanatory
// flash instead of double-firing the email or rolling back a later
// state change.
//
// The `talkselfdecline` letter is a separate Notion letter UID from
// the admin-side `talkdeclined` (which is in WeDecline voice — "we
// were not able to include your talk"). If the letter UID isn't yet
// configured in Notion, SendOnlyForProposal logs and returns an error
// — non-fatal here so the status flip lands either way.
func DashboardDeclineInvite(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard decline: %s", err)
		return
	}
	if proposal.Status != "Invited" {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This talk isn't currently invited — nothing to decline."), http.StatusSeeOther)
		return
	}
	if err := getters.UpdateProposalStatus(ctx, proposalID, "TheyDecline"); err != nil {
		ctx.Err.Printf("/dashboard decline update status: %s", err)
		http.Error(w, "decline failed", http.StatusInternalServerError)
		return
	}
	if err := emails.SendOnlyForProposal(ctx, "talkselfdecline", proposal, proposal.ScheduleFor, ""); err != nil {
		ctx.Err.Printf("/dashboard decline send talkselfdecline (continuing): %s", err)
	}
	http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "Invitation declined. Thanks for letting us know."), http.StatusSeeOther)
}

// DashboardInviteCoSpeaker renders the inviter-side "share a link"
// page: confirms which talk the invite is for and shows the URL the
// existing speaker copies to send their co-speaker.
//
// The recipient hits InviteSpeaker (a different handler, public, token-
// authed) which is where the speaker-side fields actually get written.
// This page just mints the URL.
//
// Refuses to mint links for terminal proposals or confs already inside
// the CanInvite window — same gates the dashboard template uses to
// decide whether to show the entry-point link in the first place.
func DashboardInviteCoSpeaker(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	proposal, _, encHMAC, encEmail, err := dashboardAuthForProposal(w, r, ctx, proposalID)
	if err != nil {
		ctx.Err.Printf("/dashboard invite: %s", err)
		return
	}
	conf := proposal.ScheduleFor

	if isTerminalProposalStatus(proposal.Status) {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "This talk is finalized — co-speakers can't be added."), http.StatusSeeOther)
		return
	}
	if conf == nil || !conf.CanInvite() {
		http.Redirect(w, r, dashboardRedirect(encHMAC, encEmail, "It's too close to the conference — contact us to add a co-speaker."), http.StatusSeeOther)
		return
	}

	// Lazy-mint a token on first invite. Persist it on the proposal so
	// the public invite-speaker handler can validate inbound URLs by
	// equality, and admins can revoke a leaked link by rotating or
	// clearing the field in Notion.
	if proposal.InviteToken == "" {
		token := helpers.MintInviteToken()
		if err := getters.SetProposalInviteToken(ctx, proposalID, token); err != nil {
			ctx.Err.Printf("/dashboard invite mint token: %s", err)
			http.Error(w, "Could not create invite link — please try again.", http.StatusInternalServerError)
			return
		}
		proposal.InviteToken = token
	}

	page := &InviteCoSpeakerPage{
		Proposal:  proposal,
		Conf:      conf,
		HMAC:      encHMAC,
		Email:     encEmail,
		InviteURL: helpers.InviteLink(ctx, proposalID, proposal.InviteToken),
		Year:      helpers.CurrentYear(),
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "dashboard_invite.tmpl", page); err != nil {
		ctx.Err.Printf("/dashboard invite render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

// InviteSpeaker is the public landing page the invited co-speaker
// hits via the shareable link. GET renders the same form the apply
// flow uses (embeds/talk.tmpl with InviteMode=true), with talk-content
// fields hidden — the proposal already exists. POST collects the full
// SpeakerConf payload (hometown / availability / org / dinner /
// recording opt-in / etc.) and runs it through JoinProposal, which
// upserts Speaker + Org and links the new SpeakerConf to the existing
// proposal.
//
// The proposal token can be revoked by clearing or rotating it. Personalized
// invitations additionally bind the recipient with a server-key signature.
// Shared links never prefill or authorize changes to an existing account.
func InviteSpeaker(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	token := r.URL.Query().Get("t")

	proposal, err := getters.GetProposal(ctx, proposalID)
	if err != nil || proposal == nil {
		inviteLinkBail(w, r, "We couldn't find that talk — it may have been removed.")
		return
	}
	if token == "" || proposal.InviteToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(proposal.InviteToken)) != 1 {
		inviteLinkBail(w, r, "That invite link has expired or been revoked. Ask the organizer for a fresh one.")
		return
	}
	conf := proposal.ScheduleFor
	if isTerminalProposalStatus(proposal.Status) && proposal.Status != StatusAccepted {
		inviteLinkBail(w, r, "This talk is already finalized — no further changes can be made via the invite link.")
		return
	}
	if conf == nil || !conf.CanInvite() {
		inviteLinkBail(w, r, "It's too close to the conference to add or change speakers — please email speak@btcpp.dev.")
		return
	}

	// Only a recipient-bound signature can select an existing speaker. Shared
	// proposal links never guess identity from panel order or viewed timestamps.
	inviteeSC, err := resolveSpeakerInviteRecipient(ctx, r, proposal)
	if err != nil {
		inviteLinkBail(w, r, "That invitation does not identify a valid recipient. Ask the organizer for a fresh invitation addressed to you.")
		return
	}
	confs := listConfs(w, ctx)
	if r.Method == http.MethodPost {
		handleInviteSpeakerPOST(w, r, ctx, proposal, conf, confs, inviteeSC)
		return
	}
	if inviteeSC != nil && inviteeSC.ViewedAt == nil {
		if err := getters.SetSpeakerConfViewedAt(ctx, inviteeSC.ID, time.Now()); err != nil {
			ctx.Err.Printf("/invite-speaker stamp ViewedAt on %s: %s", inviteeSC.ID, err)
		}
	}

	daylist := conf.DaysList("days-", true)
	avails := daylist[1:]
	presTypes := helpers.GetPresentationTypes()
	otherEvents := helpers.GetOtherConfs(confs, *conf)

	// Pre-mark form options from the existing SpeakerConf when we
	// have one. Empty Availability on the SpeakerConf means
	// "everything" (the default) — leave defaults alone in that case.
	if inviteeSC != nil {
		if len(inviteeSC.Availability) > 0 {
			set := make(map[string]bool, len(inviteeSC.Availability))
			for _, a := range inviteeSC.Availability {
				set[a] = true
			}
			for i := range avails {
				avails[i].Checked = set[avails[i].ItemID[len("days-"):]]
			}
		}
		if len(inviteeSC.OtherEvents) > 0 {
			set := make(map[string]bool, len(inviteeSC.OtherEvents))
			for _, c := range inviteeSC.OtherEvents {
				if c != nil {
					set[c.Ref] = true
				}
			}
			for i := range otherEvents {
				otherEvents[i].Checked = set[otherEvents[i].ItemID[len("conf-"):]]
			}
		}
	}
	// Pre-select the proposal's TalkType in the radio list. The
	// helper's default ("20talk" Checked: true) is overridden when
	// the proposal carries a value.
	if proposal.TalkType != "" {
		for i := range presTypes {
			presTypes[i].Checked = presTypes[i].ItemID == proposal.TalkType
		}
	}
	// Pre-select the SpeakerConf's RecordOK in the recording radio
	// list. Same Checked-flip pattern.
	recOpts := helpers.GetRecordingOptions()
	if inviteeSC != nil && inviteeSC.RecordOK != "" {
		for i := range recOpts {
			recOpts[i].Checked = recOpts[i].ItemID == inviteeSC.RecordOK
		}
	}

	page := &SpeakerPage{
		Conf:             conf,
		Confs:            confs,
		ConfItems:        otherEvents,
		DaysList:         avails,
		RSVPFor:          daylist[0].ItemDesc,
		PresentationType: presTypes,
		RecordingOptions: recOpts,
		InviteMode:       true,
		InviteToken:      token,
		InviteRecipient:  r.URL.Query().Get("recipient"),
		InviteSignature:  r.URL.Query().Get("signature"),
		Proposal:         proposal,
		EditTalkContent:  strings.HasPrefix(proposal.Title, types.PlaceholderTitlePrefix),
		IsInvited:        proposal.Status == "Invited",
		Year:             helpers.CurrentYear(),
	}
	// Surface what we already know about the invitee so the form can
	// hide / pre-fill fields per-field when they're populated.
	if inviteeSC != nil {
		page.KnownSpeakerConf = inviteeSC
		if inviteeSC.Speaker != nil {
			page.KnownSpeaker = inviteeSC.Speaker
		}
	}
	if err := ctx.TemplateCache.ExecuteTemplate(w, "embeds/talk.tmpl", page); err != nil {
		ctx.Err.Printf("/invite-speaker render: %s", err)
		http.Error(w, "render failed", http.StatusInternalServerError)
	}
}

// InviteSpeakerDecline lets a magic-link invitee decline the
// invitation directly from the /invite-speaker landing page (the one
// with the "Accept invitation" submit button at the bottom of the
// form). Mirrors DashboardDeclineInvite but auths via the InviteToken
// in `?t=...` rather than the dashboard HMAC — the speaker may not
// have an HMAC link handy when the invitation email is the only
// thing they've clicked.
//
// Refuses anything other than `Invited` to keep the action
// idempotent — re-submits or clicks after admin already moved the
// proposal route through inviteLinkBail with an explanatory message.
// Sends the talkselfdecline letter to every speaker on the proposal;
// failure is non-fatal so a Notion blip can't roll back the status
// flip.
func InviteSpeakerDecline(w http.ResponseWriter, r *http.Request, ctx *config.AppContext) {
	proposalID := mux.Vars(r)["proposalID"]
	token := r.URL.Query().Get("t")

	proposal, err := getters.GetProposal(ctx, proposalID)
	if err != nil || proposal == nil {
		inviteLinkBail(w, r, "We couldn't find that talk — it may have been removed.")
		return
	}
	if token == "" || proposal.InviteToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(proposal.InviteToken)) != 1 {
		inviteLinkBail(w, r, "That invite link has expired or been revoked. Ask the organizer for a fresh one.")
		return
	}
	if _, err := resolveSpeakerInviteRecipient(ctx, r, proposal); err != nil {
		inviteLinkBail(w, r, "That invitation does not identify a valid recipient. Ask the organizer for a fresh invitation.")
		return
	}
	if proposal.Status != "Invited" {
		inviteLinkBail(w, r, "This talk isn't currently invited — nothing to decline.")
		return
	}
	if err := getters.UpdateProposalStatus(ctx, proposalID, "TheyDecline"); err != nil {
		ctx.Err.Printf("/invite-speaker/%s/decline update status: %s", proposalID, err)
		http.Error(w, "decline failed", http.StatusInternalServerError)
		return
	}
	if err := emails.SendOnlyForProposal(ctx, "talkselfdecline", proposal, proposal.ScheduleFor, ""); err != nil {
		ctx.Err.Printf("/invite-speaker/%s/decline send talkselfdecline (continuing): %s", proposalID, err)
	}
	http.Redirect(w, r,
		"/dashboard?flash="+url.QueryEscape("Invitation declined. Thanks for letting us know."),
		http.StatusSeeOther)
}

// handleInviteSpeakerPOST mirrors the multipart-form handling in
// RenderSpeakerConf's POST branch but routes through JoinProposal
// (no new Proposal, attach to the inviter's existing one). The submit
// pipeline returns ErrSpeakerApp-shaped responses on failure so HTMX
// renders the inline error block in the form.
func handleInviteSpeakerPOST(w http.ResponseWriter, r *http.Request, ctx *config.AppContext, proposal *types.Proposal, conf *types.Conf, confs []*types.Conf, invitee *types.SpeakerConf) {
	limitRequestBody(w, r, maxMultipartBodyBytes)
	if err := r.ParseMultipartForm(maxUploadFileBytes); err != nil {
		ctx.Err.Printf("/invite-speaker parseform: %s", err)
		w.Write([]byte(helpers.ErrSpeakerApp("Error parsing form.")))
		return
	}
	dec := newFormDecoder()
	var talkapp types.TalkApp
	if err := dec.Decode(&talkapp, r.PostForm); err != nil {
		ctx.Err.Printf("/invite-speaker decode: %s", err)
		w.Write([]byte(helpers.ErrSpeakerApp("Unable to register you: form parsing error")))
		return
	}
	trimTalkApp(&talkapp)
	talkapp.ParseAvailability("days-", r.PostForm)
	talkapp.DinnerRSVP = r.PostForm.Get("DinnerOpt") == "Yes"
	talkapp.OtherEvents = helpers.ParseFormConfs("conf-", r.PostForm, confs)
	talkapp.ScheduleFor = conf

	existing, lookupErr := getters.GetPersonByEmail(ctx, talkapp.Email)
	if lookupErr != nil {
		w.Write([]byte(helpers.ErrSpeakerApp("Unable to verify the invitation recipient.")))
		return
	}
	if err := validateSpeakerInviteIdentity(invitee, existing, talkapp.Email); err != nil {
		w.Write([]byte(helpers.ErrSpeakerApp(err.Error())))
		return
	}
	if strings.TrimSpace(talkapp.Name) == "" || strings.TrimSpace(talkapp.Email) == "" {
		w.Write([]byte(helpers.ErrSpeakerApp("Name and email are required.")))
		return
	}
	if !strings.HasPrefix(proposal.Title, types.PlaceholderTitlePrefix) {
		talkapp.TalkTitle = ""
		talkapp.Description = ""
		talkapp.Setup = ""
	}
	if invitee == nil && alreadyOnProposal(proposal, talkapp.Email) {
		w.Write([]byte(helpers.ErrSpeakerApp("You're already a speaker on this talk.")))
		return
	}

	picRaw, picContentType, picExt, err := readMultipartFile(r, "PicFile")
	hasNewPic := err == nil && len(picRaw) > 0
	if err != nil && err != http.ErrMissingFile {
		ctx.Err.Printf("/invite-speaker read pic: %s", err)
		w.Write([]byte(helpers.ErrSpeakerApp("Error uploading pfp.")))
		return
	}
	if hasNewPic {
		talkapp.NormPhoto = imgproc.ShortID(picRaw) + picExt
	}

	logoRaw, logoContentType, logoExt, logoErr := readMultipartLogoFile(r, "OrgLogoFile")
	hasLogo := logoErr == nil && len(logoRaw) > 0
	if logoErr != nil && logoErr != http.ErrMissingFile {
		ctx.Err.Printf("/invite-speaker read logo: %s", logoErr)
		w.Write([]byte(helpers.ErrSpeakerApp("Error uploading org logo.")))
		return
	}
	if hasLogo {
		talkapp.OrgLogo = imgproc.ShortID(logoRaw) + logoExt
	}

	res, err := newSubmitPipeline(ctx).JoinProposal(&talkapp, proposal.ID)
	if err != nil {
		ctx.Err.Printf("/invite-speaker join pipeline: %s", err)
		if errors.Is(err, ErrDuplicateSpeakerEmail) {
			w.Write([]byte(helpers.ErrSpeakerApp("That email already has multiple speaker records — please contact us to resolve.")))
		} else {
			w.Write([]byte(helpers.ErrSpeakerApp("Unable to add you as a co-speaker.")))
		}
		return
	}

	// Mirror the inverse Proposal → SpeakerConf relation. Non-fatal —
	// JoinProposal already wrote the canonical edge.
	if err := getters.AddSpeakerConfToProposal(ctx, proposal.ID, res.SpeakerConfID); err != nil {
		ctx.Err.Printf("/invite-speaker mirror to proposal (continuing): %s", err)
	}

	// Co-speaker just joined an already-scheduled talk: push a
	// force-bumped REQUEST so the existing speakers' calendars
	// pick up the new attendee and the new co-speaker's
	// calendar gets the event for the first time. SEQUENCE
	// advances even though the title/time hash didn't change —
	// RFC-5545 considers attendee-set changes significant.
	// Silent no-op when no ConfTalk yet (most invite-speaker
	// flows hit before scheduling).
	if updated, perr := getters.GetProposal(ctx, proposal.ID); perr == nil && updated != nil {
		updatedSpeakers, serr := proposalSpeakers(ctx, updated)
		if serr != nil {
			ctx.Err.Printf("/invite-speaker co-speaker speakers: %s", serr)
		} else if dErr := DispatchTalkICSForProposal(ctx, updated, conf, updatedSpeakers, true); dErr != nil {
			ctx.Err.Printf("/invite-speaker co-speaker cal-fire: %s", dErr)
		}
	}

	// JoinProposal upserts Speaker / Org / SpeakerConf but never
	// touches the proposal's talk-content fields. For admin-invited
	// proposals (created with placeholder Title/Description), the
	// magic-link form is the only place those land — write them
	// back here when the form supplied them. Co-speaker invites
	// hide the title/desc/setup inputs entirely (EditTalkContent
	// false), so this no-ops in that case.
	if talkapp.TalkTitle != "" {
		dur := durationFromPresType(talkapp.PresType)
		propUpdate := getters.ProposalInput{
			Title:           talkapp.TalkTitle,
			Description:     talkapp.Description,
			Setup:           talkapp.Setup,
			TalkType:        mapPresTypeToTalkType(talkapp.PresType),
			DesiredDuration: dur,
			AvailDuration:   dur,
		}
		if err := getters.UpdateProposal(ctx, proposal.ID, propUpdate); err != nil {
			ctx.Err.Printf("/invite-speaker proposal update %s (continuing): %s", proposal.ID, err)
		} else {
			// Patch the in-memory proposal so the auto-accept
			// success message + the rest of this handler see the
			// new values without re-reading from Notion.
			proposal.Title = talkapp.TalkTitle
			if talkapp.Description != "" {
				proposal.Description = talkapp.Description
			}
			if talkapp.Setup != "" {
				proposal.Setup = talkapp.Setup
			}
			if propUpdate.TalkType != "" {
				proposal.TalkType = propUpdate.TalkType
			}
			if dur > 0 {
				proposal.DesiredDuration = dur
				proposal.AvailDuration = dur
			}
		}
	}

	// Fire-and-forget Spaces uploads, same as the apply form.
	if hasNewPic {
		go newPhotoPipeline(ctx).mirrorPicToSpaces(picRaw, picContentType, picExt)
	}
	if hasLogo {
		go newPhotoPipeline(ctx).mirrorOrgLogoToSpaces(logoRaw, logoContentType, logoExt)
	}

	// Newsletter subscription mirrors the apply form's "talkapp" list
	// for this conf — the new speaker gets the same conf-specific
	// updates as someone who applied directly.
	newslist := missives.MakeApplicationSublist(conf.Tag, "talkapp", talkapp.Subscribe)
	if err := missives.NewSubs(ctx, talkapp.Email, newslist); err != nil {
		ctx.Err.Printf("/invite-speaker newsletter sub (continuing): %s", err)
	}

	// Auto-accept when the proposal is in Invited status. The
	// magic-link form's submit button is the only Accept affordance
	// — saving and accepting are the same click, so the speaker
	// can't end up half-onboarded.
	accepted := false
	if proposal.Status == "Invited" {
		acceptRes, acceptErr := newAcceptPipeline(ctx).AcceptProposal(proposal.ID)
		if acceptErr != nil {
			ctx.Err.Printf("/invite-speaker accept pipeline: %s", acceptErr)
			// Non-fatal: the form data was saved. The admin can
			// flip the status manually if needed.
		} else if !acceptRes.AlreadyAccepted {
			// fanoutAcceptedProposal sends talkconfirmed, issues
			// comp speaker tickets, and stamps AcceptedAt on each
			// SpeakerConf attached to the proposal.
			fanoutAcceptedProposal(ctx, proposal, conf)
			accepted = true
		}
	}

	// HTMX swaps innerHTML of #result with this content. The success
	// message branches on whether we promoted to Accepted on this
	// click — accepted speakers get a "ticket on the way" line; the
	// fallback (already-Accepted, or non-Invited share-link adds)
	// lands on the dashboard.
	dashURL := helpers.EmailLink(ctx, talkapp.Email, "/dashboard")
	if accepted {
		w.Write([]byte(helpers.SuccessApp(fmt.Sprintf(
			`Locked in! "%s" is confirmed and your speaker ticket is on the way. <a href="%s" class="underline font-semibold">Open your dashboard &rarr;</a>`,
			proposal.Title, dashURL,
		))))
	} else {
		w.Write([]byte(helpers.SuccessApp(fmt.Sprintf(
			`You've been added to "%s"! <a href="%s" class="underline font-semibold">Open your dashboard &rarr;</a>`,
			proposal.Title, dashURL,
		))))
	}
}

// alreadyOnProposal reports whether the email is already linked to this
// proposal via one of its existing speakers. Case-insensitive match —
// Notion stores email as text and casing varies.
func alreadyOnProposal(p *types.Proposal, email string) bool {
	for _, sc := range p.Speakers {
		if sc == nil || sc.Speaker == nil {
			continue
		}
		if strings.EqualFold(sc.Speaker.Email, email) {
			return true
		}
	}
	return false
}

// isTerminalProposalStatus returns true for statuses where the speaker has
// no further actions to take (the talk is done one way or the other).
func isTerminalProposalStatus(status string) bool {
	switch status {
	case StatusAccepted, "TheyDecline", "WeDecline", "Rejected":
		return true
	}
	return false
}

// proposalEditLocked reports whether speaker-side edits are frozen for this
// proposal. Edits lock once a ConfTalk exists with a scheduled time AND the
// conf is within 7 days of starting (or already past) — we don't want
// last-minute changes appearing in printed schedules / the live website.
//
// Until then, speakers can edit freely (Applied/InReview/Invited). Anything
// terminal but un-promoted (TheyDecline / WeDecline / Rejected) is also
// locked since there's nothing to edit.
func proposalEditLocked(proposal *types.Proposal, confTalk *types.ConfTalk) (bool, string) {
	if proposal == nil {
		return true, "unknown talk"
	}
	if isTerminalProposalStatus(proposal.Status) && proposal.Status != StatusAccepted {
		return true, "this talk has been finalized — contact us to make changes"
	}
	if confTalk == nil || confTalk.Sched == nil {
		return false, ""
	}
	if proposal.ScheduleFor == nil {
		return false, ""
	}
	if time.Until(proposal.ScheduleFor.StartDate) <= 7*24*time.Hour {
		return true, "the conference is within 7 days — talk details are locked"
	}
	return false, ""
}

func dashboardRedirect(encHMAC, encEmail, flash string) string {
	q := url.Values{}
	if flash != "" {
		q.Set("flash", flash)
	}
	if encoded := q.Encode(); encoded != "" {
		return "/dashboard?" + encoded
	}
	return "/dashboard"
}

func dashboardProfileURL(encHMAC, encEmail, nextURL string) string {
	q := url.Values{}
	if nextURL != "" {
		q.Set("next", nextURL)
	}
	if encoded := q.Encode(); encoded != "" {
		return "/dashboard/profile?" + encoded
	}
	return "/dashboard/profile"
}

func dashboardProfileURLWithFlash(encHMAC, encEmail, nextURL, flash string) string {
	dest := dashboardProfileURL(encHMAC, encEmail, nextURL)
	if flash == "" {
		return dest
	}
	return appendFlash(dest, flash)
}

func dashboardProfileSuccessRedirect(encHMAC, encEmail, nextURL, flash string) string {
	if nextURL != "" {
		return appendFlash(nextURL, flash)
	}
	return dashboardRedirect(encHMAC, encEmail, flash)
}

func dashboardResourceRedirect(r *http.Request, encHMAC, encEmail, flash string) string {
	returnTo := strings.TrimSpace(r.FormValue("ReturnTo"))
	if returnTo == "event" {
		tag := strings.TrimSpace(r.FormValue("ReturnEvent"))
		if tag != "" {
			return "/dashboard/events/" + url.PathEscape(tag) + "/talks?" + url.Values{"flash": {flash}}.Encode()
		}
	}
	if returnTo == "whois_archive" {
		dest := safeReturnTo(strings.TrimSpace(r.FormValue("ReturnArchivePath")))
		if dest != "" {
			q := url.Values{}
			if flash != "" {
				q.Set("flash", flash)
			}
			if len(q) == 0 {
				return dest
			}
			sep := "?"
			if strings.Contains(dest, "?") {
				sep = "&"
			}
			return dest + sep + q.Encode()
		}
	}
	if returnTo == "edit" {
		proposalID := strings.TrimSpace(r.FormValue("ReturnProposalID"))
		if proposalID != "" {
			q := url.Values{}
			if flash != "" {
				q.Set("flash", flash)
			}
			destination := "/dashboard/talks/" + url.PathEscape(proposalID) + "/edit"
			if encoded := q.Encode(); encoded != "" {
				destination += "?" + encoded
			}
			return destination
		}
	}
	return dashboardRedirect(encHMAC, encEmail, flash)
}
