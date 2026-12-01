package types

// ConferenceCommitteeMember contains only the fields used by public event cards.
type ConferenceCommitteeMember struct {
	MemberID      string
	Tracks        []*EventTrack
	Speaker       *Speaker
	Track         string
	Organizations []*Org
	ProfileURL    string
}
