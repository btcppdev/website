package getters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrInsiderTipConflict = errors.New("tip request conflicts with an existing attempt")
var ErrInsiderTipRejected = errors.New("OpenNode rejected the invoice request")
var insiderTipSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,199}$`)

type InsiderTipAuthor struct {
	PersonID string `json:"person_id"`
	Name     string `json:"name"`
}
type InsiderTipRequest struct {
	Funding         bool                  `json:"funding,omitempty"`
	ContributorID   string                `json:"contributor_id,omitempty"`
	PublicationID   string                `json:"publication_id"`
	PublicationSlug string                `json:"publication_slug"`
	CanonicalURL    string                `json:"canonical_url"`
	Title           string                `json:"title"`
	AmountSats      int64                 `json:"amount_sats"`
	Authors         []InsiderTipAuthor    `json:"authors"`
	Allocation      *InsiderTipAllocation `json:"allocation,omitempty"`
}
type InsiderTip struct {
	FundingAmountCents *int64                `json:"funding_amount_cents,omitempty"`
	FundingStatus      string                `json:"funding_status,omitempty"`
	ID                 string                `json:"id"`
	AmountSats         int64                 `json:"amount_sats"`
	PaymentRequest     string                `json:"payment_request,omitempty"`
	ExpiresAt          *time.Time            `json:"expires_at,omitempty"`
	Status             string                `json:"status"`
	ChargeID           string                `json:"-"`
	RequestDigest      string                `json:"-"`
	Allocation         *InsiderTipAllocation `json:"-"`
	AuthorPoolBPS      int                   `json:"author_pool_bps"`
}

func ValidateInsiderTip(in InsiderTipRequest, key string, production bool) error {
	if id, err := uuid.Parse(in.PublicationID); err != nil || id.String() != in.PublicationID {
		return errors.New("invalid publication ID")
	}
	if !insiderTipSlug.MatchString(in.PublicationSlug) || len(in.Title) > 1000 || strings.TrimSpace(in.Title) == "" || in.AmountSats < 21 || in.AmountSats > 1000000 || len(in.Authors) == 0 || len(in.Authors) > 20 || len(key) == 0 || len(key) > 200 {
		return errors.New("invalid tip request")
	}
	u, err := url.Parse(in.CanonicalURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/p/"+in.PublicationSlug {
		return errors.New("invalid article URL")
	}
	allowed := u.Scheme == "https" && (u.Host == "beta.btcpp.dev" || u.Host == "insider.btcpp.dev")
	if !production && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		allowed = true
	}
	if !allowed {
		return errors.New("article URL is not on Insider")
	}
	seen := map[string]bool{}
	for _, a := range in.Authors {
		id, err := uuid.Parse(a.PersonID)
		if err != nil || id.String() != a.PersonID || seen[a.PersonID] || strings.TrimSpace(a.Name) == "" || len(a.Name) > 300 {
			return errors.New("invalid linked author")
		}
		seen[a.PersonID] = true
	}
	if in.ContributorID != "" {
		if id, err := uuid.Parse(in.ContributorID); !in.Funding || err != nil || id.String() != in.ContributorID {
			return errors.New("invalid contributor ID")
		}
	}
	return validateInsiderTipAllocation(in)
}

const insiderTipColumns = `id::text,amount_sats,invoice,expires_at,status,coalesce(charge_id,''),request_digest,allocation`

func scanInsiderTip(row pgx.Row) (*InsiderTip, error) {
	t := new(InsiderTip)
	var allocation []byte
	err := row.Scan(&t.ID, &t.AmountSats, &t.PaymentRequest, &t.ExpiresAt, &t.Status, &t.ChargeID, &t.RequestDigest, &allocation)
	if err == nil && len(allocation) > 0 {
		err = json.Unmarshal(allocation, &t.Allocation)
		if t.Allocation != nil {
			t.AuthorPoolBPS = t.Allocation.PoolBPS
		}
	}
	return t, err
}
func GetInsiderTip(ctx context.Context, app *config.AppContext, id string) (*InsiderTip, error) {
	tip, err := scanInsiderTip(app.DB.QueryRow(ctx, `SELECT `+insiderTipColumns+` FROM insider_article_tips WHERE id=$1`, id))
	if err == nil {
		err = loadInsiderTipFunding(ctx, app, tip)
	}
	return tip, err
}
func tipDigest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// The database claims the request before the external call. An uncertain charge
// creation is never retried with a second provider invoice for the same key.
func BeginInsiderTip(ctx context.Context, app *config.AppContext, in InsiderTipRequest, key string) (*InsiderTip, bool, error) {
	if err := ValidateInsiderTip(in, key, app.Env.Prod); err != nil {
		return nil, false, err
	}
	// An existing attempt retains its original allocation even after an editor
	// changes the policy. Only article/payment identity is compared on replay.
	identity := in
	identity.Allocation = nil
	identity.ContributorID = "" // Invoice identity and its original contributor survive sign-in changes.
	payload, _ := json.Marshal(identity)
	digest := tipDigest(payload)
	keyHash := tipDigest([]byte(key))
	if existing, err := scanInsiderTip(app.DB.QueryRow(ctx, `SELECT `+insiderTipColumns+` FROM insider_article_tips WHERE request_key_hash=$1`, keyHash)); err == nil {
		if existing.RequestDigest != digest {
			return nil, false, ErrInsiderTipConflict
		}
		return existing, false, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	var funding insiderTipFundingQuote
	if in.Funding {
		var err error
		funding, err = quoteInsiderTipFunding(ctx, app, in.AmountSats)
		if err != nil {
			return nil, false, err
		}
	}
	if in.Allocation == nil {
		in.Allocation = defaultInsiderTipAllocation(in)
	}
	allocation, _ := json.Marshal(in.Allocation)
	authors, _ := json.Marshal(in.Authors)
	ids := make([]string, 0, len(in.Authors))
	for _, a := range in.Authors {
		ids = append(ids, a.PersonID)
	}
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM people WHERE id=ANY($1::uuid[]) AND NOT is_deleted_account`, ids).Scan(&count); err != nil {
		return nil, false, err
	}
	if count != len(ids) {
		return nil, false, errors.New("author is missing or deleted")
	}
	tip, err := scanInsiderTip(tx.QueryRow(ctx, `INSERT INTO insider_article_tips(request_key_hash,request_digest,publication_id,publication_slug,canonical_url,title,authors,amount_sats,allocation)
	 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT(request_key_hash) DO NOTHING RETURNING `+insiderTipColumns, keyHash, digest, in.PublicationID, in.PublicationSlug, in.CanonicalURL, in.Title, authors, in.AmountSats, allocation))
	created := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		tip, err = scanInsiderTip(tx.QueryRow(ctx, `SELECT `+insiderTipColumns+` FROM insider_article_tips WHERE request_key_hash=$1`, keyHash))
	}
	if err != nil {
		return nil, false, err
	}
	if tip.RequestDigest != digest {
		return nil, false, ErrInsiderTipConflict
	}
	if created && in.Funding {
		if in.ContributorID != "" {
			var exists bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM people WHERE id=$1::uuid AND NOT is_deleted_account)`, in.ContributorID).Scan(&exists); err != nil {
				return nil, false, err
			}
			if !exists {
				return nil, false, errors.New("contributor is missing or deleted")
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO insider_tip_funding(tip_id,contributor_id,amount_cents,rate_usd,quoted_at) VALUES($1,$2,$3,$4::numeric,$5)`, tip.ID, in.ContributorID, funding.Cents, funding.Rate, funding.QuotedAt); err != nil {
			return nil, false, err
		}
	}
	return tip, created, tx.Commit(ctx)
}

func CreateInsiderTipCharge(ctx context.Context, app *config.AppContext, t *InsiderTip) error {
	request := posChargeRequest{Amount: t.AmountSats, Description: "bitcoin++ Insider article tip", OrderID: t.ID, CallbackURL: strings.TrimRight(app.Env.GetURI(), "/") + "/callback/opennode-insider-tip/" + t.ID, TTL: insiderOpenNodeInvoiceTTLMinutes}
	var result types.OpenNodeResponse
	if err := insiderTipOpenNode(ctx, app, http.MethodPost, "/v1/charges", request, &result); err != nil {
		if errors.Is(err, ErrInsiderTipRejected) {
			_, _ = app.DB.Exec(ctx, `UPDATE insider_article_tips SET status='failed' WHERE id=$1 AND status='creating' AND charge_id IS NULL`, t.ID)
		}
		return err
	}
	p := result.Data
	if p == nil || p.OrderID != t.ID || p.Amount != uint64(t.AmountSats) || !tipChargeID(p.ID) || !tipInvoiceValid(p.LNInvoice.Invoice) || p.LNInvoice.ExpiresAt > 1<<63-1 || !time.Unix(int64(p.LNInvoice.ExpiresAt), 0).After(time.Now()) {
		return errors.New("OpenNode returned a mismatched tip invoice")
	}
	tag, err := app.DB.Exec(ctx, `UPDATE insider_article_tips SET charge_id=$2,invoice=$3,expires_at=$4,status=CASE WHEN status='creating' THEN 'unpaid' ELSE status END
	 WHERE id=$1 AND (charge_id IS NULL OR charge_id=$2) AND amount_sats=$5`, t.ID, p.ID, p.LNInvoice.Invoice, time.Unix(int64(p.LNInvoice.ExpiresAt), 0), t.AmountSats)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrInsiderTipConflict
	}
	return err
}
func tipChargeID(id string) bool { u, e := uuid.Parse(id); return e == nil && u.String() == id }
func tipInvoiceValid(s string) bool {
	if len(s) < 10 || len(s) > 10000 || !strings.HasPrefix(strings.ToLower(s), "lnbc") && !strings.HasPrefix(strings.ToLower(s), "lntb") && !strings.HasPrefix(strings.ToLower(s), "lnbcrt") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

type InsiderTipCharge struct {
	ID        string                         `json:"id"`
	OrderID   string                         `json:"order_id"`
	Status    string                         `json:"status"`
	Price     int64                          `json:"price"`
	Amount    int64                          `json:"amount"`
	Currency  string                         `json:"currency"`
	Missing   *int64                         `json:"missing_amt,omitempty"`
	Fee       *int64                         `json:"fee,omitempty"`
	Overpaid  *int64                         `json:"overpaid_by,omitempty"`
	LNInvoice types.OpenNodeLightningInvoice `json:"lightning_invoice"`
}

func ReconcileInsiderTip(ctx context.Context, app *config.AppContext, id, chargeID string) error {
	if !tipChargeID(id) || !tipChargeID(chargeID) {
		return ErrInsiderTipConflict
	}
	var response struct {
		Data InsiderTipCharge `json:"data"`
	}
	if err := insiderTipOpenNode(ctx, app, http.MethodGet, "/v2/charge/"+chargeID, nil, &response); err != nil {
		return err
	}
	if response.Data.ID != chargeID {
		return ErrInsiderTipConflict
	}
	return applyInsiderTipCharge(ctx, app, id, response.Data)
}

func applyInsiderTipCharge(ctx context.Context, app *config.AppContext, id string, p InsiderTipCharge) error {
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	t, err := scanInsiderTip(tx.QueryRow(ctx, `SELECT `+insiderTipColumns+` FROM insider_article_tips WHERE id=$1 FOR UPDATE`, id))
	if err != nil {
		return err
	}
	price := p.Price
	if price == 0 {
		price = p.Amount
	}
	if !tipChargeID(p.ID) || p.OrderID != t.ID || t.ChargeID != "" && t.ChargeID != p.ID || price != t.AmountSats || p.Price != 0 && p.Amount != 0 && p.Price != p.Amount || p.Currency != "" && p.Currency != "BTC" {
		return ErrInsiderTipConflict
	}
	for _, value := range []*int64{p.Missing, p.Fee, p.Overpaid} {
		if value != nil && (*value < 0 || *value > 2_100_000_000_000_000) {
			return ErrInsiderTipConflict
		}
	}
	if p.Status == "paid" && p.Missing != nil && *p.Missing != 0 {
		return ErrInsiderTipConflict
	}
	status := p.Status
	switch status {
	case "unpaid", "paid", "expired", "failed", "refunded":
	case "processing", "underpaid":
		status = "unpaid"
	default:
		return errors.New("unknown tip payment status")
	}
	// Out-of-order unpaid/expiry observations never undo a recorded settlement.
	if t.Status == "refunded" || t.Status == "paid" && status != "refunded" {
		status = t.Status
	}
	// A callback can arrive after a lost create response. Recover its invoice
	// from authenticated charge details so the reader can resume checkout.
	invoice, expiresAt := t.PaymentRequest, t.ExpiresAt
	if invoice == "" && tipInvoiceValid(p.LNInvoice.Invoice) && p.LNInvoice.ExpiresAt > 0 && p.LNInvoice.ExpiresAt <= 1<<63-1 {
		invoice = p.LNInvoice.Invoice
		expires := time.Unix(int64(p.LNInvoice.ExpiresAt), 0)
		expiresAt = &expires
	}
	if status == "unpaid" && (invoice == "" || expiresAt == nil) {
		status = "creating"
	}
	evidence, _ := json.Marshal(p)
	if _, err = tx.Exec(ctx, `INSERT INTO insider_article_tip_events(tip_id,evidence_digest,evidence) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, t.ID, tipDigest(evidence), evidence); err != nil {
		return err
	}
	if status == "paid" && t.Allocation != nil {
		for _, author := range t.Allocation.Authors {
			if _, err = tx.Exec(ctx, `INSERT INTO insider_tip_author_earnings(tip_id,person_id,kind,amount_sats) VALUES($1,$2,'accrual',$3) ON CONFLICT DO NOTHING`, t.ID, author.PersonID, author.AmountSats); err != nil {
				return err
			}
		}
	}
	if status == "refunded" {
		if _, err = tx.Exec(ctx, `INSERT INTO insider_tip_author_earnings(tip_id,person_id,kind,amount_sats) SELECT tip_id,person_id,'reversal',-amount_sats FROM insider_tip_author_earnings WHERE tip_id=$1 AND kind='accrual' ON CONFLICT DO NOTHING`, t.ID); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE insider_article_tips SET charge_id=$2,status=$3,checked_at=now(),paid_at=CASE WHEN $3='paid' THEN coalesce(paid_at,now()) ELSE paid_at END,invoice=$4,expires_at=$5 WHERE id=$1`, t.ID, p.ID, status, invoice, expiresAt)
	if err != nil {
		return err
	}
	// Persist the delivery facts in the same transaction as author accruals.
	if status == "paid" {
		_, err = tx.Exec(ctx, `UPDATE insider_tip_funding SET settled_at=coalesce(settled_at,now()) WHERE tip_id=$1`, t.ID)
	} else if status == "refunded" {
		_, err = tx.Exec(ctx, `UPDATE insider_tip_funding SET reversed_at=coalesce(reversed_at,now()) WHERE tip_id=$1 AND settled_at IS NOT NULL`, t.ID)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func ReconcileDueInsiderTips(ctx context.Context, app *config.AppContext) error {
	rows, err := app.DB.Query(ctx, `SELECT id::text,charge_id FROM insider_article_tips WHERE charge_id IS NOT NULL AND status IN ('creating','unpaid','expired') AND created_at>now()-interval '7 days' AND (checked_at IS NULL OR checked_at<now()-interval '1 minute') ORDER BY checked_at NULLS FIRST,created_at LIMIT 20`)
	if err != nil {
		return err
	}
	var ids [][2]string
	for rows.Next() {
		var id [2]string
		if err = rows.Scan(&id[0], &id[1]); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err = ReconcileInsiderTip(ctx, app, id[0], id[1]); err != nil {
			failures = append(failures, err)
			// Back off this attempt without starving the rest of the batch.
			_, _ = app.DB.Exec(ctx, `UPDATE insider_article_tips SET checked_at=now() WHERE id=$1`, id[0])
		}
	}
	return errors.Join(failures...)
}

func insiderTipOpenNode(ctx context.Context, app *config.AppContext, method, path string, in, out any) error {
	u, err := url.Parse(app.Env.OpenNode.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || app.Env.OpenNode.Key == "" || u.Scheme != "https" && (app.Env.Prod || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost")) {
		return errors.New("OpenNode is not configured")
	}
	u.Path, u.RawPath = path, ""
	var body io.Reader
	if in != nil {
		data, e := json.Marshal(in)
		if e != nil {
			return e
		}
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", app.Env.OpenNode.Key)
	req.Header.Set("Content-Type", "application/json")
	client := *openNodeHTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if method == http.MethodPost && (res.StatusCode == 400 || res.StatusCode == 401 || res.StatusCode == 403 || res.StatusCode == 404 || res.StatusCode == 422) {
			return fmt.Errorf("%w: HTTP %d", ErrInsiderTipRejected, res.StatusCode)
		}
		return fmt.Errorf("OpenNode HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil {
		return err
	}
	if len(data) > 1<<20 {
		return errors.New("OpenNode response too large")
	}
	return json.Unmarshal(data, out)
}
