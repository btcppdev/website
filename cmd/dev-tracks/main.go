// dev-tracks adds track examples to the isolated dev-seed event.
package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"btcpp-web/external/getters"
	"btcpp-web/internal/config"
	"btcpp-web/internal/db"
	"btcpp-web/internal/envconfig"
	"btcpp-web/internal/types"
)

func main() {
	env, err := envconfig.Load(".env")
	check(err)
	u, err := url.Parse(env.DatabaseURL)
	check(err)
	if env.Prod || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") || !strings.HasSuffix(u.Path, "_dev") {
		log.Fatal("requires PROD=false and a loopback database ending in _dev")
	}
	c, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	pool, err := db.Open(c, env.DatabaseURL)
	check(err)
	defer pool.Close()
	app := &config.AppContext{Env: env, DB: pool, Err: log.Default(), Infos: log.Default()}
	conf, err := getters.GetConfByTag(app, "dev26")
	check(err)
	if conf == nil {
		log.Fatal("run cmd/dev-seed first")
	}
	_, err = pool.Exec(c, `UPDATE conferences SET start_date=date_trunc('day',now()+interval '90 days')+interval '9 hours',end_date=date_trunc('day',now()+interval '92 days')+interval '17 hours',date_desc='Local preview · upcoming event' WHERE id=$1`, conf.Ref)
	check(err)
	_, err = pool.Exec(c, `UPDATE competitions SET hacking_starts_at=now()+interval '90 days',hacking_ends_at=now()+interval '92 days',visibility='public' WHERE conference_id=$1`, conf.Ref)
	check(err)
	_, err = pool.Exec(c, `WITH shift AS (SELECT date_trunc('day',c.start_date)-date_trunc('day',min(t.scheduled_start)) AS delta FROM conferences c JOIN conf_talks t ON t.conference_id=c.id WHERE c.id=$1 GROUP BY c.start_date) UPDATE conf_talks SET scheduled_start=scheduled_start+shift.delta,scheduled_end=scheduled_end+shift.delta FROM shift WHERE conference_id=$1`, conf.Ref)
	check(err)
	team, err := getters.ListEventTeam(app, conf.Ref)
	check(err)
	if len(team) == 0 {
		check(getters.AddEventTeamMember(app, conf.Ref, "", getters.EventTeamMember{PersonID: "00000000-0000-4000-8000-000000000031", Role: "steering"}))
		team, err = getters.ListEventTeam(app, conf.Ref)
		check(err)
	}
	catalog, err := getters.ListTrackDefinitions(app)
	check(err)
	tracks, err := getters.ListEventTracks(app, conf.Ref)
	check(err)
	for index, t := range catalog {
		if strings.HasPrefix(t.Slug, "committee-") {
			continue
		}
		in := getters.EventTrackInput{TrackID: t.ID, Name: t.Name, Description: t.Description, Color: t.Color, SortOrder: index, Status: "published", SponsorAvailability: "open"}
		for _, old := range tracks {
			if old.TrackID == t.ID {
				in.ID = old.ID
				in.Revision = old.Revision
			}
		}
		if t.Slug == "mining" {
			in.SponsorshipID = "00000000-0000-4000-8000-000000000601"
			in.SponsorAvailability = "reserved"
		}
		if t.Slug == "open-intelligence" {
			in.SponsorAvailability = "reserved"
		}
		if t.Slug == "programmability" {
			in.Status = "draft"
		}
		if t.Slug == "payments" || t.Slug == "mining" {
			for _, m := range team {
				if m.Role == "steering" {
					in.Members = append(in.Members, types.TrackMember{MemberID: m.ID, Lead: true})
				}
			}
		}
		id, err := getters.SaveEventTrack(app, conf.Ref, in)
		check(err)
		if t.Slug == "payments" {
			check(getters.AssignEventTrack(app, conf.Ref, id, "sessions", []string{"00000000-0000-4000-8000-000000000303", "00000000-0000-4000-8000-000000000306"}))
			awards, err := getters.ListAwardsForCompetition(app, "00000000-0000-4000-8000-000000000b01")
			check(err)
			if len(awards) > 0 {
				check(getters.AssignEventTrack(app, conf.Ref, id, "challenges", []string{awards[0].ID}))
			}
		}
		if t.Slug == "mining" {
			check(getters.AssignEventTrack(app, conf.Ref, id, "sessions", []string{"00000000-0000-4000-8000-000000000301"}))
		}
	}
	fmt.Println("Track previews: " + env.GetURI() + "/dev26/tracks and /dev26/admin/setup?step=tracks")
}
func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
