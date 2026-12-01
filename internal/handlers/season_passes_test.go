package handlers

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/emails"
	"btcpp-web/internal/types"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/auth"
	"btcpp-web/internal/eventplan"
	"btcpp-web/internal/seasonpass"
	"github.com/google/uuid"
)

func TestSeasonPassTemplates(t *testing.T) {
	app := antarcticaTestTemplates(t)
	for _, plan := range seasonpass.Plans() {
		p := &SeasonPassPage{Plans: seasonpass.Plans(), Offers: seasonpass.DefaultCatalog().VisiblePlans(), Plan: plan, Pass: &getters.SeasonPass{Plan: plan, Tier: plan.Key, Remaining: 3}, Email: "a@example.test", CSRF: "test", BitcoinCents: plan.PriceCents, CardCents: plan.PriceCents * 105 / 100, Terms: seasonpass.Terms}
		for _, name := range []string{"season_passes.tmpl", "season_pass_checkout.tmpl", "season_pass_terms.tmpl", "season_pass_dashboard.tmpl", "ticket_transfer.tmpl"} {
			var out bytes.Buffer
			if e := app.TemplateCache.ExecuteTemplate(&out, name, p); e != nil {
				t.Fatalf("%s/%s: %v", plan.Key, name, e)
			}
		}
	}
}

func TestSeasonTicketAttendeeDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, viewer        string
		version             int64
		buyer, wantDefaults bool
	}{
		{"new holder ticket", "holder", 0, true, true},
		{"saved holder ticket", "holder", 1, true, false},
		{"guest ticket", "holder", 1, false, false},
		{"transferred ticket", "recipient", 1, false, false},
		{"ticket link without holder login", "", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &types.TicketAttendeeDetails{OwnerPersonID: "holder", Name: "Ticket name", Version: tc.version, IsBuyer: tc.buyer, ProfileName: "Profile name", ProfileShirt: "ML", ProfileDiet: "vegan"}
			prefillTicketAttendeeDefaults([]*types.TicketAttendeeDetails{row}, tc.viewer)
			if row.Name != "Ticket name" {
				t.Fatal("existing attendee name changed")
			}
			if tc.wantDefaults {
				if row.TShirt != "ML" || row.Diet != "vegan" {
					t.Fatal("holder preferences missing", row)
				}
			} else if row.TShirt != "" || row.Diet != "" {
				t.Fatal("profile preferences copied to saved or guest ticket", row)
			}
		})
	}
}

func TestSeasonPassLifecycle(t *testing.T) {
	app := wizardTestApp(t)
	openHandlerSeasonCatalog(t, app)
	ctx := context.Background()
	suffix := uuid.NewString()
	person := func(label string) string {
		t.Helper()
		id, e := getters.CreateSpeaker(app, getters.SpeakerInput{Name: label, Email: label + suffix + "@example.test"})
		if e != nil {
			t.Fatal(e)
		}
		_, e = app.DB.Exec(ctx, `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, id)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	buyer := person("buyer")
	recipient := person("recipient")
	pay := func(tier string) (*getters.ServicePurchase, string) {
		t.Helper()
		purchase, e := getters.CreateSeasonPassPurchase(app, buyer, uuid.NewString(), tier, "stripe", seasonpass.TermsVersion)
		if e != nil {
			t.Fatal("purchase", e)
		}
		if e = getters.FulfillSeasonPassPurchase(app, purchase.OrderID); e == nil {
			t.Fatal("unpaid pass fulfilled")
		}
		a, e := getters.BeginServicePayment(app, buyer, purchase.OrderID)
		if e != nil {
			t.Fatal(e)
		}
		ref := "cs_test_" + uuid.NewString()
		if e = getters.BindServicePayment(app, a.ID, "stripe", ref); e != nil {
			t.Fatal(e)
		}
		order, e := getters.ServiceOrderForPerson(ctx, app, buyer, purchase.PublicID)
		if e != nil {
			t.Fatal(e)
		}
		payment := getters.VerifiedServicePayment{AttemptID: a.ID, Provider: "stripe", Reference: ref, EventID: "evt_" + uuid.NewString(), Currency: "USD", TotalCents: order.TotalCents, PaidAt: time.Now().UTC().Truncate(time.Second)}
		wrong := payment
		wrong.TotalCents--
		if e = getters.RecordServicePayment(app, wrong); e == nil {
			t.Fatal("underpayment accepted")
		}
		if e = getters.RecordServicePayment(app, payment); e != nil {
			t.Fatal(e)
		}
		if e = getters.FulfillSeasonPassPurchase(app, purchase.OrderID); e != nil {
			t.Fatal("fulfill", e)
		}
		if e = getters.RecordServicePayment(app, payment); e != nil {
			t.Fatal("payment replay", e)
		}
		if e = getters.FulfillSeasonPassPurchase(app, purchase.OrderID); e != nil {
			t.Fatal("fulfillment replay", e)
		}
		return purchase, a.ID
	}
	firstPurchase, _ := pay("seasonal")
	receipt, e := getters.ClaimServiceReceipt(ctx, app, firstPurchase.OrderID, time.Now().Add(time.Second))
	if e != nil || receipt.PersonID != buyer {
		t.Fatal("season receipt queue", e)
	}
	order, e := getters.ServiceOrderForPerson(ctx, app, buyer, firstPurchase.PublicID)
	if e != nil {
		t.Fatal(e)
	}
	mail, e := emails.ServiceReceiptMail(order, "buyer"+suffix+"@example.test", "http://127.0.0.1:8154")
	if e != nil || !strings.Contains(string(mail.HTMLBody), "/dashboard/passes") {
		t.Fatal("season receipt link", e)
	}
	credits, e := getters.PersonSeasonTickets(app, buyer)
	if e != nil || len(credits) != 3 {
		t.Fatal("expected exactly three credits", credits, e)
	}
	event := func(tag string, cap int) string {
		t.Helper()
		id, e := getters.CreatePlannedEvent(app, eventplan.Basics{Tag: tag + suffix[:8], Name: "Season test", Edition: "global", Timezone: "UTC"}, "")
		if e != nil {
			t.Fatal(e)
		}
		_, e = app.DB.Exec(ctx, `UPDATE conferences SET active=true,publication_status='published',start_date='2027-04-15',end_date='2027-04-17' WHERE id=$1`, id)
		if e != nil {
			t.Fatal(e)
		}
		_, e = app.DB.Exec(ctx, `INSERT INTO conference_tickets(conference_id,ticket_key,tier,max_count,sales_end_at,btc_price,usd_price,base_price,currency) VALUES($1,'standard','Standard',$2,'2027-04-01',300,330,300,'USD')`, id, cap)
		if e != nil {
			t.Fatal(e)
		}
		return id
	}
	conf := event("season-", 2)
	if _, e = getters.RedeemSeasonTicket(app, recipient, credits[0].ID, conf); e == nil {
		t.Fatal("foreign credit redeemed")
	}
	ref, e := getters.RedeemSeasonTicket(app, buyer, credits[0].ID, conf)
	if e != nil {
		t.Fatal("redeem", e)
	}
	again, e := getters.RedeemSeasonTicket(app, buyer, credits[0].ID, conf)
	if e != nil || again != ref {
		t.Fatal("redemption not idempotent", again, e)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, c := range credits[1:] {
		wg.Add(1)
		go func(credit string) {
			defer wg.Done()
			_, err := getters.RedeemSeasonTicket(app, buyer, credit, conf)
			errs <- err
		}(c.ID)
	}
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		}
	}
	if success != 1 {
		t.Fatal("last ticket concurrency", success)
	}
	excluded := event("antarctica-", 10)
	if _, e = getters.RedeemSeasonTicket(app, buyer, credits[0].ID, excluded); e == nil {
		t.Fatal("event changed after booking")
	}
	credits, _ = getters.PersonSeasonTickets(app, buyer)
	var unbooked string
	for _, c := range credits {
		if c.RegistrationID == "" {
			unbooked = c.ID
		}
	}
	if _, e = getters.RedeemSeasonTicket(app, buyer, unbooked, excluded); e == nil {
		t.Fatal("Antarctica admitted")
	}
	token, e := getters.CreateTicketTransfer(app, buyer, "", unbooked, "recipient"+suffix+"@example.test")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = getters.AcceptTicketTransfer(app, buyer, token); e == nil {
		t.Fatal("wrong transfer recipient")
	}
	if _, e = getters.AcceptTicketTransfer(app, recipient, token); e != nil {
		t.Fatal("credit transfer", e)
	}
	if _, e = getters.RedeemSeasonTicket(app, buyer, unbooked, conf); e == nil {
		t.Fatal("former owner redeemed credit")
	}
	token, e = getters.CreateTicketTransfer(app, buyer, ref, "", "recipient"+suffix+"@example.test")
	if e != nil {
		t.Fatal(e)
	}
	newRef, e := getters.AcceptTicketTransfer(app, recipient, token)
	if e != nil || newRef == ref {
		t.Fatal("event transfer", newRef, e)
	}
	var oldRevoked bool
	var sameConf bool
	app.DB.QueryRow(ctx, `SELECT revoked FROM registrations WHERE ref_id=$1`, ref).Scan(&oldRevoked)
	app.DB.QueryRow(ctx, `SELECT conference_id=$2 FROM registrations WHERE ref_id=$1`, newRef, conf).Scan(&sameConf)
	if !oldRevoked || !sameConf {
		t.Fatal("old QR live or event changed")
	}
	pay("all-season")
	p, e := getters.PersonSeasonPass(app, buyer)
	if e != nil || p.Plan.FriendTickets != 5 {
		t.Fatal(p, e)
	}
	pay("patron")
	p, e = getters.PersonSeasonPass(app, buyer)
	if e != nil || p.Plan.GuestTickets != 5 {
		t.Fatal(p, e)
	}
	var n int
	app.DB.QueryRow(ctx, `SELECT count(*) FROM season_ticket_credits WHERE pass_id=$1`, p.ID).Scan(&n)
	if n != 5 {
		t.Fatal("upgrade reset credits", n)
	}
	for i := 0; i < 8; i++ {
		if _, e = getters.CreateSeasonFriendCode(app, buyer); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = getters.CreateSeasonFriendCode(app, buyer); e == nil {
		t.Fatal("issued ninth friend code")
	}
	if _, e = getters.RedeemSeasonGuest(app, recipient, conf); e == nil {
		t.Fatal("non-holder used guest benefit")
	}
	other := event("season-next-", 20)
	if _, e = getters.RedeemSeasonGuest(app, buyer, other); e == nil {
		t.Fatal("unpaired guest")
	}
	credits, _ = getters.PersonSeasonTickets(app, buyer)
	for _, c := range credits {
		if c.RegistrationID == "" {
			if _, e = getters.RedeemSeasonTicket(app, buyer, c.ID, other); e != nil {
				t.Fatal(e)
			}
			break
		}
	}
	guest, e := getters.RedeemSeasonGuest(app, buyer, other)
	if e != nil {
		t.Fatal("guest", e)
	}
	replay, e := getters.RedeemSeasonGuest(app, buyer, other)
	if e != nil || guest != replay {
		t.Fatal("duplicate guest", e)
	}
	app.DB.QueryRow(ctx, `SELECT count(*) FROM season_guest_tickets WHERE pass_id=$1`, p.ID).Scan(&n)
	if n != 1 {
		t.Fatal("guest duplicate", n)
	}
	// An ordinary ticket can be transferred, but has no path into the season pool.
	if _, e = getters.RedeemSeasonTicket(app, recipient, newRef, other); e == nil {
		t.Fatal("ordinary event ticket became season credit")
	}
	// The fixed-year services do not begin early or extend beyond 2027.
	for _, check := range []struct {
		at   time.Time
		want int
	}{{time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), 0}, {time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), 1}, {time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC), 0}} {
		grants, err := getters.ActiveServiceEntitlements(app, buyer, check.at)
		if err != nil || len(grants) != check.want {
			t.Fatal("calendar-year alerts access", check.at, grants, err)
		}
	}
	// Concurrent checkouts can only reserve a single use of a +1 code.
	codes, err := getters.SeasonFriendCodes(app, buyer)
	if err != nil {
		t.Fatal(err)
	}
	_, discount, err := getters.CalcDiscount(app, other, codes[0].Code, 300, 1)
	if err != nil {
		t.Fatal(err)
	}
	otherConf, err := getters.GetConfByRef(app, other)
	if err != nil {
		t.Fatal(err)
	}
	reservations := make([]string, 2)
	for i := range reservations {
		reservations[i], err = getters.ReserveTickets(app, otherConf, otherConf.Tickets[0], 1, "friend@example.test", "stripe")
		if err != nil {
			t.Fatal(err)
		}
	}
	held := make(chan string, 2)
	for _, id := range reservations {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if err := getters.ReserveSeasonDiscounts(app, id, discount.Ref, 1); err == nil {
				held <- id
			}
		}(id)
	}
	wg.Wait()
	close(held)
	winner := ""
	n = 0
	for id := range held {
		winner = id
		n++
	}
	if n != 1 {
		t.Fatal("friend code concurrent holds", n)
	}
	if err = getters.ReleaseTicketReservation(app, winner, "stripe", ""); err != nil {
		t.Fatal(err)
	}
	for _, id := range reservations {
		if id != winner {
			if err = getters.ReserveSeasonDiscounts(app, id, discount.Ref, 1); err != nil {
				t.Fatal("released code unavailable", err)
			}
		}
	}
	if err = getters.ReserveSeasonDiscounts(app, reservations[1], discount.Ref, 2); err == nil {
		t.Fatal("multi-ticket friend discount accepted")
	}
	// A transferred +1 remains an event ticket and cannot issue another guest.
	token, err = getters.CreateTicketTransfer(app, buyer, guest, "", "recipient"+suffix+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = getters.AcceptTicketTransfer(app, recipient, token); err != nil {
		t.Fatal(err)
	}
	if _, err = getters.RedeemSeasonGuest(app, buyer, other); err == nil {
		t.Fatal("guest reused after transfer")
	}
	for i := 0; i < 2; i++ {
		if err = getters.RecordSeasonPickup(app, buyer, p.ID, other, "canvas"); err != nil {
			t.Fatal("pickup", err)
		}
	}
	if err = app.DB.QueryRow(ctx, `SELECT count(*) FROM season_benefit_pickups WHERE pass_id=$1`, p.ID).Scan(&n); err != nil || n != 1 {
		t.Fatal("duplicate pickup", n, err)
	}
	rows, rosterErr := getters.SeasonPassEventRoster(app, other)
	if rosterErr != nil || len(rows) != 1 || !rows[0].Canvas {
		t.Fatal("event pass roster", rows, rosterErr)
	}
	// Insider delivery retries safely and sends a revocation after eligibility ends.
	received := []bool{}
	fail := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/internal/benefits/season-pass" || r.Header.Get("Authorization") != "Bearer local-contract-secret" {
			t.Error("benefit request contract")
			w.WriteHeader(401)
			return
		}
		var payload struct {
			Active bool   `json:"active"`
			Person string `json:"person_id"`
			Season int    `json:"season"`
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Person != buyer || payload.Season != 2027 {
			t.Error("benefit payload")
		}
		if fail {
			w.WriteHeader(503)
			return
		}
		received = append(received, payload.Active)
		w.WriteHeader(204)
	}))
	defer server.Close()
	app.Env.InsiderFulfillmentEndpoint = server.URL + "/original-path"
	app.Env.InsiderFulfillmentToken = "local-contract-secret"
	if err = processSeasonBenefitDeliveryJob(ctx, app, server.Client(), p.ID); err == nil {
		t.Fatal("delivery failure ignored")
	}
	fail = false
	if _, err = app.DB.Exec(ctx, `UPDATE season_benefit_deliveries SET next_attempt_at=now() WHERE pass_id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err = processSeasonBenefitDeliveryJob(ctx, app, server.Client(), p.ID); err != nil {
		t.Fatal(err)
	}
	if err = processSeasonBenefitDeliveryJob(ctx, app, server.Client(), p.ID); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 || !received[0] {
		t.Fatal("duplicate delivery", received)
	}
	if _, err = app.DB.Exec(ctx, `UPDATE season_passes SET revoked_at=now() WHERE id=$1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err = processSeasonBenefitDeliveryJob(ctx, app, server.Client(), p.ID); err != nil {
		t.Fatal(err)
	}
	if err = app.DB.QueryRow(ctx, `SELECT count(*) FROM registrations r WHERE NOT r.revoked AND (r.id IN(SELECT registration_id FROM season_ticket_credits WHERE pass_id=$1) OR r.id IN(SELECT registration_id FROM season_guest_tickets WHERE pass_id=$1))`, p.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("revoked pass left valid event tickets", n, err)
	}
	if len(received) != 2 || received[1] {
		t.Fatal("missing revocation", received)
	}
	if ok, err := getters.HasSeasonBenefit(app, buyer, "antarctica", time.Now()); err != nil || ok {
		t.Fatal("revoked Patron discount", err)
	}

	// A replayed payment for a legacy ticket cannot reactivate its old QR after transfer.
	entry := &types.Entry{ID: "legacy-" + suffix, ConfRef: other, Email: "buyer" + suffix + "@example.test", Currency: "USD", Created: time.Now(), Items: []types.Item{{Type: "genpop", Total: 30000, Desc: "Standard"}}}
	if err = getters.AddTickets(app, entry, "stripe"); err != nil {
		t.Fatal(err)
	}
	legacyRef := types.UniqueID(entry.Email, entry.ID, 0)
	token, err = getters.CreateTicketTransfer(app, buyer, legacyRef, "", "recipient"+suffix+"@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = getters.AcceptTicketTransfer(app, recipient, token); err != nil {
		t.Fatal(err)
	}
	if err = getters.AddTickets(app, entry, "stripe"); err != nil {
		t.Fatal(err)
	}
	if err = app.DB.QueryRow(ctx, `SELECT revoked FROM registrations WHERE ref_id=$1`, legacyRef).Scan(&oldRevoked); err != nil || !oldRevoked {
		t.Fatal("legacy payment revived transferred ticket", err)
	}

	fmt.Println("season lifecycle verified", strings.Split(suffix, "-")[0])
}

func TestSeasonPassStripeWebhook(t *testing.T) {
	app := wizardTestApp(t)
	openHandlerSeasonCatalog(t, app)
	ctx := context.Background()
	buyer, e := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Card buyer", Email: "season-card-" + uuid.NewString() + "@example.test"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = app.DB.Exec(ctx, `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, buyer); e != nil {
		t.Fatal(e)
	}
	app.Env.StripeEndpointSec = "whsec_local_season_test"
	purchase, e := getters.CreateSeasonPassPurchase(app, buyer, uuid.NewString(), "seasonal", "stripe", seasonpass.TermsVersion)
	if e != nil {
		t.Fatal(e)
	}
	a, e := getters.BeginServicePayment(app, buyer, purchase.OrderID)
	if e != nil {
		t.Fatal(e)
	}
	send := func(kind string, amount int64, live, signed bool) int {
		t.Helper()
		stamp := time.Now().Unix()
		payload, _ := json.Marshal(map[string]any{"id": "evt_local_" + a.ID + kind, "object": "event", "type": kind, "created": stamp, "livemode": live, "data": map[string]any{"object": map[string]any{"id": "cs_test_" + a.ID, "object": "checkout.session", "mode": "payment", "livemode": live, "currency": "usd", "amount_total": amount, "payment_status": "paid", "metadata": map[string]string{"checkout-kind": "service", "service-attempt-id": a.ID, "service-order-id": purchase.OrderID}}}})
		req := httptest.NewRequest("POST", "/callback/stripe", bytes.NewReader(payload))
		if signed {
			mac := hmac.New(sha256.New, []byte(app.Env.StripeEndpointSec))
			fmt.Fprintf(mac, "%d.%s", stamp, payload)
			req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%x", stamp, mac.Sum(nil)))
		}
		w := httptest.NewRecorder()
		StripeCallback(w, req, app)
		return w.Code
	}
	if s := send("checkout.session.completed", 125895, false, false); s != 400 {
		t.Fatal("unsigned checkout", s)
	}
	if s := send("checkout.session.completed", 125894, false, true); s != 400 {
		t.Fatal("underpaid checkout", s)
	}
	if s := send("checkout.session.completed", 125895, true, true); s != 400 {
		t.Fatal("wrong live mode", s)
	}
	for i := 0; i < 2; i++ {
		if s := send("checkout.session.completed", 125895, false, true); s != 200 {
			t.Fatal("signed checkout", s)
		}
	}
	credits, e := getters.PersonSeasonTickets(app, buyer)
	if e != nil || len(credits) != 3 {
		t.Fatal("webhook did not issue one pass", credits, e)
	}
	// Expiry of an unpaid upgrade allows a fresh checkout without changing credits.
	purchase, e = getters.CreateSeasonPassPurchase(app, buyer, uuid.NewString(), "all-season", "stripe", seasonpass.TermsVersion)
	if e != nil {
		t.Fatal(e)
	}
	a, e = getters.BeginServicePayment(app, buyer, purchase.OrderID)
	if e != nil {
		t.Fatal(e)
	}
	if s := send("checkout.session.expired", 63000, false, true); s != 200 {
		t.Fatal("expiry callback", s)
	}
	if _, e = getters.CreateSeasonPassPurchase(app, buyer, uuid.NewString(), "all-season", "stripe", seasonpass.TermsVersion); e != nil {
		t.Fatal("expired checkout blocks retry", e)
	}
}

func TestSeasonPassRoutes(t *testing.T) {
	app := wizardTestApp(t)
	openHandlerSeasonCatalog(t, app)
	person, err := getters.CreateSpeaker(app, getters.SpeakerInput{Name: "Checkout browser", Email: "season-route-" + uuid.NewString() + "@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.DB.Exec(context.Background(), `UPDATE person_emails SET verified_at=now() WHERE person_id=$1`, person); err != nil {
		t.Fatal(err)
	}
	router, err := Routes(app)
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Session.LoadAndSave(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := auth.LoginPerson(app, r, person, auth.MethodEmailLink); err != nil {
			t.Fatal(err)
		}
		router.ServeHTTP(w, r)
	}))
	for _, path := range []string{"/passes", "/passes/terms", "/passes/checkout?tier=seasonal", "/dashboard/passes"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("route %s: %d %s", path, w.Code, w.Body.String())
		}
		if strings.HasPrefix(path, "/passes/checkout") && !strings.Contains(w.Body.String(), "$1258.95") {
			t.Fatal("season checkout was intercepted by event checkout")
		}
	}
	for _, path := range []string{"/passes/checkout", "/dashboard/passes", "/dashboard/ticket-transfer"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader("tier=seasonal")))
		if w.Code != 403 {
			t.Fatalf("missing CSRF at %s: %d", path, w.Code)
		}
	}
}

func TestSeasonPassSocialCardMetadata(t *testing.T) {
	app := antarcticaTestTemplates(t)
	card, err := loadSiteSocialCard(app, "passes", "")
	if err != nil {
		t.Fatal(err)
	}
	path := siteSocialCardPath("passes", "", card)
	page := &SeasonPassPage{Plans: seasonpass.Plans(), SocialCardURL: path}
	var output bytes.Buffer
	if err := app.TemplateCache.ExecuteTemplate(&output, "season_passes.tmpl", page); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`property="og:image" content="https://btcpp.dev` + path, `name="twitter:image" content="https://btcpp.dev` + path, `name="twitter:card" content="summary_large_image"`, `property="og:image:width" content="1200"`, `property="og:image:height" content="630"`} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing social metadata: %s", want)
		}
	}
}

func openHandlerSeasonCatalog(t *testing.T, app *config.AppContext) {
	t.Helper()
	old, e := getters.LoadSeasonCatalog(app)
	if e != nil {
		t.Fatal(e)
	}
	c := seasonpass.DefaultCatalog()
	c.Paused = false
	if e = getters.SaveSeasonCatalog(app, "", old.Revision, c, true); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		cur, e := getters.LoadSeasonCatalog(app)
		if e == nil {
			_ = getters.SaveSeasonCatalog(app, "", cur.Revision, old.Published, true)
			cur, _ = getters.LoadSeasonCatalog(app)
			_ = getters.SaveSeasonCatalog(app, "", cur.Revision, old.Draft, false)
		}
	})
}
