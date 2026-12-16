package paymenthealth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMonitorFreshnessIsNotNodeReachability(t *testing.T) {
	now := time.Now()
	if MonitorStatus(nil, now) != "never_synced" {
		t.Fatal("never synced reported healthy")
	}
	for _, age := range []time.Duration{-time.Second, 91 * time.Second} {
		last := now.Add(-age)
		if MonitorStatus(&last, now) != "delayed" {
			t.Fatal("invalid timestamp reported current")
		}
	}
	last := now.Add(-90 * time.Second)
	if MonitorStatus(&last, now) != "recently_caught_up" {
		t.Fatal("fresh catch-up lost")
	}
	for _, v := range []string{"1h", "24h", "7d", ""} {
		if _, ok := Window(v); !ok {
			t.Fatal(v)
		}
	}
	if _, ok := Window("365d"); ok {
		t.Fatal("unbounded window allowed")
	}
}

func TestDatabaseCohortsReviewCandidatesAndContributionCoverage(t *testing.T) {
	ctx := context.Background()
	db := newTestDatabase(t)
	var err error
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	conf := uuid.NewString()
	if _, err = db.Exec(ctx, "INSERT INTO conferences VALUES($1,'berlin26')", conf); err != nil {
		t.Fatal(err)
	}
	add := func(provider, status, reference string, age time.Duration) {
		t.Helper()
		_, err := db.Exec(ctx, `INSERT INTO ticket_reservations VALUES($1,$2,$3,$4,$5,$6,$6,'private@example.invalid')`, uuid.NewString(), conf, status, provider, reference, now.Add(-age))
		if err != nil {
			t.Fatal(err)
		}
	}
	add("opennode", "fulfilled", "paid", time.Hour)
	add("opennode", "released", "expired", time.Hour)
	add("opennode", "pending", "issued", time.Hour)
	add("opennode", "pending", "", 3*time.Minute)
	add("opennode", "pending", "new", time.Minute)
	add("stripe", "fulfilled", "card", time.Hour)
	add("opennode", "pending", "old", 48*time.Hour)
	_, err = db.Exec(ctx, `INSERT INTO community_prize_pools VALUES('node','open'),('never','open');INSERT INTO community_payment_cursors VALUES('node',NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `UPDATE community_payment_cursors SET synced_at=$1 WHERE node_id='node'`, now.Add(-2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO community_payment_receipts VALUES('node','credited',1234,$1),('node','unattributed',9000,$1)`, now.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO community_pool_credits VALUES('node','credited')`)
	if err != nil {
		t.Fatal(err)
	}
	report, err := Load(ctx, db, now, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c := report.Checkouts[0]
	if c.Provider != "opennode" || c.Created != 5 || c.Completion.Eligible != 3 || c.Completion.Completed != 1 || c.Completion.Percent == nil || *c.Completion.Percent < 33 || *c.Completion.Percent > 34 {
		t.Fatalf("wrong cohort: %+v", c)
	}
	if report.IssuesTotal != 3 || len(report.Issues) != 3 || report.IssuesTruncated {
		t.Fatalf("wrong issues: %+v", report)
	}
	if report.Issues[0].Reason != "checkout_overdue" || report.Issues[2].Reason != "checkout_unlinked" {
		t.Fatal("wrong issue classification")
	}
	if report.Contributions.Received != 1 || report.Contributions.AmountMSat != 1234 || report.Contributions.AttemptsObserved || report.Contributions.CompletionPercent != nil {
		t.Fatal("unobserved attempts became a success rate")
	}
	if report.Monitors[0].Status != "never_synced" || report.Monitors[1].Status != "delayed" {
		t.Fatal("monitoring lag hidden")
	}
	// The report is read-only; pending reservations must remain pending.
	var pending int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM ticket_reservations WHERE status='pending'").Scan(&pending); err != nil || pending != 4 {
		t.Fatal("report mutated reservations")
	}
	for range 51 {
		add("opennode", "pending", "", time.Hour)
	}
	report, err = Load(ctx, db, now, 24*time.Hour)
	if err != nil || len(report.Issues) != IssueLimit || !report.IssuesTruncated || report.IssuesTotal != 54 {
		t.Fatalf("issue cap lost: %v %+v", err, report)
	}
	empty, err := Load(ctx, db, now.Add(8*24*time.Hour), time.Hour)
	if err != nil || len(empty.Checkouts) != 0 {
		t.Fatal("empty cohort must not report 100 percent")
	}
}
