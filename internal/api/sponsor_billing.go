package api

import (
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"btcpp-web/internal/emails"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
)

type billingOrg struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Company string `json:"company"`
	Address string `json:"address"`
}
type billingAgreement struct {
	ID            string `json:"id"`
	OrgID         string `json:"orgId"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Company       string `json:"company"`
	Address       string `json:"address"`
	ContractCents int64  `json:"contractCents"`
}

// The bridge credential is held by the accounts service. It must be separately
// scoped and owned by an accounts administrator, independent of browser roles.
func (s *server) sponsorBilling(w http.ResponseWriter, r *http.Request) {
	p, r := s.requireScope(w, r, "sponsorships:billing:write")
	if p == nil {
		return
	}
	if !p.Identity.IsAccountsAdmin() {
		s.writeError(w, r, 403, "forbidden", "An accounts administrator bridge credential is required.")
		return
	}
	if s.app == nil || s.app.DB == nil {
		s.writeError(w, r, 503, "unavailable", "Sponsorship directory unavailable.")
		return
	}
	if r.Method == http.MethodGet {
		s.billingCatalog(w, r)
		return
	}
	id := mux.Vars(r)["id"]
	if _, err := uuid.Parse(id); err != nil {
		s.writeError(w, r, 400, "invalid_id", "Invalid sponsorship ID.")
		return
	}
	if r.Method == http.MethodPost {
		s.billingSettlement(w, r, id)
		return
	}
	var a billingAgreement
	if !s.decodeJSON(w, r, &a) {
		return
	}
	if _, err := uuid.Parse(a.OrgID); err != nil || id != a.ID || strings.TrimSpace(a.Company) == "" || len(a.Company) > 200 || len(a.Address) > 1500 || strings.TrimSpace(a.Name) == "" || len(a.Name) > 200 || strings.TrimSpace(a.Kind) == "" || len(a.Kind) > 100 || a.ContractCents < 0 || a.ContractCents > 1000000000000 {
		s.writeError(w, r, 400, "invalid_agreement", "Check the organization, billing details and contract value.")
		return
	}
	ctx := r.Context()
	tx, err := s.app.DB.Begin(ctx)
	if err != nil {
		s.internalError(w, r, "begin sponsorship", err)
		return
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE organizations SET billing_company=$2,billing_address=$3 WHERE id=$1`, a.OrgID, a.Company, a.Address)
	if err != nil {
		s.internalError(w, r, "billing organization", err)
		return
	}
	if tag.RowsAffected() != 1 {
		s.writeError(w, r, 404, "not_found", "Organization not found.")
		return
	}
	tag, err = tx.Exec(ctx, `INSERT INTO sponsorships(id,organization_id,name,level,status,contract_usd_cents) VALUES($1,$2,$3,$4,'draft',$5)
 ON CONFLICT(id) DO UPDATE SET name=excluded.name,level=excluded.level,contract_usd_cents=excluded.contract_usd_cents WHERE sponsorships.organization_id=excluded.organization_id AND sponsorships.archived_at IS NULL`, id, a.OrgID, a.Name, a.Kind, a.ContractCents)
	if err != nil {
		s.internalError(w, r, "save sponsorship", err)
		return
	}
	if tag.RowsAffected() != 1 {
		s.writeError(w, r, 409, "conflict", "Sponsorship is archived or belongs to a different organization.")
		return
	}
	if err = tx.Commit(ctx); err != nil {
		s.internalError(w, r, "commit sponsorship", err)
		return
	}
	s.writePrivate(w, r, 200, a)
}
func (s *server) billingCatalog(w http.ResponseWriter, r *http.Request) {
	orgs := []billingOrg{}
	type catalogAgreement struct {
		billingAgreement
		ConferenceYears []int `json:"conferenceYears"`
	}
	agreements := []catalogAgreement{}
	rows, err := s.app.DB.Query(r.Context(), `SELECT id::text,name,COALESCE(NULLIF(billing_company,''),name),billing_address FROM organizations ORDER BY name,id`)
	if err != nil {
		s.internalError(w, r, "billing organizations", err)
		return
	}
	for rows.Next() {
		var o billingOrg
		if err = rows.Scan(&o.ID, &o.Name, &o.Company, &o.Address); err != nil {
			rows.Close()
			s.internalError(w, r, "read billing organization", err)
			return
		}
		orgs = append(orgs, o)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		s.internalError(w, r, "read billing organizations", err)
		return
	}
	rows, err = s.app.DB.Query(r.Context(), `SELECT s.id::text,o.id::text,s.name,s.level,
		COALESCE(NULLIF(o.billing_company,''),o.name),o.billing_address,s.contract_usd_cents,
		ARRAY(SELECT DISTINCT EXTRACT(YEAR FROM c.start_date AT TIME ZONE 'UTC')::integer AS year
		      FROM sponsorships_conferences sc JOIN conferences c ON c.id=sc.conference_id
		      WHERE sc.sponsorship_id=s.id AND c.start_date IS NOT NULL ORDER BY year DESC)
		FROM sponsorships s JOIN organizations o ON o.id=s.organization_id
		WHERE s.archived_at IS NULL ORDER BY s.name,s.id`)
	if err != nil {
		s.internalError(w, r, "billing agreements", err)
		return
	}
	for rows.Next() {
		var a catalogAgreement
		if err = rows.Scan(&a.ID, &a.OrgID, &a.Name, &a.Kind, &a.Company, &a.Address, &a.ContractCents, &a.ConferenceYears); err != nil {
			rows.Close()
			s.internalError(w, r, "read agreement", err)
			return
		}
		agreements = append(agreements, a)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		s.internalError(w, r, "read agreements", err)
		return
	}
	s.writePrivate(w, r, 200, map[string]any{"organizations": orgs, "sponsorships": agreements})
}
func (s *server) billingSettlement(w http.ResponseWriter, r *http.Request, id string) {
	var v struct {
		State, Invoice, Reference, Rail    string
		BilledCents, ReceivedCents, Amount int64
	}
	if !s.decodeJSON(w, r, &v) {
		return
	}
	if v.BilledCents < 0 || v.ReceivedCents < 0 || (v.State != "paid" && v.State != "invoiced" && v.State != "partially paid" && v.State != "unbilled") || len(v.Reference) > 160 || len(v.Invoice) > 64 || (v.Reference != "" && (v.Amount <= 0 || (v.Rail != "mercury" && v.Rail != "bitcoin"))) {
		s.writeError(w, r, 400, "invalid_settlement", "Invalid sponsorship payment.")
		return
	}
	// Publishing and sponsor entitlements have their own workflow.
	var name string
	err := s.app.DB.QueryRow(r.Context(), `UPDATE sponsorships SET billing_state=$2,billed_usd_cents=$3,received_usd_cents=$4 WHERE id=$1 AND archived_at IS NULL RETURNING name`, id, v.State, v.BilledCents, v.ReceivedCents).Scan(&name)
	if err != nil {
		s.internalError(w, r, "update billing state", err)
		return
	}
	if v.Reference != "" {
		if s.app.Env == nil || s.app.Env.MailOff {
			s.writeError(w, r, 503, "mail_unavailable", "Payment notification is pending.")
			return
		}
		amount := fmt.Sprintf("%d sats", v.Amount)
		if v.Rail == "mercury" {
			amount = fmt.Sprintf("$%d.%02d USD", v.Amount/100, v.Amount%100)
		}
		message := fmt.Sprintf("Payment received for %s, invoice %s.\n%s via %s.\nSponsorship billing status: %s.\nhttps://accounts.btcpp.dev/?view=sponsorships", name, v.Invoice, amount, v.Rail, v.State)
		err = emails.ComposeAndSendMail(s.app, &emails.Mail{Email: "sponsor@btcpp.dev", Title: "Sponsor payment received · " + v.Invoice, JobKey: "sponsor-payment:" + id + ":" + v.Reference, TextBody: []byte(message), HTMLBody: []byte("<pre>" + html.EscapeString(message) + "</pre>"), SendAt: time.Now()})
		if err != nil {
			s.internalError(w, r, "queue sponsor payment notification", err)
			return
		}
	}
	s.writePrivate(w, r, 200, map[string]bool{"ok": true})
}
