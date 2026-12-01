package getters

import (
	"testing"
)

func TestEventTrackArtworkPersistence(t *testing.T) {
	app := postgresSmokeContext(t)
	conf, _ := insertSmokeConference(t, app)
	other, _ := insertSmokeConference(t, app)
	catalog, err := ListTrackDefinitions(app)
	if err != nil {
		t.Fatal(err)
	}
	art := "/static/img/tracks/security.svg"
	in := EventTrackInput{TrackID: catalog[0].ID, Name: "Security", Description: "Keep this writing", Color: "#DB7900", Status: "published", SponsorAvailability: "open", ArtworkURL: &art}
	id, err := SaveEventTrack(app, conf, in)
	if err != nil {
		t.Fatal(err)
	}
	sibling := in
	sibling.ArtworkURL = nil
	if _, err = SaveEventTrack(app, other, sibling); err != nil {
		t.Fatal(err)
	}
	in.ID = id
	in.Revision = 1
	in.ArtworkURL = nil
	in.Name = "Security renamed"
	if _, err = SaveEventTrack(app, conf, in); err != nil {
		t.Fatal(err)
	}
	tracks, err := ListEventTracks(app, conf)
	if err != nil {
		t.Fatal(err)
	}
	if tracks[0].ArtworkURL != art || tracks[0].Description != in.Description {
		t.Fatal("legacy save lost artwork or writing")
	}
	siblings, err := ListEventTracks(app, other)
	if err != nil {
		t.Fatal(err)
	}
	if siblings[0].ArtworkURL != "" {
		t.Fatal("override leaked across events")
	}
	empty := ""
	in.ArtworkURL = &empty
	if _, err = SaveEventTrack(app, conf, in); err == nil {
		t.Fatal("stale artwork update succeeded")
	}
	in.Revision = 2
	if _, err = SaveEventTrack(app, conf, in); err != nil {
		t.Fatal(err)
	}
	tracks, err = ListEventTracks(app, conf)
	if err != nil {
		t.Fatal(err)
	}
	if tracks[0].ArtworkURL != "" || tracks[0].Revision != 3 {
		t.Fatal("reset did not restore default")
	}
}
func TestEventTrackArtworkInput(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"", true}, {"/static/img/tracks/security.svg", true}, {"https://images.example.test/events/example/tracks/image.svg", true},
		{"javascript:alert(1)", false}, {"data:image/svg+xml,x", false}, {"//other.test/test.svg", false}, {"file:///tmp/test.svg", false}, {"/admin/setup", false}, {"https://user:pass@other.test/x", false},
	} {
		in := EventTrackInput{Name: "Security", Color: "#DB7900", Status: "draft", SponsorAvailability: "open", ArtworkURL: &tc.url}
		_, err := NormalizeEventTrackInput(in)
		if (err == nil) != tc.valid {
			t.Fatalf("%s: %v", tc.url, err)
		}
	}
}
