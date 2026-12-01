package getters

import (
	"context"
	"testing"

	"btcpp-web/internal/types"
)

func TestEventTracksLifecycleAndBoundaries(t *testing.T) {
	app := postgresSmokeContext(t)
	c := context.Background()
	conf, tag := insertSmokeConference(t, app)
	other, otherTag := insertSmokeConference(t, app)
	person := insertSmokePerson(t, app, "track-member-"+postgresSmokeSuffix())
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string, args ...any) { t.Helper(); _, err := app.DB.Exec(c, sql, args...); must(err) }
	exec(`UPDATE conferences SET start_date=now()+interval '60 days',end_date=now()+interval '62 days' WHERE id=$1`, conf)
	catalog, err := ListTrackDefinitions(app)
	must(err)
	if len(catalog) == 0 {
		t.Fatal("missing reusable tracks")
	}
	in := EventTrackInput{TrackID: catalog[0].ID, Name: "Track one", Description: "Local programming", Color: "#DB7900", Status: "published", SponsorAvailability: "open"}
	id, err := SaveEventTrack(app, conf, in)
	must(err)
	in.ID = id
	in.Revision = 1
	if _, err = SaveEventTrack(app, conf, EventTrackInput{TrackID: in.TrackID, Name: in.Name, Color: in.Color, Status: in.Status, SponsorAvailability: "open"}); err == nil {
		t.Fatal("duplicate event track accepted")
	}
	var member string
	must(app.DB.QueryRow(c, `INSERT INTO event_team_members(conference_id,person_id,email,name,role,accepted_at) VALUES($1,$2,'track@example.test','Committee member','steering',now()) RETURNING id::text`, conf, person).Scan(&member))
	in.Members = []types.TrackMember{{MemberID: member, Lead: true}}
	_, err = SaveEventTrack(app, conf, in)
	must(err)
	if _, err = SaveEventTrack(app, conf, in); err == nil {
		t.Fatal("stale save accepted")
	}
	in.Revision = 2
	foreign := in
	foreign.ID = ""
	foreign.Revision = 0
	if _, err = SaveEventTrack(app, other, foreign); err == nil {
		t.Fatal("cross-event committee accepted")
	}
	tracks, err := ListEventTracks(app, conf)
	must(err)
	if len(tracks) != 1 || !tracks[0].OpenForSponsor() || len(tracks[0].Members) != 1 || !tracks[0].Members[0].Lead {
		t.Fatalf("bad track: %+v", tracks)
	}
	proposal, err := CreateProposal(app, ProposalInput{ScheduleForTag: tag, Title: "Tracked session", TalkType: "Talk", Status: "Accepted", DesiredDuration: 30, AvailDuration: 30})
	must(err)
	otherProposal, err := CreateProposal(app, ProposalInput{ScheduleForTag: otherTag, Title: "Other session", TalkType: "Talk", Status: "Applied", DesiredDuration: 30, AvailDuration: 30})
	must(err)
	if err = AssignEventTrack(app, conf, id, "sessions", []string{proposal, otherProposal}); err == nil {
		t.Fatal("mixed-event batch accepted")
	}
	var assigned string
	must(app.DB.QueryRow(c, `SELECT coalesce(event_track_id::text,'') FROM proposals WHERE id=$1`, proposal).Scan(&assigned))
	if assigned != "" {
		t.Fatal("partial batch committed")
	}
	must(AssignEventTrack(app, conf, id, "sessions", []string{proposal, proposal}))
	talkID, err := CreateConfTalk(app, ConfTalkInput{ProposalID: proposal, ConfTag: tag})
	must(err)
	talk, err := GetTalk(app, talkID)
	must(err)
	if talk.Track == nil || talk.Track.ID != id {
		t.Fatal("scheduling lost track")
	}
	must(UpdateProposal(app, proposal, ProposalInput{Title: "Renamed session"}))
	talk, err = GetTalk(app, talkID)
	must(err)
	if talk.Track == nil || talk.Track.ID != id {
		t.Fatal("legacy content edit lost track")
	}
	in.Status = "draft"
	_, err = SaveEventTrack(app, conf, in)
	must(err)
	committee, err := ListConferenceCommittee(app, conf)
	must(err)
	if len(committee) != 1 || committee[0].Track != "" || len(committee[0].Tracks) != 0 {
		t.Fatalf("draft track leaked through committee: %+v", committee)
	}

	var org, sponsor string
	must(app.DB.QueryRow(c, `INSERT INTO organizations(name,logo_light_url) VALUES('Track sponsor fixture','https://example.test/logo.svg') RETURNING id::text`).Scan(&org))
	must(app.DB.QueryRow(c, `INSERT INTO sponsorships(organization_id,name,level,status) VALUES($1,'Track agreement','Gold','Pending') RETURNING id::text`, org).Scan(&sponsor))
	t.Cleanup(func() {
		app.DB.Exec(c, `UPDATE event_tracks SET sponsorship_id=NULL WHERE sponsorship_id=$1`, sponsor)
		app.DB.Exec(c, `DELETE FROM sponsorships WHERE id=$1`, sponsor)
		app.DB.Exec(c, `DELETE FROM organizations WHERE id=$1`, org)
	})
	exec(`INSERT INTO sponsorships_conferences(sponsorship_id,conference_id) VALUES($1,$2)`, sponsor, conf)
	if err = AssignTrackSponsorAcrossEvents(app, in.TrackID, sponsor, []string{conf, other}); err == nil {
		t.Fatal("agreement assigned to uncovered event")
	}
	tracks, err = ListEventTracks(app, conf)
	must(err)
	if tracks[0].SponsorshipID != "" {
		t.Fatal("partial sponsor assignment committed")
	}
	exec(`INSERT INTO sponsorships_conferences(sponsorship_id,conference_id) VALUES($1,$2)`, sponsor, other)
	must(AssignTrackSponsorAcrossEvents(app, in.TrackID, sponsor, []string{conf, other}))
	tracks, err = ListEventTracks(app, conf)
	must(err)
	if tracks[0].Sponsor != nil || tracks[0].SponsorConfirmed || tracks[0].OpenForSponsor() || tracks[0].Description != "Local programming" || len(tracks[0].Members) != 1 {
		t.Fatalf("pending sponsor/publication mismatch: %+v", tracks[0])
	}
	others, err := ListEventTracks(app, other)
	must(err)
	if len(others) != 1 || others[0].Status != "draft" {
		t.Fatal("bulk assignment published a new track")
	}
	exec(`UPDATE sponsorships SET status='Committed' WHERE id=$1`, sponsor)
	tracks, err = ListEventTracks(app, conf)
	must(err)
	if !tracks[0].SponsorConfirmed || tracks[0].Sponsor == nil || tracks[0].SponsorLogo() != "https://example.test/logo.svg" {
		t.Fatal("confirmed sponsor missing")
	}
	in.Status = "published"
	in.Revision = tracks[0].Revision
	in.SponsorshipID = sponsor
	_, err = SaveEventTrack(app, conf, in)
	must(err)

	competition := createSmokeCompetition(t, app, CompetitionInput{ConferenceID: conf, Title: "Track hackathon"})
	exec(`INSERT INTO sponsorship_entitlements(sponsorship_id,conference_id,sponsor_award_limit) VALUES($1,$2,5)`, sponsor, conf)
	challengeInput := SponsorAwardProposalInput{SponsorshipID: sponsor, ConferenceID: conf, CompetitionID: competition, OrganizationID: org, SubmittedByPersonID: person, Title: "Track challenge", Description: "Build it", JudgingInstructions: "Working demos", MaxAwardees: 1, PrizeType: PrizeTypeSats, PrizeTitle: "Prize", PrizeValueText: "1000000", EventTrackID: &id}
	challenge, err := CreateSponsorAwardProposal(app, challengeInput)
	must(err)
	approved, err := ReviewSponsorAwardProposal(app, challenge.ID, competition, person, "approved", "")
	must(err)
	must(app.DB.QueryRow(c, `SELECT coalesce(event_track_id::text,'') FROM awards WHERE id=$1`, approved.AwardID).Scan(&assigned))
	if assigned != id {
		t.Fatal("approval lost challenge track")
	}
	challengeInput.EventTrackID = &others[0].ID
	if _, err = UpdateSponsorAwardProposal(app, challenge.ID, org, challengeInput); err == nil {
		t.Fatal("sponsor selected another event's track")
	}
	exec(`UPDATE event_tracks SET status='archived' WHERE id=$1`, id)
	challengeInput.EventTrackID = &id
	_, err = UpdateSponsorAwardProposal(app, challenge.ID, org, challengeInput)
	must(err)
	if _, err = CreateSponsorAwardProposal(app, challengeInput); err == nil {
		t.Fatal("new sponsor proposal selected archived track")
	}
	exec(`UPDATE event_tracks SET status='draft' WHERE id=$1`, id)
	if _, err = CreateSponsorAwardProposal(app, challengeInput); err == nil {
		t.Fatal("new sponsor proposal selected private track")
	}
	empty := ""
	challengeInput.EventTrackID = &empty
	_, err = UpdateSponsorAwardProposal(app, challenge.ID, org, challengeInput)
	must(err)
	must(app.DB.QueryRow(c, `SELECT coalesce(event_track_id::text,'') FROM awards WHERE id=$1`, approved.AwardID).Scan(&assigned))
	if assigned != "" {
		t.Fatal("sponsor clearing track did not reach live challenge")
	}
}

func TestNormalizeEventTrackRejectsInvalidInputs(t *testing.T) {
	base := EventTrackInput{Name: "Quantum", Color: "#DB7900", Status: "draft", SponsorAvailability: "open"}
	for _, change := range []func(*EventTrackInput){func(i *EventTrackInput) { i.Name = "" }, func(i *EventTrackInput) { i.Color = "red;display:none" }, func(i *EventTrackInput) { i.Status = "visible" }, func(i *EventTrackInput) { i.SponsorshipID = "bad" }} {
		in := base
		change(&in)
		if _, err := NormalizeEventTrackInput(in); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
}
