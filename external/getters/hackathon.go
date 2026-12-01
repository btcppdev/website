package getters

import (
	"errors"
	"time"

	"btcpp-web/internal/config"
	"btcpp-web/internal/types"
)

var ErrJudgeEventDeliberationConflict = errors.New("judging deliberation changed")

type CompetitionInput struct {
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
}

type CompetitionScheduleSegmentInput struct {
	ID                     string
	SegmentType            string
	Title                  string
	DefaultDurationMinutes int
	Ordering               int
}

type ProjectInput struct {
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
	Tags              []string
}

type HackathonParticipantProject struct {
	Project          *types.HackathonProject
	Conf             *types.Conf
	CompetitionTitle string
	MemberRole       string
	TeamSize         int
}

type JudgeEventInput struct {
	CompetitionID         string
	Name                  string
	PlaybookType          string
	Ordering              int
	StartsAt              *time.Time
	EndsAt                *time.Time
	StartingProjectNumber *int
	RankLimit             int
}

type ScorecardInput struct {
	JudgeEventID  string
	ProjectID     string
	JudgePersonID string
	Rank          *int
	Comments      string
}

type ScorecardRankingInput struct {
	ProjectID string
	Rank      int
}

type ScorecardRankingsInput struct {
	JudgeEventID  string
	JudgePersonID string
	Rankings      []ScorecardRankingInput
}

type AwardInput struct {
	EventTrackID        *string
	CompetitionID       string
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
}

type PrizeInput struct {
	AwardID        string
	PrizeType      string
	Title          string
	Description    string
	ValueText      string
	PoolPercentage *float64
	PoolURL        string
	Status         string
	Comments       string
}

func CreateCompetition(ctx *config.AppContext, in CompetitionInput) (string, error) {
	return createCompetitionPostgres(ctx, in)
}

func UpdateCompetition(ctx *config.AppContext, competitionID string, in CompetitionInput) error {
	return updateCompetitionPostgres(ctx, competitionID, in)
}

func UpdateCompetitionVisibility(ctx *config.AppContext, competitionID, visibility string) error {
	return updateCompetitionVisibilityPostgres(ctx, competitionID, visibility)
}

func UpdateCompetitionJudgingMode(ctx *config.AppContext, competitionID, mode string) error {
	return updateCompetitionJudgingModePostgres(ctx, competitionID, mode)
}

func FinalizeCompetitionResults(ctx *config.AppContext, competitionID, personID string) error {
	return finalizeCompetitionResultsPostgres(ctx, competitionID, personID)
}

func ReopenCompetitionResults(ctx *config.AppContext, competitionID, personID string) error {
	return reopenCompetitionResultsPostgres(ctx, competitionID, personID)
}

func GetCompetitionByID(ctx *config.AppContext, competitionID string) (*types.HackathonCompetition, error) {
	return getCompetitionByIDPostgres(ctx, competitionID)
}

func GetCompetitionByConferenceID(ctx *config.AppContext, conferenceID string) (*types.HackathonCompetition, error) {
	return getCompetitionByConferenceIDPostgres(ctx, conferenceID)
}

func ListCompetitionScheduleSegments(ctx *config.AppContext, competitionID string) ([]*types.CompetitionScheduleSegment, error) {
	return listCompetitionScheduleSegmentsPostgres(ctx, competitionID)
}

func ListCompetitionScheduleSegmentsForConference(ctx *config.AppContext, conferenceID string) ([]*types.CompetitionScheduleSegment, error) {
	return listCompetitionScheduleSegmentsForConferencePostgres(ctx, conferenceID)
}

func SyncScheduleSegmentJudgeEventByProposal(ctx *config.AppContext, proposalID string) error {
	return syncScheduleSegmentJudgeEventByProposalPostgres(ctx, proposalID)
}

func ReplaceCompetitionScheduleSegments(ctx *config.AppContext, competitionID string, segments []CompetitionScheduleSegmentInput) error {
	return replaceCompetitionScheduleSegmentsPostgres(ctx, competitionID, segments)
}

func ListCompetitions(ctx *config.AppContext) ([]*types.HackathonCompetition, error) {
	return listCompetitionsPostgres(ctx)
}

func CreateProject(ctx *config.AppContext, in ProjectInput) (string, error) {
	return createProjectPostgres(ctx, in)
}

func CreateProjectWithAwardOptIns(ctx *config.AppContext, in ProjectInput, awardIDs []string) (string, error) {
	return createProjectWithAwardOptInsPostgres(ctx, in, awardIDs)
}

func UpdateProject(ctx *config.AppContext, projectID string, in ProjectInput) error {
	return updateProjectPostgres(ctx, projectID, in)
}

func DeleteProject(ctx *config.AppContext, competitionID, projectID string) error {
	return deleteProjectPostgres(ctx, competitionID, projectID)
}

func SubmitProject(ctx *config.AppContext, projectID string) error {
	return submitProjectPostgres(ctx, projectID)
}

func SetProjectAwardOptIns(ctx *config.AppContext, projectID string, awardIDs []string) error {
	return setProjectAwardOptInsPostgres(ctx, projectID, awardIDs)
}

func ListProjectAwardOptInsForProject(ctx *config.AppContext, projectID string) ([]*types.ProjectAwardOptIn, error) {
	return listProjectAwardOptInsForProjectPostgres(ctx, projectID)
}

func ListProjectAwardOptInsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.ProjectAwardOptIn, error) {
	return listProjectAwardOptInsForCompetitionPostgres(ctx, competitionID)
}

func UpdateProjectAdminFields(ctx *config.AppContext, competitionID, projectID, status string, projectNumber *int) error {
	return updateProjectAdminFieldsPostgres(ctx, competitionID, projectID, status, projectNumber)
}

func AssignMissingProjectNumbers(ctx *config.AppContext, competitionID string) (int, error) {
	return assignMissingProjectNumbersPostgres(ctx, competitionID)
}

func GetProjectByID(ctx *config.AppContext, projectID string) (*types.HackathonProject, error) {
	return getProjectByIDPostgres(ctx, projectID)
}

func ListProjectsForCompetition(ctx *config.AppContext, competitionID string, viewer types.HackathonViewer) ([]*types.HackathonProject, error) {
	return listProjectsForCompetitionPostgres(ctx, competitionID, viewer)
}

func ListHackathonParticipantProjectsForPerson(ctx *config.AppContext, personID string) ([]*HackathonParticipantProject, error) {
	return listHackathonParticipantProjectsForPersonPostgres(ctx, personID)
}

func HasHackathonParticipantProjectsForPerson(ctx *config.AppContext, personID string) (bool, error) {
	return hasHackathonParticipantProjectsForPersonPostgres(ctx, personID)
}

func ListTableProjectsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.HackathonProject, error) {
	return listTableProjectsForCompetitionPostgres(ctx, competitionID)
}

func AddProjectMember(ctx *config.AppContext, projectID, personID, role string) error {
	return addProjectMemberPostgres(ctx, projectID, personID, role)
}

func RemoveProjectMember(ctx *config.AppContext, projectID, personID string, allowSubmitted bool) error {
	return removeProjectMemberPostgres(ctx, projectID, personID, allowSubmitted)
}

func ListProjectMembers(ctx *config.AppContext, projectID string) ([]*types.ProjectMember, error) {
	return listProjectMembersPostgres(ctx, projectID)
}

func ListProjectMembersForCompetition(ctx *config.AppContext, competitionID string) (map[string][]*types.ProjectMember, error) {
	return listProjectMembersForCompetitionPostgres(ctx, competitionID)
}

func GetPersonIDByEmail(ctx *config.AppContext, email string) (string, error) {
	return getPersonIDByEmailPostgres(ctx, email)
}

func CreateProjectInvite(ctx *config.AppContext, projectID, email string, expiresAt *time.Time) (string, *types.ProjectInvite, error) {
	return createProjectInvitePostgres(ctx, projectID, email, expiresAt)
}

func GetProjectInviteByToken(ctx *config.AppContext, token string) (*types.ProjectInvite, error) {
	return getProjectInviteByTokenPostgres(ctx, token)
}

func AcceptProjectInvite(ctx *config.AppContext, token, personID string) (*types.ProjectInvite, error) {
	return acceptProjectInvitePostgres(ctx, token, personID)
}

func CreateCompetitionJudgeInvite(ctx *config.AppContext, competitionID, email string, judgeTypes []string, expiresAt *time.Time) (string, *types.CompetitionJudgeInvite, error) {
	return createCompetitionJudgeInvitePostgres(ctx, competitionID, email, judgeTypes, expiresAt)
}

func AcceptCompetitionJudgeInvite(ctx *config.AppContext, token, personID string) (*types.CompetitionJudgeInvite, error) {
	return acceptCompetitionJudgeInvitePostgres(ctx, token, personID)
}

func CanViewProject(ctx *config.AppContext, projectID string, viewer types.HackathonViewer) (bool, error) {
	return canViewProjectPostgres(ctx, projectID, viewer)
}

func CreateJudgeEvent(ctx *config.AppContext, in JudgeEventInput) (string, error) {
	return createJudgeEventPostgres(ctx, in)
}

func ListJudgeEvents(ctx *config.AppContext, competitionID string) ([]*types.JudgeEvent, error) {
	return listJudgeEventsPostgres(ctx, competitionID)
}

func UpdateJudgeEventRankLimit(ctx *config.AppContext, competitionID, judgeEventID string, rankLimit int) error {
	return updateJudgeEventRankLimitPostgres(ctx, competitionID, judgeEventID, rankLimit)
}

func UpdateJudgeEventState(ctx *config.AppContext, competitionID, judgeEventID, state string) error {
	return updateJudgeEventStatePostgres(ctx, competitionID, judgeEventID, state)
}

func GetJudgeEventDeliberation(ctx *config.AppContext, competitionID, judgeEventID string) (*types.JudgeEventDeliberation, error) {
	return getJudgeEventDeliberationPostgres(ctx, competitionID, judgeEventID)
}

func SaveJudgeEventDeliberation(ctx *config.AppContext, competitionID, judgeEventID string, projectOrder []string, advanceCount *int, expectedRevision int64, updatedByPersonID string) (*types.JudgeEventDeliberation, error) {
	return saveJudgeEventDeliberationPostgres(ctx, competitionID, judgeEventID, projectOrder, advanceCount, expectedRevision, updatedByPersonID)
}

func AdvanceProjectsFromDeliberation(ctx *config.AppContext, competitionID, judgeEventID string, projectOrder, eligibleProjectIDs []string, advanceCount int, expectedRevision int64, updatedByPersonID string) (*types.JudgeEventDeliberation, int, error) {
	return advanceProjectsFromDeliberationPostgres(ctx, competitionID, judgeEventID, projectOrder, eligibleProjectIDs, advanceCount, expectedRevision, updatedByPersonID)
}

func DeleteJudgeEvent(ctx *config.AppContext, competitionID, judgeEventID string) error {
	return deleteJudgeEventPostgres(ctx, competitionID, judgeEventID)
}

func AddCompetitionJudge(ctx *config.AppContext, competitionID, personID, judgeType string) error {
	return addCompetitionJudgePostgres(ctx, competitionID, personID, judgeType)
}

func SetCompetitionJudgeType(ctx *config.AppContext, competitionID, personID, judgeType string) error {
	return setCompetitionJudgeTypePostgres(ctx, competitionID, personID, judgeType)
}

func SetCompetitionJudgeTypes(ctx *config.AppContext, competitionID, personID string, judgeTypes []string) error {
	return setCompetitionJudgeTypesPostgres(ctx, competitionID, personID, judgeTypes)
}

func SetCompetitionJudgeRoles(ctx *config.AppContext, competitionID string, rolesByPersonID map[string][]string) error {
	return setCompetitionJudgeRolesPostgres(ctx, competitionID, rolesByPersonID)
}

func SetCompetitionJudgeOrder(ctx *config.AppContext, competitionID string, personIDs []string) error {
	return setCompetitionJudgeOrderPostgres(ctx, competitionID, personIDs)
}

func SetCompetitionJudgePublicLabelOverrides(ctx *config.AppContext, competitionID string, overridesByPersonID map[string]string) error {
	return setCompetitionJudgePublicLabelOverridesPostgres(ctx, competitionID, overridesByPersonID)
}

func RemoveCompetitionJudge(ctx *config.AppContext, competitionID, personID, judgeType string) error {
	return removeCompetitionJudgePostgres(ctx, competitionID, personID, judgeType)
}

func ListCompetitionJudges(ctx *config.AppContext, competitionID string) ([]*types.CompetitionJudge, error) {
	return listCompetitionJudgesPostgres(ctx, competitionID)
}

func ListCompetitionJudgeAssignmentsByEmail(ctx *config.AppContext, email string) ([]*types.CompetitionJudgeAssignment, error) {
	return listCompetitionJudgeAssignmentsByEmailPostgres(ctx, email)
}

func ListCompetitionJudgeAssignmentsForPerson(ctx *config.AppContext, personID string) ([]*types.CompetitionJudgeAssignment, error) {
	return listCompetitionJudgeAssignmentsByPersonIDPostgres(ctx, personID)
}

func ListAwardJudgeAssignmentsByEmail(ctx *config.AppContext, email string) ([]*types.CompetitionJudgeAssignment, error) {
	return listAwardJudgeAssignmentsByEmailPostgres(ctx, email)
}

func ListAwardJudgeAssignmentsForPerson(ctx *config.AppContext, personID string) ([]*types.CompetitionJudgeAssignment, error) {
	return listAwardJudgeAssignmentsByPersonIDPostgres(ctx, personID)
}

func UpsertScorecard(ctx *config.AppContext, in ScorecardInput) (*types.Scorecard, error) {
	return upsertScorecardPostgres(ctx, in)
}

func ReplaceScorecardRankings(ctx *config.AppContext, in ScorecardRankingsInput) error {
	return replaceScorecardRankingsPostgres(ctx, in)
}

func SubmitScorecardRankings(ctx *config.AppContext, in ScorecardRankingsInput) (bool, error) {
	return submitScorecardRankingsPostgres(ctx, in)
}

func DeleteScorecardRankings(ctx *config.AppContext, competitionID, judgeEventID, judgePersonID string) error {
	return deleteScorecardRankingsPostgres(ctx, competitionID, judgeEventID, judgePersonID)
}

func ListScorecardsForJudge(ctx *config.AppContext, competitionID, judgePersonID string) ([]*types.Scorecard, error) {
	return listScorecardsForJudgePostgres(ctx, competitionID, judgePersonID)
}

func ListScorecardsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.Scorecard, error) {
	return listScorecardsForCompetitionPostgres(ctx, competitionID)
}

func CreateAward(ctx *config.AppContext, in AwardInput) (string, error) {
	return createAwardPostgres(ctx, in)
}

func UpdateAward(ctx *config.AppContext, awardID string, in AwardInput) error {
	return updateAwardPostgres(ctx, awardID, in)
}

func ArchiveAward(ctx *config.AppContext, competitionID, awardID string) error {
	return archiveAwardPostgres(ctx, competitionID, awardID)
}

func RestoreAward(ctx *config.AppContext, competitionID, awardID string) error {
	return restoreAwardPostgres(ctx, competitionID, awardID)
}

func DeleteArchivedAward(ctx *config.AppContext, competitionID, awardID string) error {
	return deleteArchivedAwardPostgres(ctx, competitionID, awardID)
}

func ListAwardsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.Award, error) {
	return listAwardsForCompetitionPostgres(ctx, competitionID)
}

func ListArchivedAwardsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.Award, error) {
	return listArchivedAwardsForCompetitionPostgres(ctx, competitionID)
}

func CreatePrize(ctx *config.AppContext, in PrizeInput) (string, error) {
	return createPrizePostgres(ctx, in)
}

func UpdatePrize(ctx *config.AppContext, competitionID, prizeID string, in PrizeInput) error {
	return updatePrizePostgres(ctx, competitionID, prizeID, in)
}

func DeletePrize(ctx *config.AppContext, competitionID, prizeID string) error {
	return deletePrizePostgres(ctx, competitionID, prizeID)
}

func ListPrizesForCompetition(ctx *config.AppContext, competitionID string) ([]*types.Prize, error) {
	return listPrizesForCompetitionPostgres(ctx, competitionID)
}

func AssignProjectAward(ctx *config.AppContext, awardID, projectID string) error {
	return assignProjectAwardPostgres(ctx, awardID, projectID)
}

func AssignSponsorProjectAward(ctx *config.AppContext, organizationID, awardID, projectID string) error {
	return assignSponsorProjectAwardPostgres(ctx, organizationID, awardID, projectID)
}

func RemoveProjectAward(ctx *config.AppContext, awardID, projectID string) error {
	return removeProjectAwardPostgres(ctx, awardID, projectID)
}

func RemoveSponsorProjectAward(ctx *config.AppContext, organizationID, awardID, projectID string) error {
	return removeSponsorProjectAwardPostgres(ctx, organizationID, awardID, projectID)
}

func ListProjectAwardsForCompetition(ctx *config.AppContext, competitionID string) ([]*types.ProjectAward, error) {
	return listProjectAwardsForCompetitionPostgres(ctx, competitionID)
}

func AddAwardJudge(ctx *config.AppContext, awardID, personID string) error {
	return addAwardJudgePostgres(ctx, awardID, personID)
}

func RemoveAwardJudge(ctx *config.AppContext, awardID, personID string) error {
	return removeAwardJudgePostgres(ctx, awardID, personID)
}

func ListAwardJudgesForCompetition(ctx *config.AppContext, competitionID string) ([]*types.AwardJudge, error) {
	return listAwardJudgesForCompetitionPostgres(ctx, competitionID)
}
