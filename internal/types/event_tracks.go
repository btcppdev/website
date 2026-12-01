package types

import "net/url"

type TrackDefinition struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}
type EventTrack struct {
	ID                  string        `json:"id"`
	ConferenceID        string        `json:"conference_id"`
	ConferenceTag       string        `json:"conference_tag"`
	ConferenceName      string        `json:"conference_name"`
	TrackID             string        `json:"track_id"`
	Slug                string        `json:"slug"`
	Name                string        `json:"name"`
	Description         string        `json:"description"`
	Color               string        `json:"color"`
	ArtworkURL          string        `json:"artwork_url"`
	SortOrder           int           `json:"sort_order"`
	Status              string        `json:"status"`
	SponsorshipID       string        `json:"sponsorship_id"`
	SponsorAvailability string        `json:"sponsor_availability"`
	Sponsor             *Org          `json:"sponsor,omitempty"`
	SponsorConfirmed    bool          `json:"sponsor_confirmed"`
	Revision            int64         `json:"revision"`
	Members             []TrackMember `json:"members"`
}
type TrackMember struct {
	MemberID string `json:"member_id"`
	Lead     bool   `json:"lead"`
}

// TrackArtwork preserves the illustrations and palette from the 2027 sponsor
// deck. Match the reusable track slug, so event-specific names can change.
type TrackArtwork struct {
	URL        string `json:"url"`
	Background string `json:"background"`
	Ink        string `json:"ink"`
}

// Artwork applies only this event's override, keeping other events unchanged.
func (t *EventTrack) Artwork() *TrackArtwork {
	if t == nil {
		return nil
	}
	art := t.DefaultArtwork()
	if t.ArtworkURL == "" {
		return art
	}
	if art == nil || t.ArtworkURL == "/static/img/tracks/security.svg" {
		art = &TrackArtwork{Background: "#29232e", Ink: "#c8b3f5"}
	}
	art.URL = t.ArtworkURL
	return art
}

func (t *EventTrack) DefaultArtwork() *TrackArtwork {
	if t == nil {
		return nil
	}
	var background, ink string
	switch t.Slug {
	case "quantum", "security":
		background, ink = "#29232e", "#c8b3f5"
	case "open-intelligence":
		background, ink = "#f5c400", "#242124"
	case "mining":
		background, ink = "#f6b9dc", "#513762"
	case "payments":
		background, ink = "#c8b3f5", "#242124"
	case "programmability":
		background, ink = "#67517c", "#fff8da"
	default:
		return nil
	}
	return &TrackArtwork{URL: "/static/img/tracks/" + t.Slug + ".svg", Background: background, Ink: ink}
}

func (t *EventTrack) Public() bool {
	return t != nil && (t.Status == "published" || t.Status == "archived")
}
func (t *EventTrack) URL() string {
	if t == nil {
		return ""
	}
	return "/" + url.PathEscape(t.ConferenceTag) + "/tracks/" + url.PathEscape(t.Slug)
}
func (t *EventTrack) InquiryURL() string {
	return "/sponsor?" + url.Values{"event": {t.ConferenceTag}, "track": {t.Slug}}.Encode()
}
func (t *EventTrack) OpenForSponsor() bool {
	return t != nil && t.Status == "published" && t.SponsorAvailability == "open" && t.SponsorshipID == ""
}
func (t *EventTrack) SponsorLogo() string {
	if t == nil || t.Sponsor == nil {
		return ""
	}
	if t.Sponsor.LogoLight != "" {
		return t.Sponsor.LogoLight
	}
	return t.Sponsor.LogoDark
}
