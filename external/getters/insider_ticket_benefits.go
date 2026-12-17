package getters

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/servicebilling"
	"btcpp-web/internal/types"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type InsiderTicketBenefit struct {
	Status string    `json:"status"`
	Code   string    `json:"code,omitempty"`
	EndsAt time.Time `json:"ends_at,omitempty"`
}

type InsiderDiscountBuyer struct {
	PersonID       string
	StandardTicket bool
}

func hasInsiderExcludedPass(app *config.AppContext, person string) (bool, error) {
	var exists bool
	err := app.DB.QueryRow(app.DatabaseContext(), `SELECT EXISTS(SELECT 1 FROM season_passes p WHERE p.person_id=$1 AND p.season>=extract(year FROM now() AT TIME ZONE 'UTC') AND `+validSeasonPassSQL+`)`, person).Scan(&exists)
	return exists, err
}

// Called from verified annual fulfillment and lazily for existing paid members.
// Issuance is idempotent; this lock does not reserve a ticket or a code use.
func IssueInsiderTicketBenefit(app *config.AppContext, attempt string) error {
	p, err := GetFulfillableServicePaymentContext(app, attempt)
	if errors.Is(err, ErrServicePayment) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.Quote.ProductCode != "insider.membership.annual" {
		return nil
	}
	start := p.PaidAt.UTC()
	_, end, err := servicebilling.ProductTerm(p.Quote.ProductCode, p.Quote.Provider, 1, start)
	if err != nil {
		return err
	}
	if p.Quote.RecurringInvoice {
		if p.Quote.PeriodStart == nil || p.Quote.PeriodEnd == nil {
			return ErrServicePayment
		}
		start, end = *p.Quote.PeriodStart, *p.Quote.PeriodEnd
	}
	if !end.After(time.Now()) || !end.After(start) {
		return nil
	}
	excluded, err := hasInsiderExcludedPass(app, p.PersonID)
	if err != nil {
		return err
	}
	if excluded {
		return nil
	}
	ctx := app.DatabaseContext()
	tx, err := app.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('insider-ticket:'||$1,0))`, p.PersonID); err != nil {
		return err
	}
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM insider_ticket_benefits WHERE purchase_id=$1 OR (person_id=$2 AND starts_at=$3 AND ends_at=$4))`, p.PurchaseID, p.PersonID, start, end).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return tx.Commit(ctx)
	}
	// Refund evidence can precede an order status update.
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM service_payment_refunds f JOIN service_payment_attempts a ON a.id=f.attempt_id WHERE a.purchase_id=$1)`, p.PurchaseID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	code := "INSIDER-" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:16])
	var discount string
	// The expression carries the ordinary one-use limit as well as the columns.
	err = tx.QueryRow(ctx, `INSERT INTO discounts(code_name,discount_expr,disc_type,amount,max_uses,valid_from,valid_until,insider_member_only) VALUES($1,'%50:1','%',50,1,$2,$3,true) RETURNING id::text`, code, start, end).Scan(&discount)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO insider_ticket_benefits(person_id,purchase_id,attempt_id,discount_id,starts_at,ends_at) VALUES($1,$2,$3,$4,$5,$6)`, p.PersonID, p.PurchaseID, attempt, discount, start, end)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func InsiderTicketBenefitForPerson(app *config.AppContext, person string) (*InsiderTicketBenefit, error) {
	if _, err := uuid.Parse(person); err != nil {
		return nil, ErrServiceBuyer
	}
	excluded, err := hasInsiderExcludedPass(app, person)
	if err != nil {
		return nil, err
	}
	if excluded {
		return &InsiderTicketBenefit{Status: "excluded"}, nil
	}
	rows, err := app.DB.Query(app.DatabaseContext(), `SELECT a.id::text FROM service_purchase_requests r JOIN service_payment_attempts a ON a.purchase_id=r.id JOIN shop_orders o ON o.id=r.order_id WHERE r.person_id=$1 AND r.quote_snapshot->>'product_code'='insider.membership.annual' AND a.settled_at IS NOT NULL AND o.status='paid' AND (a.settled_at>now()-interval '366 days' OR (r.quote_snapshot->>'period_end')::timestamptz>now()) ORDER BY a.settled_at DESC`, person)
	if err != nil {
		return nil, err
	}
	var attempts []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		attempts = append(attempts, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, id := range attempts {
		if err = IssueInsiderTicketBenefit(app, id); err != nil {
			return nil, err
		}
	}
	result := &InsiderTicketBenefit{Status: "none"}
	var attempt string
	var used bool
	var starts time.Time
	err = app.DB.QueryRow(app.DatabaseContext(), `SELECT d.code_name::text,b.starts_at,b.ends_at,d.uses_count>0,b.attempt_id::text FROM insider_ticket_benefits b JOIN discounts d ON d.id=b.discount_id WHERE b.person_id=$1 AND b.starts_at<=now() ORDER BY b.ends_at DESC LIMIT 1`, person).Scan(&result.Code, &starts, &result.EndsAt, &used, &attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	result.Status = "available"
	if used {
		result.Status = "used"
	} else if !result.EndsAt.After(time.Now()) {
		result.Status = "expired"
	} else if ok, err := insiderBenefitPaymentValid(app, attempt); err != nil {
		return nil, err
	} else if !ok {
		result.Status = "revoked"
	}
	if result.Status != "available" {
		result.Code = ""
	}
	return result, nil
}

func insiderBenefitPaymentValid(app *config.AppContext, attempt string) (bool, error) {
	p, err := GetFulfillableServicePaymentContext(app, attempt)
	if errors.Is(err, ErrServicePayment) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var refunded bool
	err = app.DB.QueryRow(app.DatabaseContext(), `SELECT EXISTS(SELECT 1 FROM service_payment_refunds f JOIN service_payment_attempts a ON a.id=f.attempt_id WHERE a.purchase_id=$1)`, p.PurchaseID).Scan(&refunded)
	return !refunded, err
}

// Ordinary discount validation remains unchanged. Personal Insider codes also
// require their owner, a current paid annual term and one standard event ticket.
func validateInsiderDiscount(app *config.AppContext, d *types.DiscountCode, conf string, count uint, buyers []InsiderDiscountBuyer) (bool, error) {
	if !d.InsiderBenefit {
		return false, nil
	}
	var person, attempt string
	var start, end time.Time
	err := app.DB.QueryRow(app.DatabaseContext(), `SELECT person_id::text,attempt_id::text,starts_at,ends_at FROM insider_ticket_benefits WHERE discount_id=$1`, d.Ref).Scan(&person, &attempt, &start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, fmt.Errorf("This Insider discount is no longer available.")
	}
	if err != nil {
		return false, err
	}
	denied := fmt.Errorf("This Insider code requires its member account and one eligible standard ticket.")
	if len(buyers) != 1 || buyers[0].PersonID != person || !buyers[0].StandardTicket || count != 1 || time.Now().Before(start) || !time.Now().Before(end) || d.UsesCount > 0 || d.DiscType != '%' || d.Amount != 50 || d.MaxUses != 1 {
		return true, denied
	}
	excluded, err := hasInsiderExcludedPass(app, person)
	if err != nil {
		return true, err
	}
	if excluded {
		return true, denied
	}
	paid, err := insiderBenefitPaymentValid(app, attempt)
	if err != nil {
		return true, err
	}
	if !paid {
		return true, denied
	}
	var eligible bool
	err = app.DB.QueryRow(app.DatabaseContext(), `SELECT EXISTS(SELECT 1 FROM conferences WHERE id::text=$1 AND active AND publication_status='published' AND tag NOT ILIKE '%antarctica%' AND end_date>=now())`, conf).Scan(&eligible)
	if err != nil {
		return true, err
	}
	if !eligible {
		return true, denied
	}
	return true, nil
}
