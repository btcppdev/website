package getters

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

// ProposalInput is the data needed to create a Proposal DB row from a form
// submission.
type ProposalInput struct {
	EventTrackID    *string
	Title           string
	Description     string
	Setup           string
	Comments        string
	TalkType        string // talk / workshop / panel / keynote / hackathon
	DesiredDuration int
	AvailDuration   int
	ScheduleForTag  string // Conf tag, written to the ScheduleFor select
	Status          string // initial value: "Applied"
}

// GetOrCreateDirectSpeakerInvitation atomically reuses an unresolved direct
// invitation for a person/event. The partial unique index is the final guard
// against concurrent admin submissions creating duplicates.
func GetOrCreateDirectSpeakerInvitation(ctx *config.AppContext, speakerID, confTag, title, talkType string) (*types.Proposal, bool, error) {
	if ctx == nil || ctx.DB == nil {
		return nil, false, fmt.Errorf("database is not configured")
	}
	speakerID = strings.TrimSpace(speakerID)
	confTag = strings.TrimSpace(confTag)
	if speakerID == "" || confTag == "" {
		return nil, false, fmt.Errorf("speaker and conference are required")
	}
	confID, err := proposalConferenceIDPostgres(ctx, confTag)
	if err != nil || confID == nil {
		return nil, false, fmt.Errorf("conference %s not found", confTag)
	}
	var proposalID string
	err = ctx.DB.QueryRow(ctx.DatabaseContext(), `
		INSERT INTO proposals (
			conference_id, direct_invitee_person_id, title, description,
			talk_type, status
		) VALUES ($1, $2::uuid, $3, $4, $5, 'Invited')
		ON CONFLICT (conference_id, direct_invitee_person_id)
			WHERE status = 'Invited' AND direct_invitee_person_id IS NOT NULL
		DO NOTHING
		RETURNING id::text
	`, confID, speakerID, strings.TrimSpace(title), types.PlaceholderDescription,
		strings.TrimSpace(talkType)).Scan(&proposalID)
	created := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = ctx.DB.QueryRow(ctx.DatabaseContext(), `
			SELECT id::text FROM proposals
			WHERE conference_id = $1 AND direct_invitee_person_id = $2::uuid
			  AND status = 'Invited'
		`, confID, speakerID).Scan(&proposalID)
	}
	if err != nil {
		return nil, false, fmt.Errorf("create or reuse direct speaker invitation: %w", err)
	}
	proposal, err := GetProposal(ctx, proposalID)
	if err != nil {
		return nil, false, err
	}
	return proposal, created, nil
}

func GetPendingDirectSpeakerInvitation(ctx *config.AppContext, speakerID, confRef string) (*types.Proposal, error) {
	if ctx == nil || ctx.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	var proposalID string
	err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
		SELECT id::text FROM proposals
		WHERE conference_id = $1::uuid AND direct_invitee_person_id = $2::uuid
		  AND status = 'Invited'
	`, strings.TrimSpace(confRef), strings.TrimSpace(speakerID)).Scan(&proposalID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find pending direct speaker invitation: %w", err)
	}
	return GetProposal(ctx, proposalID)
}

// ProposalPatch is the API-editable proposal subset. Nil leaves a value
// unchanged; string fields may be cleared except title.
type ProposalPatch struct {
	Title           *string
	Description     *string
	TalkType        *string
	DesiredDuration *int
}

// SpeakerConfInput is the data needed to upsert a SpeakerConf DB row.
type SpeakerConfInput struct {
	SpeakerID      string
	ConfTag        string // conf the new ProposalID is scheduled for
	ProposalID     string // proposal to attach to this speaker's row at this conf
	OrgID          string // Orgs page ID, written to the "org" relation
	Company        string // free-text affiliation captured from the form
	OrgPhoto       string // bare filename in Spaces sponsors/ (e.g. "abc123.svg")
	ComingFrom     string
	Availability   []string
	RecordOK       string
	Visa           string
	FirstEvent     bool
	OtherEventTags []string // Conf tags, written as a multi_select
	DinnerRSVP     bool
	Sponsor        bool
}

// ConfTalkInput is the data needed to create a ConfTalk DB row at accept time.
type ConfTalkInput struct {
	ConfTag    string
	ProposalID string
}

type ProposalSpeakerSummary struct {
	SpeakerConfID string
	Name          string
}

func ListProposalSpeakerSummaries(ctx *config.AppContext, proposalID string) ([]ProposalSpeakerSummary, error) {
	if ctx == nil || ctx.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	proposalID = strings.TrimSpace(proposalID)
	if proposalID == "" {
		return nil, nil
	}
	rows, err := ctx.DB.Query(ctx.DatabaseContext(), `
		SELECT speaker_confs.id::text, people.name
		FROM proposals_speaker_confs
		JOIN speaker_confs ON speaker_confs.id = proposals_speaker_confs.speaker_conf_id
		JOIN people ON people.id = speaker_confs.speaker_id
		WHERE proposals_speaker_confs.proposal_id = $1::uuid
		ORDER BY lower(people.name), speaker_confs.id
	`, proposalID)
	if err != nil {
		return nil, fmt.Errorf("query proposal speakers: %w", err)
	}
	defer rows.Close()
	var summaries []ProposalSpeakerSummary
	for rows.Next() {
		var summary ProposalSpeakerSummary
		if err := rows.Scan(&summary.SpeakerConfID, &summary.Name); err != nil {
			return nil, fmt.Errorf("scan proposal speaker: %w", err)
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proposal speakers: %w", err)
	}
	return summaries, nil
}

// SpeakerConfFields is the editable subset of a SpeakerConf row written
// from the dashboard editor. Speaker / conf / talk relations stay put.
type SpeakerConfFields struct {
	Company      string
	OrgID        string // Org page ID picked via autocomplete; empty = leave existing
	OrgPhoto     string // bare filename in Spaces sponsors/; empty = leave existing
	ComingFrom   string
	Availability []string
	RecordOK     string
	Visa         string
	FirstEvent   bool
	DinnerRSVP   bool
	Sponsor      bool
	FeaturedRank *int // nil = leave existing; 0 = clear; 1-6 = feature order
}

func SetSpeakerConfInvitedAt(ctx *config.AppContext, speakerConfID string, when time.Time) error {
	return setSpeakerConfDate(ctx, speakerConfID, "invited_at", when, false)
}

func SetSpeakerConfViewedAt(ctx *config.AppContext, speakerConfID string, when time.Time) error {
	return setSpeakerConfDate(ctx, speakerConfID, "viewed_at", when, true)
}

func SetSpeakerConfAcceptedAt(ctx *config.AppContext, speakerConfID string, when time.Time) error {
	return setSpeakerConfDate(ctx, speakerConfID, "accepted_at", when, true)
}

// GetProposal loads a single Proposal page by ID.
func GetProposal(ctx *config.AppContext, proposalID string) (*types.Proposal, error) {
	return FetchProposalByID(ctx, proposalID)
}

// FetchProposalByID is the hot-path lookup used by per-proposal handlers
// (GetProposal, dashboard auth, etc.).

// ListProposals fetches every Proposal page. Callers filter by conf in memory,
// matching the existing pattern used for talk apps.

func CreateProposal(ctx *config.AppContext, in ProposalInput) (string, error) {
	if ctx == nil || ctx.DB == nil {
		return "", fmt.Errorf("database is not configured")
	}
	confID, err := proposalConferenceIDPostgres(ctx, in.ScheduleForTag)
	if err != nil {
		return "", err
	}
	var proposalID string
	err = ctx.DB.QueryRow(ctx.DatabaseContext(), `
		INSERT INTO proposals (
			conference_id, title, description, setup, comments, talk_type,
			status, desired_duration_min, avail_duration_min
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9
		)
		RETURNING id::text
	`, confID, strings.TrimSpace(in.Title), in.Description, in.Setup, in.Comments,
		in.TalkType, in.Status, in.DesiredDuration, in.AvailDuration).Scan(&proposalID)
	if err != nil {
		return "", fmt.Errorf("insert proposal %q: %w", in.Title, err)
	}
	return proposalID, nil
}

func ListProposals(ctx *config.AppContext) ([]*types.Proposal, error) {
	return queryProposalsPostgres(ctx, "")
}

func ListProposalsForConf(ctx *config.AppContext, confRef string) ([]*types.Proposal, error) {
	if strings.TrimSpace(confRef) == "" {
		return nil, nil
	}
	return queryProposalsPostgres(ctx, "WHERE proposals.conference_id::text = $1", confRef)
}

func FetchProposalByID(ctx *config.AppContext, id string) (*types.Proposal, error) {
	proposals, err := queryProposalsPostgres(ctx, "WHERE proposals.id::text = $1", id)
	if err != nil {
		return nil, err
	}
	if len(proposals) == 0 {
		return nil, fmt.Errorf("proposal %s not found", id)
	}
	return proposals[0], nil
}

func queryProposalsPostgres(ctx *config.AppContext, where string, args ...interface{}) ([]*types.Proposal, error) {
	if ctx == nil || ctx.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	confs, err := listConferencesOnlyPostgres(ctx)
	if err != nil {
		return nil, err
	}
	confByID := make(map[string]*types.Conf, len(confs))
	for _, conf := range confs {
		if conf != nil {
			confByID[conf.Ref] = conf
		}
	}

	rows, err := ctx.DB.Query(ctx.DatabaseContext(), `
		SELECT proposals.id::text, proposals.title, proposals.description,
			proposals.setup, proposals.comments, proposals.talk_type,
			proposals.status, proposals.desired_duration_min,
			proposals.avail_duration_min, proposals.invite_token,
			coalesce(proposals.conference_id::text, ''),coalesce(proposals.event_track_id::text,'')
		FROM proposals
		`+where+`
		ORDER BY proposals.created_at DESC, proposals.title
	`, args...)
	if err != nil {
		return nil, fmt.Errorf("query proposals: %w", err)
	}
	defer rows.Close()

	var out []*types.Proposal
	byID := map[string]*types.Proposal{}
	ids := []string{}
	for rows.Next() {
		var proposal types.Proposal
		var confID string
		if err := rows.Scan(
			&proposal.ID,
			&proposal.Title,
			&proposal.Description,
			&proposal.Setup,
			&proposal.Comments,
			&proposal.TalkType,
			&proposal.Status,
			&proposal.DesiredDuration,
			&proposal.AvailDuration,
			&proposal.InviteToken,
			&confID, &proposal.EventTrackID,
		); err != nil {
			return nil, fmt.Errorf("scan proposal: %w", err)
		}
		proposal.ScheduleFor = confByID[confID]
		out = append(out, &proposal)
		byID[proposal.ID] = &proposal
		ids = append(ids, proposal.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proposals: %w", err)
	}
	rows.Close()
	trackIDs := []string{}
	for _, p := range out {
		if p.EventTrackID != "" {
			trackIDs = append(trackIDs, p.EventTrackID)
		}
	}
	tracks, err := EventTracksByIDs(ctx, trackIDs)
	if err != nil {
		return nil, err
	}
	for _, p := range out {
		p.Track = tracks[p.EventTrackID]
	}
	if err := hydrateProposalSpeakerConfRefsPostgres(ctx, ids, byID); err != nil {
		return nil, err
	}
	return out, nil
}

func hydrateProposalSpeakerConfRefsPostgres(ctx *config.AppContext, ids []string, byID map[string]*types.Proposal) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := ctx.DB.Query(ctx.DatabaseContext(), `
		SELECT proposal_id::text, speaker_conf_id::text
		FROM proposals_speaker_confs
		WHERE proposal_id::text = ANY($1::text[])
	`, ids)
	if err != nil {
		return fmt.Errorf("query proposal speaker-conf links: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var proposalID string
		var speakerConfID string
		if err := rows.Scan(&proposalID, &speakerConfID); err != nil {
			return fmt.Errorf("scan proposal speaker-conf link: %w", err)
		}
		if proposal := byID[proposalID]; proposal != nil {
			proposal.SpeakerConfRefs = append(proposal.SpeakerConfRefs, speakerConfID)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate proposal speaker-conf links: %w", err)
	}
	return nil
}

func UpdateProposal(ctx *config.AppContext, proposalID string, in ProposalInput) error {
	if ctx == nil || ctx.DB == nil {
		return fmt.Errorf("database is not configured")
	}
	if strings.TrimSpace(proposalID) == "" {
		return fmt.Errorf("UpdateProposal: empty proposalID")
	}

	setParts := []string{}
	args := []interface{}{}
	addSet := func(column string, value interface{}) {
		args = append(args, value)
		setParts = append(setParts, fmt.Sprintf("%s = $%d", column, len(args)))
	}

	if in.Title != "" {
		addSet("title", strings.TrimSpace(in.Title))
	}
	if in.Description != "" {
		addSet("description", in.Description)
	}
	if in.Setup != "" {
		addSet("setup", in.Setup)
	}
	if in.Comments != "" {
		addSet("comments", in.Comments)
	}
	if in.TalkType != "" {
		addSet("talk_type", in.TalkType)
	}
	if in.DesiredDuration > 0 {
		addSet("desired_duration_min", in.DesiredDuration)
	}
	if in.AvailDuration > 0 {
		addSet("avail_duration_min", in.AvailDuration)
	}
	if in.EventTrackID != nil {
		addSet("event_track_id", nullableUUID(*in.EventTrackID))
	}
	if len(setParts) == 0 {
		return nil
	}

	args = append(args, proposalID)
	commandTag, err := ctx.DB.Exec(ctx.DatabaseContext(), `
		UPDATE proposals
		SET `+strings.Join(setParts, ", ")+`
		WHERE id = $`+fmt.Sprint(len(args))+`
	`, args...)
	if err != nil {
		return fmt.Errorf("update proposal %s: %w", proposalID, err)
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("proposal %s not found", proposalID)
	}
	return nil
}

func UpdateProposalPatch(ctx *config.AppContext, proposalID string, patch ProposalPatch) error {
	if ctx == nil || ctx.DB == nil {
		return fmt.Errorf("database is not configured")
	}
	proposalID = strings.TrimSpace(proposalID)
	if proposalID == "" {
		return fmt.Errorf("proposal id is required")
	}
	setParts := []string{}
	args := []any{proposalID}
	add := func(column string, value any) {
		args = append(args, value)
		setParts = append(setParts, fmt.Sprintf("%s = $%d", column, len(args)))
	}
	if patch.Title != nil {
		title := strings.TrimSpace(*patch.Title)
		if title == "" {
			return fmt.Errorf("title cannot be empty")
		}
		add("title", title)
	}
	if patch.Description != nil {
		add("description", strings.TrimSpace(*patch.Description))
	}
	if patch.TalkType != nil {
		kind := strings.TrimSpace(*patch.TalkType)
		if kind == "" {
			return fmt.Errorf("talk type cannot be empty")
		}
		add("talk_type", kind)
	}
	if patch.DesiredDuration != nil {
		if *patch.DesiredDuration <= 0 || *patch.DesiredDuration > 480 {
			return fmt.Errorf("desired duration must be between 1 and 480 minutes")
		}
		add("desired_duration_min", *patch.DesiredDuration)
	}
	if len(setParts) == 0 {
		return nil
	}
	tag, err := ctx.DB.Exec(ctx.DatabaseContext(), `UPDATE proposals SET `+strings.Join(setParts, ", ")+` WHERE id = $1::uuid`, args...)
	if err != nil {
		return fmt.Errorf("update API proposal %s: %w", proposalID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("proposal not found")
	}
	return nil
}

func UpdateProposalStatus(ctx *config.AppContext, proposalID, status string) error {
	if ctx == nil || ctx.DB == nil {
		return fmt.Errorf("database is not configured")
	}
	commandTag, err := ctx.DB.Exec(ctx.DatabaseContext(), `
		UPDATE proposals
		SET status = $2
		WHERE id = $1
	`, proposalID, status)
	if err != nil {
		return fmt.Errorf("update proposal status %s: %w", proposalID, err)
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("proposal %s not found", proposalID)
	}
	return nil
}

// EnsureProposalInviteToken preserves existing links, including concurrent requests.
func EnsureProposalInviteToken(ctx *config.AppContext, proposalID, candidate string) (string, error) {
	if ctx == nil || ctx.DB == nil || candidate == "" {
		return "", fmt.Errorf("database and invite token are required")
	}
	var token string
	err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
		UPDATE proposals SET invite_token = COALESCE(NULLIF(invite_token, ''), $2)
		WHERE id = $1 RETURNING invite_token
	`, proposalID, candidate).Scan(&token)
	return token, err
}

func SetProposalInviteToken(ctx *config.AppContext, proposalID, token string) error {
	if ctx == nil || ctx.DB == nil {
		return fmt.Errorf("database is not configured")
	}
	if token == "" {
		return fmt.Errorf("SetProposalInviteToken: empty token")
	}
	commandTag, err := ctx.DB.Exec(ctx.DatabaseContext(), `
		UPDATE proposals
		SET invite_token = $2
		WHERE id = $1
	`, proposalID, token)
	if err != nil {
		return fmt.Errorf("set invite token on %s: %w", proposalID, err)
	}
	if commandTag.RowsAffected() == 0 {
		return fmt.Errorf("proposal %s not found", proposalID)
	}
	return nil
}

func proposalConferenceIDPostgres(ctx *config.AppContext, tag string) (*string, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, nil
	}
	var id string
	err := ctx.DB.QueryRow(ctx.DatabaseContext(), `
		SELECT id::text
		FROM conferences
		WHERE tag = $1
		LIMIT 1
	`, tag).Scan(&id)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("conference %q not found", tag)
		}
		return nil, fmt.Errorf("query conference %q: %w", tag, err)
	}
	return &id, nil
}
