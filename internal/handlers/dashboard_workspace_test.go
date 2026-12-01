package handlers

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"btcpp-web/internal/types"
)

func TestDashboardEventWorkspaceAuthorization(t *testing.T) {
	conf := &types.Conf{Tag: "euro27", StartDate: time.Now().AddDate(0, 0, -10), EndDate: time.Now().AddDate(0, 0, -8)}
	for _, tc := range []struct {
		name, section string
		block         *EventBlock
		want          bool
	}{
		{"attendee overview", "overview", &EventBlock{Conf: conf}, true},
		{"attendee tickets", "tickets", &EventBlock{Conf: conf}, true},
		{"attendee no management", "management", &EventBlock{Conf: conf}, false},
		{"speaker talks", "talks", &EventBlock{Conf: conf, SpeakerConf: &types.SpeakerConf{}}, true},
		{"closed talks", "talks", &EventBlock{Conf: conf}, false},
		{"volunteer shifts", "volunteering", &EventBlock{Conf: conf, VolApp: &types.Volunteer{}}, true},
		{"admin", "management", &EventBlock{Conf: conf, AdminRole: "admin"}, true},
		{"unknown section", "secret", &EventBlock{Conf: conf, AdminRole: "admin"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &DashboardPage{PastBlocks: []*EventBlock{nil, tc.block}}
			if got := p.selectEventWorkspace("euro27", tc.section); got != tc.want {
				t.Fatalf("allowed=%v want=%v", got, tc.want)
			}
			if p.selectEventWorkspace("somebody-elses-event", tc.section) {
				t.Fatal("unknown event exposed")
			}
		})
	}
}

func TestDashboardWorkspaceTemplates(t *testing.T) {
	app := antarcticaTestTemplates(t)
	conf := &types.Conf{Tag: "euro27", Desc: "Europe", DateDesc: "April 2027", Location: "Eindhoven"}
	block := &EventBlock{Conf: conf, Tickets: []*types.Registration{{RefID: "fixture-ticket", ConfRef: "fixture-conf", Type: "supporter", QRCodeURI: "data:image/png;base64,AA=="}}, SpeakerConf: &types.SpeakerConf{Proposals: []*types.Proposal{{ID: "fixture-talk", Title: "<Untrusted title>", Status: "Accepted", ConfTalk: &types.ConfTalk{}}}}, VolApp: &types.Volunteer{Status: "Applied"}, AdminRole: "admin"}
	p := &DashboardPage{Name: "Alex", AccountEmail: "alex@example.test", ActiveBlocks: []*EventBlock{block}, HasAnyTicket: true, HasUpcomingTalk: true, AffiliateCode: &types.DiscountCode{CodeName: "ALEX20", Amount: 10}}
	for _, section := range []string{"", "overview", "talks", "tickets", "volunteering", "management"} {
		name := "dashboard.tmpl"
		if section != "" {
			p.selectEventWorkspace(conf.Tag, section)
			name = "dashboard_event.tmpl"
		}
		var out bytes.Buffer
		if err := app.TemplateCache.ExecuteTemplate(&out, name, p); err != nil {
			t.Fatalf("%s: %v", section, err)
		}
		if strings.Contains(out.String(), "<Untrusted title>") {
			t.Fatal("unescaped talk title")
		}
		if section == "" && (!strings.Contains(out.String(), "ALEX20") || !strings.Contains(out.String(), "data-ticket-open") || !strings.Contains(out.String(), "/dashboard/talks/fixture-talk/edit")) {
			t.Fatal("essential dashboard action missing")
		}
	}
}
