package handlers

// selectEventWorkspace resolves only events already visible to this account.
// The section check mirrors navigation, while action handlers retain their own
// ownership and role checks. Neither a guessed slug nor a hidden tab grants access.
func (p *DashboardPage) selectEventWorkspace(tag, section string) bool {
	if section == "" {
		section = "overview"
	}
	for _, blocks := range [][]*EventBlock{p.ActiveBlocks, p.PastBlocks} {
		for _, b := range blocks {
			if b == nil || b.Conf == nil || b.Conf.Tag != tag {
				continue
			}
			allowed := false
			switch section {
			case "overview", "tickets":
				allowed = true
			case "talks":
				allowed = b.SpeakerConf != nil || b.Conf.TalksOpen()
			case "volunteering":
				allowed = b.VolApp != nil || b.Conf.VolunteerOpen()
			case "management":
				allowed = b.AdminRole != "" || b.IsHackathonManager() || b.IsHackathonJudge()
			case "satellites":
				allowed = len(b.SatelliteEvents) > 0
			}
			if !allowed {
				return false
			}
			p.Event, p.EventSection = b, section
			return true
		}
	}
	return false
}
