package types

import "time"

type HackathonCompetition struct {
	ID                   string
	ConferenceID         string
	Title                string
	Description          string
	DescriptionFormat    string
	Visibility           string
	LifecycleOverride    string
	JudgingMode          string
	PublicGalleryEnabled bool
	AllowLateSubmissions bool
	PublicTablesEnabled  bool
	MaxTeamSize          *int
	// Legacy submission timestamps remain as a fallback while existing
	// competitions transition to conference schedule events.
	SubmissionsOpenAt     *time.Time
	SubmissionsCloseAt    *time.Time
	PublicGalleryAt       *time.Time
	HackingStartsAt       *time.Time
	HackingEndsAt         *time.Time
	JudgesMeetingAt       *time.Time
	ExpoStartsAt          *time.Time
	ExpoEndsAt            *time.Time
	ExpoJudgingStartsAt   *time.Time
	ExpoJudgingEndsAt     *time.Time
	FinalsStartsAt        *time.Time
	FinalsEndsAt          *time.Time
	FinalsJudgingStartsAt *time.Time
	FinalsJudgingEndsAt   *time.Time
	AwardsCeremonyAt      *time.Time
	ResultsFinalizedAt    *time.Time
	ResultsFinalizedBy    string
	ResultsFinalizedName  string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type CompetitionScheduleSegment struct {
	ID                     string
	CompetitionID          string
	ProposalID             string
	ConfTalkID             string
	SegmentType            string
	Title                  string
	DefaultDurationMinutes int
	Ordering               int
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type HackathonProject struct {
	ID                string
	CompetitionID     string
	CreatedByPersonID string
	Slug              string
	Title             string
	ShortDescription  string
	Description       string
	DescriptionFormat string
	ImageURL          string
	ImageURLs         []string
	GitHubURL         string
	DemoURL           string
	VideoURL          string
	SlidesURL         string
	DocsURL           string
	ProjectNumber     *int
	Status            string
	Tags              []string
	SubmittedAt       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type ProjectMember struct {
	ProjectID string
	PersonID  string
	Name      string
	Email     string
	Photo     string
	Role      string
	CreatedAt time.Time
}

// HackathonPayoutRecipient contains the private, manager-visible fields
// needed to prepare a cash award payout. It is deliberately separate from
// ProjectMember so public project pages never receive payout details.
type HackathonPayoutRecipient struct {
	ProjectID           string
	PersonID            string
	Name                string
	Email               string
	Signal              string
	Telegram            string
	LightningAddress    string
	BitcoinAddress      string
	TaxFormType         string
	TaxFormOriginalName string
	TaxFormUploadedAt   *time.Time
}

type ProjectInvite struct {
	ID                 string
	ProjectID          string
	Email              string
	AcceptedByPersonID string
	AcceptedAt         *time.Time
	ExpiresAt          *time.Time
	CreatedAt          time.Time
}

type CompetitionJudge struct {
	CompetitionID       string
	PersonID            string
	Name                string
	Email               string
	Photo               string
	Company             string
	PublicLabelOverride string
	JudgeType           string
	JudgeTypes          []string
	DisplayOrder        int
	CreatedAt           time.Time
}

// CompetitionJudgeAssignment is the small, conference-scoped view of a
// ranked or sponsor-award judging assignment used outside the hackathon
// administration pages.
type CompetitionJudgeAssignment struct {
	CompetitionID string
	ConferenceID  string
	ConferenceTag string
	JudgeType     string
	SponsorAward  bool
}

type CompetitionJudgeInvite struct {
	ID                 string
	CompetitionID      string
	Email              string
	JudgeTypes         []string
	AcceptedByPersonID string
	AcceptedAt         *time.Time
	ExpiresAt          *time.Time
	CreatedAt          time.Time
}

type JudgeEvent struct {
	ID                    string
	CompetitionID         string
	ScheduleSegmentID     string
	Name                  string
	PlaybookType          string
	State                 string
	Ordering              int
	StartsAt              *time.Time
	EndsAt                *time.Time
	StartingProjectNumber *int
	RankLimit             int
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

type JudgeEventDeliberation struct {
	JudgeEventID      string
	ProjectOrder      []string
	AdvanceCount      *int
	Revision          int64
	UpdatedByPersonID string
	UpdatedAt         time.Time
}

type Scorecard struct {
	ID            string
	JudgeEventID  string
	ProjectID     string
	JudgePersonID string
	Rank          *int
	Comments      string
	SubmittedAt   *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type Award struct {
	Track               *EventTrack
	ID                  string
	CompetitionID       string
	PublicSlug          string
	SponsoredByOrgID    string
	AwardType           string
	Title               string
	Description         string
	JudgingInstructions string
	AwardRank           *int
	MaxAwardees         *int
	OptInRequired       bool
	FinalistsOnly       bool
	Status              string
	CreatedAt           time.Time
	UpdatedAt           time.Time
	ArchivedAt          *time.Time
}

type Prize struct {
	ID             string
	AwardID        string
	PrizeType      string
	Title          string
	Description    string
	ValueText      string
	PoolPercentage *float64
	PoolURL        string
	Status         string
	Comments       string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type ProjectAward struct {
	ProjectID     string
	AwardID       string
	ProjectTitle  string
	ProjectNumber *int
	AwardedAt     time.Time
}

type ProjectAwardOptIn struct {
	ProjectID     string
	AwardID       string
	ProjectTitle  string
	ProjectNumber *int
	AwardTitle    string
	OptedInAt     time.Time
}

type AwardDistribution struct {
	ID                  string
	CompetitionID       string
	AwardID             string
	AwardTitle          string
	ProjectID           string
	ProjectTitle        string
	PrizeID             string
	PrizeTitle          string
	PersonID            string
	PersonName          string
	PersonEmail         string
	PersonSignal        string
	PersonTelegram      string
	DistributionType    string
	AmountSats          *int64
	TicketQuantity      *int
	Status              string
	Notes               string
	LightningAddress    string
	BitcoinAddress      string
	TaxFormType         string
	TaxFormOriginalName string
	TaxFormUploadedAt   *time.Time
	CompletedAt         *time.Time
	CompletedBy         string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type HackathonTicketEntitlement struct {
	ID                     string
	PersonID               string
	AwardDistributionID    string
	AwardTitle             string
	ProjectID              string
	ProjectTitle           string
	HackathonConferenceTag string
	Quantity               int
	ClaimedConferenceID    string
	ClaimedConferenceTag   string
	ClaimedRegistrationID  string
	ClaimedAt              *time.Time
	VoidedAt               *time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
}

type AwardJudge struct {
	AwardID   string
	PersonID  string
	Name      string
	Email     string
	Photo     string
	CreatedAt time.Time
}

type HackathonViewer struct {
	PersonID string
	Admin    bool
	Manager  bool
}
