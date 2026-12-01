package types

import "testing"

func TestEventTrackArtworkOverride(t *testing.T) {
	base := &EventTrack{Slug: "quantum", Name: "Security"}
	if base.Artwork().URL != "/static/img/tracks/quantum.svg" {
		t.Fatal("renaming replaced shared artwork")
	}
	changed := *base
	changed.ArtworkURL = "/static/img/tracks/security.svg"
	if changed.Artwork().URL != changed.ArtworkURL || base.Artwork().URL != "/static/img/tracks/quantum.svg" {
		t.Fatal("override leaked to shared theme")
	}
	changed.Slug = "custom"
	if changed.Artwork() == nil || changed.Artwork().URL != changed.ArtworkURL {
		t.Fatal("custom track lost uploaded artwork")
	}
	changed.ArtworkURL = ""
	if changed.Artwork() != nil {
		t.Fatal("custom track should have no default")
	}
	changed.Slug = "security"
	if changed.Artwork().URL != "/static/img/tracks/security.svg" {
		t.Fatal("new security theme lacks default")
	}
}
