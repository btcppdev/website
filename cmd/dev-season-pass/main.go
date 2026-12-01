// dev-season-pass populates an isolated local database; it never calls a payment provider.
package main

import (
	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/db"
	"btcpp-web/internal/envconfig"
	"btcpp-web/internal/seasonpass"
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"time"
)

func main() {
	env, err := envconfig.Load(".env")
	must(err)
	u, err := url.Parse(env.DatabaseURL)
	must(err)
	if env.Prod || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") || u.Path != "/btcpp_dashboard_dev" {
		log.Fatal("fixture requires PROD=false and the loopback btcpp_dashboard_dev database")
	}
	ctx := context.Background()
	pool, err := db.Open(ctx, env.DatabaseURL)
	must(err)
	defer pool.Close()
	app := &config.AppContext{DB: pool, Env: env, Err: log.New(os.Stderr, "", 0), Infos: log.New(os.Stdout, "", 0)}
	catalog, err := getters.LoadSeasonCatalog(app)
	must(err)
	draft := seasonpass.DefaultCatalog()
	draft.Paused = false
	must(getters.SaveSeasonCatalog(app, "", catalog.Revision, draft, true))
	const admin = "00000000-0000-4000-8000-000000000031"
	const conf = "00000000-0000-4000-8000-000000000001"
	_, err = pool.Exec(ctx, `UPDATE registrations SET person_id=$1,attendee_name='Dev Admin',attendee_is_buyer=true,attendee_tshirt='ML' WHERE email='dev-admin@example.test' AND person_id IS NULL`, admin)
	must(err)
	_, err = pool.Exec(ctx, `UPDATE conferences SET description='bitcoin++ Local preview, developer edition',start_date='2027-04-15 09:00:00+00',end_date='2027-04-17 18:00:00+00',date_desc='April 15–17, 2027',show_hackathon=true WHERE id=$1`, conf)
	must(err)
	_, err = pool.Exec(ctx, `UPDATE conference_tickets SET sales_end_at='2027-04-01 23:59:59+00' WHERE conference_id=$1`, conf)
	must(err)
	_, err = pool.Exec(ctx, `UPDATE conf_talks SET scheduled_start='2027-04-15'::date+scheduled_start::time,scheduled_end='2027-04-15'::date+scheduled_end::time WHERE conference_id=$1`, conf)
	must(err)
	// Give the admin a co-speaker slot without changing another speaker's ownership.
	_, err = pool.Exec(ctx, `INSERT INTO speaker_confs_conferences(speaker_conf_id,conference_id) VALUES('00000000-0000-4000-8000-000000000033',$1) ON CONFLICT DO NOTHING`, conf)
	must(err)
	_, err = pool.Exec(ctx, `INSERT INTO proposals_speaker_confs(proposal_id,speaker_conf_id) SELECT id,'00000000-0000-4000-8000-000000000033' FROM proposals WHERE conference_id=$1 AND status='Scheduled' ORDER BY id LIMIT 1 ON CONFLICT DO NOTHING`, conf)
	must(err)
	_, err = pool.Exec(ctx, `UPDATE discounts SET affiliate_person_id=$1 WHERE code_name='DEVADMIN15'`, admin)
	must(err)
	_, err = pool.Exec(ctx, `UPDATE conferences SET active=false,publication_status='draft' WHERE description='Season test'`)
	must(err)
	p, err := getters.PersonSeasonPass(app, admin)
	must(err)
	if p == nil {
		purchase, err := getters.CreateSeasonPassPurchase(app, admin, "dev-season-pass-patron-v1", "patron", "stripe", seasonpass.TermsVersion)
		must(err)
		attempt, err := getters.BeginServicePayment(app, admin, purchase.OrderID)
		must(err)
		reference := "cs_test_local_fixture_" + attempt.ID
		must(getters.BindServicePayment(app, attempt.ID, "stripe", reference))
		order, err := getters.ServiceOrderForPerson(ctx, app, admin, purchase.PublicID)
		must(err)
		must(getters.RecordServicePayment(app, getters.VerifiedServicePayment{AttemptID: attempt.ID, Provider: "stripe", Reference: reference, EventID: "evt_local_fixture_" + attempt.ID, Currency: "USD", TotalCents: order.TotalCents, PaidAt: time.Now().UTC().Truncate(time.Second)}))
		must(getters.FulfillSeasonPassPurchase(app, purchase.OrderID))
	}
	credits, err := getters.PersonSeasonTickets(app, admin)
	must(err)
	if len(credits) > 0 && credits[0].RegistrationID == "" {
		_, err = getters.RedeemSeasonTicket(app, admin, credits[0].ID, conf)
		must(err)
	}
	p, err = getters.PersonSeasonPass(app, admin)
	must(err)
	if p.FriendCodesIssued == 0 {
		_, err = getters.CreateSeasonFriendCode(app, admin)
		must(err)
	}
	fmt.Println("Local Patron pass ready: dev-admin@example.test at http://127.0.0.1:8154/dashboard")
}
func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
