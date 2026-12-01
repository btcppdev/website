package getters

import (
	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func ListTrackDefinitions(app *config.AppContext) ([]types.TrackDefinition, error) {
	rows, err := app.DB.Query(app.DatabaseContext(), `SELECT id::text,slug,name,description,color FROM tracks ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []types.TrackDefinition{}
	for rows.Next() {
		var t types.TrackDefinition
		if err = rows.Scan(&t.ID, &t.Slug, &t.Name, &t.Description, &t.Color); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
func ListEventTracks(app *config.AppContext, confID string) ([]*types.EventTrack, error) {
	return queryEventTracks(app, confID, nil)
}
func EventTracksByIDs(app *config.AppContext, ids []string) (map[string]*types.EventTrack, error) {
	out := map[string]*types.EventTrack{}
	if len(ids) == 0 {
		return out, nil
	}
	ts, err := queryEventTracks(app, "", ids)
	for _, t := range ts {
		out[t.ID] = t
	}
	return out, err
}
func queryEventTracks(app *config.AppContext, confID string, ids []string) ([]*types.EventTrack, error) {
	if app == nil || app.DB == nil {
		return nil, fmt.Errorf("database is not configured")
	}
	rows, err := app.DB.Query(app.DatabaseContext(), `SELECT e.id::text,e.conference_id::text,c.tag,c.description,e.track_id::text,t.slug,e.name,e.description,e.color,e.sort_order,e.status,coalesce(e.sponsorship_id::text,''),e.sponsor_availability,e.revision,e.artwork_url,
 coalesce(o.id::text,''),coalesce(o.name,''),coalesce(o.logo_light_url,''),coalesce(o.logo_dark_url,''),coalesce(o.website_url,''),
 coalesce(s.archived_at IS NULL AND lower(s.status) IN ('paid','committed') AND o.id IS NOT NULL,false)
 FROM event_tracks e JOIN tracks t ON t.id=e.track_id JOIN conferences c ON c.id=e.conference_id
 LEFT JOIN sponsorships s ON s.id=e.sponsorship_id LEFT JOIN organizations o ON o.id=s.organization_id
 WHERE ($1='' OR e.conference_id::text=$1) AND ($2::text[] IS NULL OR e.id::text=ANY($2)) ORDER BY e.sort_order,e.name,e.id`, confID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*types.EventTrack{}
	byID := map[string]*types.EventTrack{}
	keys := []string{}
	for rows.Next() {
		t := &types.EventTrack{Members: []types.TrackMember{}}
		o := &types.Org{}
		if err = rows.Scan(&t.ID, &t.ConferenceID, &t.ConferenceTag, &t.ConferenceName, &t.TrackID, &t.Slug, &t.Name, &t.Description, &t.Color, &t.SortOrder, &t.Status, &t.SponsorshipID, &t.SponsorAvailability, &t.Revision, &t.ArtworkURL, &o.Ref, &o.Name, &o.LogoLight, &o.LogoDark, &o.Website, &t.SponsorConfirmed); err != nil {
			return nil, err
		}
		if t.SponsorConfirmed {
			t.Sponsor = o
		}
		out = append(out, t)
		byID[t.ID] = t
		keys = append(keys, t.ID)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(keys) == 0 {
		return out, nil
	}
	rows, err = app.DB.Query(app.DatabaseContext(), `SELECT event_track_id::text,member_id::text,is_lead FROM event_track_members WHERE event_track_id::text=ANY($1) ORDER BY member_id`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var m types.TrackMember
		if err = rows.Scan(&id, &m.MemberID, &m.Lead); err != nil {
			return nil, err
		}
		byID[id].Members = append(byID[id].Members, m)
	}
	return out, rows.Err()
}

type EventTrackInput struct {
	ID                  string              `json:"id"`
	TrackID             string              `json:"track_id"`
	Name                string              `json:"name"`
	Slug                string              `json:"slug"`
	Description         string              `json:"description"`
	Color               string              `json:"color"`
	ArtworkURL          *string             `json:"artwork_url"`
	Status              string              `json:"status"`
	SponsorAvailability string              `json:"sponsor_availability"`
	SponsorshipID       string              `json:"sponsorship_id"`
	SortOrder           int                 `json:"sort_order"`
	Revision            int64               `json:"revision"`
	Members             []types.TrackMember `json:"members"`
}

var trackSlugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var trackSlugSeparator = regexp.MustCompile(`[^a-z0-9]+`)
var trackColorPattern = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func NormalizeEventTrackInput(in EventTrackInput) (EventTrackInput, error) {
	// A missing field preserves existing artwork for older clients; an empty
	// string explicitly restores the shared illustration.
	if in.ArtworkURL != nil {
		artwork := strings.TrimSpace(*in.ArtworkURL)
		if artwork != "" {
			u, err := url.Parse(artwork)
			bundled := artwork == "/static/img/tracks/security.svg"
			if len(artwork) > 2048 || err != nil || (!bundled && (u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "")) {
				return in, fmt.Errorf("choose an uploaded image or a built-in illustration")
			}
		}
		in.ArtworkURL = &artwork
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.Slug = strings.ToLower(strings.TrimSpace(in.Slug))
	if in.Slug == "" {
		in.Slug = strings.Trim(trackSlugSeparator.ReplaceAllString(strings.ToLower(in.Name), "-"), "-")
	}
	if utf8.RuneCountInString(in.Name) < 1 || utf8.RuneCountInString(in.Name) > 120 {
		return in, fmt.Errorf("enter a track name up to 120 characters")
	}
	if utf8.RuneCountInString(in.Description) > 4000 {
		return in, fmt.Errorf("keep the description under 4,000 characters")
	}
	if !trackColorPattern.MatchString(in.Color) {
		return in, fmt.Errorf("choose a valid track color")
	}
	if in.ID == "" && in.TrackID == "" && (!trackSlugPattern.MatchString(in.Slug) || len(in.Slug) > 120) {
		return in, fmt.Errorf("use a short track URL with lowercase letters, numbers, and hyphens")
	}
	switch in.Status {
	case "draft", "published", "archived":
	default:
		return in, fmt.Errorf("choose draft, published, or archived")
	}
	switch in.SponsorAvailability {
	case "open", "reserved", "closed":
	default:
		return in, fmt.Errorf("choose sponsor availability")
	}
	for _, id := range []string{in.ID, in.TrackID, in.SponsorshipID} {
		if id != "" {
			if _, e := uuid.Parse(id); e != nil {
				return in, fmt.Errorf("invalid track or sponsorship")
			}
		}
	}
	seen := map[string]bool{}
	for _, m := range in.Members {
		if _, e := uuid.Parse(m.MemberID); e != nil || seen[m.MemberID] {
			return in, fmt.Errorf("choose distinct steering committee members")
		}
		seen[m.MemberID] = true
	}
	return in, nil
}
func SaveEventTrack(app *config.AppContext, confID string, in EventTrackInput) (string, error) {
	in, err := NormalizeEventTrackInput(in)
	if err != nil {
		return "", err
	}
	c := app.DatabaseContext()
	tx, err := app.DB.Begin(c)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(c)
	var found string
	if err = tx.QueryRow(c, `SELECT id::text FROM conferences WHERE id=$1 FOR UPDATE`, confID).Scan(&found); err != nil {
		return "", fmt.Errorf("event not found")
	}
	if in.SponsorshipID != "" {
		var valid bool
		err = tx.QueryRow(c, `SELECT EXISTS(SELECT 1 FROM sponsorships_conferences sc JOIN sponsorships s ON s.id=sc.sponsorship_id WHERE sc.conference_id=$1 AND sc.sponsorship_id=$2 AND s.archived_at IS NULL)`, confID, in.SponsorshipID).Scan(&valid)
		if err != nil {
			return "", err
		}
		if !valid {
			return "", fmt.Errorf("choose a sponsorship for this event")
		}
	}
	if in.ID == "" {
		if in.TrackID == "" {
			err = tx.QueryRow(c, `INSERT INTO tracks(slug,name,description,color) VALUES($1,$2,$3,$4) ON CONFLICT(lower(name)) DO UPDATE SET name=tracks.name RETURNING id::text`, in.Slug, in.Name, in.Description, in.Color).Scan(&in.TrackID)
			if err != nil {
				return "", fmt.Errorf("track name or URL is already in use")
			}
		}
		err = tx.QueryRow(c, `INSERT INTO event_tracks(conference_id,track_id,name,description,color,sort_order,status,sponsorship_id,sponsor_availability,artwork_url) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid,$9,COALESCE($10,'')) RETURNING id::text`, confID, in.TrackID, in.Name, in.Description, in.Color, in.SortOrder, in.Status, in.SponsorshipID, in.SponsorAvailability, in.ArtworkURL).Scan(&in.ID)
		if err != nil {
			return "", fmt.Errorf("this track is already enabled or is no longer available: %w", err)
		}
	} else {
		result, e := tx.Exec(c, `UPDATE event_tracks SET name=$3,description=$4,color=$5,sort_order=$6,status=$7,sponsorship_id=NULLIF($8,'')::uuid,sponsor_availability=$9,artwork_url=COALESCE($11,artwork_url),revision=revision+1 WHERE id=$1 AND conference_id=$2 AND revision=$10`, in.ID, confID, in.Name, in.Description, in.Color, in.SortOrder, in.Status, in.SponsorshipID, in.SponsorAvailability, in.Revision, in.ArtworkURL)
		if e != nil {
			return "", e
		}
		if result.RowsAffected() != 1 {
			return "", fmt.Errorf("this track changed; reload before saving")
		}
	}
	if _, err = tx.Exec(c, `DELETE FROM event_track_members WHERE event_track_id=$1`, in.ID); err != nil {
		return "", err
	}
	for _, m := range in.Members {
		result, e := tx.Exec(c, `INSERT INTO event_track_members(event_track_id,conference_id,member_id,is_lead) SELECT $1,$2,id,$4 FROM event_team_members WHERE id=$3 AND conference_id=$2 AND role='steering'`, in.ID, confID, m.MemberID, m.Lead)
		if e != nil {
			return "", e
		}
		if result.RowsAffected() != 1 {
			return "", fmt.Errorf("choose steering members from this event")
		}
	}
	if err = syncCommitteeTrackLabels(app, tx, confID); err != nil {
		return "", err
	}
	return in.ID, tx.Commit(c)
}
func syncCommitteeTrackLabels(app *config.AppContext, tx pgx.Tx, confID string) error {
	_, err := tx.Exec(app.DatabaseContext(), `UPDATE event_team_members m SET track=coalesce((SELECT string_agg(e.name,', ' ORDER BY e.sort_order,e.name) FROM event_track_members tm JOIN event_tracks e ON e.id=tm.event_track_id WHERE tm.member_id=m.id),'') WHERE m.conference_id=$1 AND m.role='steering'`, confID)
	return err
}

// Assignments validate the entire batch before committing; no cross-event labels.
func AssignEventTrack(app *config.AppContext, confID, trackID, kind string, ids []string) error {
	if len(ids) == 0 || len(ids) > 500 {
		return fmt.Errorf("select between 1 and 500 items")
	}
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return fmt.Errorf("invalid selection")
		}
	}
	c := app.DatabaseContext()
	tx, err := app.DB.Begin(c)
	if err != nil {
		return err
	}
	defer tx.Rollback(c)
	if trackID != "" {
		var id string
		if err = tx.QueryRow(c, `SELECT id::text FROM event_tracks WHERE id::text=$1 AND conference_id=$2 AND status<>'archived' FOR SHARE`, trackID, confID).Scan(&id); err != nil {
			return fmt.Errorf("choose an active track from this event")
		}
	}
	var sql string
	switch kind {
	case "sessions":
		sql = `UPDATE proposals SET event_track_id=NULLIF($1,'')::uuid WHERE conference_id=$2 AND id::text=ANY($3)`
	case "challenges":
		sql = `UPDATE awards a SET event_track_id=NULLIF($1,'')::uuid FROM competitions c WHERE c.id=a.competition_id AND c.conference_id=$2 AND a.id::text=ANY($3) AND a.archived_at IS NULL`
	default:
		return fmt.Errorf("choose sessions or challenges")
	}
	// Deduplicate, so a repeated ID cannot produce a misleading partial success.
	unique := []string{}
	seen := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	result, err := tx.Exec(c, sql, trackID, confID, unique)
	if err != nil {
		return err
	}
	if int(result.RowsAffected()) != len(unique) {
		return fmt.Errorf("every selected item must belong to this event")
	}
	if kind == "challenges" {
		_, err = tx.Exec(c, `UPDATE sponsor_award_proposals SET event_track_id=NULLIF($1,'')::uuid WHERE conference_id=$2 AND award_id::text=ANY($3)`, trackID, confID, unique)
		if err != nil {
			return err
		}
	}
	return tx.Commit(c)
}

// Existing sponsor agreements already define their events and benefits. This
// changes only the track placement, preserving per-event programming and terms.
func AssignTrackSponsorAcrossEvents(app *config.AppContext, trackID, sponsorshipID string, confIDs []string) error {
	if len(confIDs) == 0 || len(confIDs) > 100 {
		return fmt.Errorf("select events")
	}
	c := app.DatabaseContext()
	tx, err := app.DB.Begin(c)
	if err != nil {
		return err
	}
	defer tx.Rollback(c)
	// Lock every selected event in a stable order to serialize bulk assignments.
	rows, err := tx.Query(c, `SELECT id FROM conferences WHERE id::text=ANY($1) ORDER BY id FOR UPDATE`, confIDs)
	if err != nil {
		return err
	}
	rows.Close()
	for _, confID := range confIDs {
		var valid bool
		if err = tx.QueryRow(c, `SELECT EXISTS(SELECT 1 FROM sponsorships_conferences sc JOIN sponsorships s ON s.id=sc.sponsorship_id WHERE sc.conference_id::text=$1 AND sc.sponsorship_id::text=$2 AND s.archived_at IS NULL)`, confID, sponsorshipID).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("the sponsorship agreement must include every selected event")
		}
		if _, err = tx.Exec(c, `INSERT INTO event_tracks(conference_id,track_id,name,description,color) SELECT $1,id,name,description,color FROM tracks WHERE id::text=$2 ON CONFLICT(conference_id,track_id) DO NOTHING`, confID, trackID); err != nil {
			return err
		}
		result, e := tx.Exec(c, `UPDATE event_tracks SET sponsorship_id=$3::uuid,sponsor_availability='reserved',revision=revision+1 WHERE conference_id::text=$1 AND track_id::text=$2 AND status<>'archived' AND (sponsorship_id IS NULL OR sponsorship_id::text=$3)`, confID, trackID, sponsorshipID)
		if e != nil {
			return e
		}
		if result.RowsAffected() != 1 {
			return fmt.Errorf("a selected track is archived or already has a different sponsor")
		}
	}
	return tx.Commit(c)
}

func hydrateAwardTracks(app *config.AppContext, awards []*types.Award) error {
	if len(awards) == 0 {
		return nil
	}
	ids := []string{}
	byID := map[string]*types.Award{}
	for _, a := range awards {
		ids = append(ids, a.ID)
		byID[a.ID] = a
	}
	rows, err := app.DB.Query(app.DatabaseContext(), `SELECT id::text,event_track_id::text FROM awards WHERE id::text=ANY($1) AND event_track_id IS NOT NULL`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	pairs := map[string]string{}
	tracks := []string{}
	for rows.Next() {
		var a, t string
		if err = rows.Scan(&a, &t); err != nil {
			return err
		}
		pairs[a] = t
		tracks = append(tracks, t)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	rows.Close()
	loaded, err := EventTracksByIDs(app, tracks)
	if err != nil {
		return err
	}
	for a, t := range pairs {
		byID[a].Track = loaded[t]
	}
	return nil
}

// Sponsors may choose published tracks; an existing assignment can be retained
// after archival without making private tracks available for new assignments.
func validateSponsorEventTrack(app *config.AppContext, tx pgx.Tx, confID string, selected *string, current string) error {
	if selected == nil || *selected == "" {
		return nil
	}
	var id string
	err := tx.QueryRow(app.DatabaseContext(), `SELECT id::text FROM event_tracks WHERE id::text=$1 AND conference_id=$2 AND (status='published' OR id::text=$3) FOR SHARE`, *selected, confID, current).Scan(&id)
	if err != nil {
		return fmt.Errorf("choose an available track from this event")
	}
	return nil
}
