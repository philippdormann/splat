package tracmetrics

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
)

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func monitorStore(t *testing.T) (*Store, *database.DB, *projects.Project, *issues.Store, *notifications.Store) {
	t.Helper()
	db, err := database.Open(t.TempDir() + "/mon.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ps := projects.NewStore(db)
	p, err := ps.Create("Demo", "demo", "production", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	iss := issues.NewStore(db)
	notif := notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!")
	s := NewStoreWithAlerts(db, Alerts{
		Issues: iss, Notifications: notif, Projects: ps, Logger: logger, PublicURL: "http://localhost:8080",
	})
	return s, db, p, iss, notif
}

func gaugeMonitor() MonitorInput {
	return MonitorInput{
		Name: "slow checkout", MetricName: "checkout.duration", MetricType: "distribution",
		Aggregate: "p95", WindowMinutes: 15, Comparison: "above", Threshold: 100,
	}
}

func monitorIssues(t *testing.T, iss *issues.Store, projectID int64) []*issues.Issue {
	t.Helper()
	list, _, err := iss.List(issues.ListFilter{ProjectID: projectID, Query: "Metric monitor"})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestMonitorValidation(t *testing.T) {
	s, _, p, _, _ := monitorStore(t)
	for name, mutate := range map[string]func(*MonitorInput){
		"no name":        func(in *MonitorInput) { in.Name = "" },
		"no metric":      func(in *MonitorInput) { in.MetricName = "" },
		"bad type":       func(in *MonitorInput) { in.MetricType = "set" },
		"bad aggregate":  func(in *MonitorInput) { in.Aggregate = "p95" },
		"bad window":     func(in *MonitorInput) { in.WindowMinutes = 2 },
		"huge window":    func(in *MonitorInput) { in.WindowMinutes = 5000 },
		"bad comparison": func(in *MonitorInput) { in.Comparison = "near" },
	} {
		in := gaugeMonitor()
		if name == "bad aggregate" {
			in.MetricType = "gauge"
		}
		mutate(&in)
		if _, err := s.CreateMonitor(context.Background(), p.ID, in); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	good := gaugeMonitor()
	good.MetricName = "checkout duration!"
	m, err := s.CreateMonitor(context.Background(), p.ID, good)
	if err != nil {
		t.Fatal(err)
	}
	if m.MetricName != "checkout_duration_" {
		t.Errorf("metric name not normalized: %q", m.MetricName)
	}
}

func TestMonitorLifecycle(t *testing.T) {
	s, _, p, iss, _ := monitorStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	m, err := s.CreateMonitor(ctx, p.ID, gaugeMonitor())
	if err != nil {
		t.Fatal(err)
	}

	// Breaching samples: interpolated p95 of [150,250] = 245 > 100.
	insert(t, s, p.ID,
		sample("checkout.duration", "distribution", 150, now.Add(-2*time.Minute), nil),
		sample("checkout.duration", "distribution", 250, now.Add(-time.Minute), nil),
	)
	if err := s.EvaluateOne(ctx, m, now); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetMonitor(p.ID, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "alerting" || got.LastValue == nil || *got.LastValue != 245 {
		t.Fatalf("after breach: status=%q last=%v, want alerting/245", got.Status, got.LastValue)
	}
	found := monitorIssues(t, iss, p.ID)
	if len(found) != 1 {
		t.Fatalf("issues = %d, want 1", len(found))
	}
	issueID := found[0].ID
	if !strings.Contains(found[0].Title, "Metric monitor: slow checkout") {
		t.Errorf("title = %q", found[0].Title)
	}
	count := found[0].EventCount

	// Still breaching: no duplicate issue, no count bump.
	if err := s.EvaluateOne(ctx, got, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	found = monitorIssues(t, iss, p.ID)
	if len(found) != 1 || found[0].EventCount != count {
		t.Fatalf("while breaching: issues=%d count=%d, want 1/%d", len(found), found[0].EventCount, count)
	}

	// Recovery: window now holds only a fast sample... the old samples
	// are outside a 15-minute window viewed 16 minutes later.
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 10, now.Add(15*time.Minute), nil))
	later := now.Add(16 * time.Minute)
	if err := s.EvaluateOne(ctx, got, later); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetMonitor(p.ID, m.ID)
	if got.Status != "ok" {
		t.Fatalf("after recovery status = %q, want ok", got.Status)
	}
	resolved, err := iss.Get(issueID)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Status != issues.StatusResolved {
		t.Errorf("issue status = %q, want resolved", resolved.Status)
	}

	// Breach again: the same issue reopens (regression), not a new one.
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 500, later.Add(-time.Minute), nil))
	if err := s.EvaluateOne(ctx, got, later); err != nil {
		t.Fatal(err)
	}
	found = monitorIssues(t, iss, p.ID)
	if len(found) != 1 {
		t.Fatalf("after re-breach issues = %d, want the same 1", len(found))
	}
	if found[0].Status != issues.StatusUnresolved || found[0].ReopenedCount < 1 {
		t.Errorf("reopened issue = %+v status=%q", found[0], found[0].Status)
	}
	_ = issueID
}

func TestMonitorMutedIssueSuppressesAlerts(t *testing.T) {
	s, db, p, iss, notif := monitorStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	integ, err := notif.CreateIntegration(notifications.Integration{
		Name: "hook", Provider: "generic", IsEnabled: true,
		Credentials: map[string]any{"url": "https://example.com/hook"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := notif.CreateRule(notifications.Rule{
		Name: "new issue", ProjectID: sql.NullInt64{Int64: p.ID, Valid: true},
		NotifyNewIssue: true, CooldownSeconds: 0,
		Integrations: []notifications.RuleIntegration{{IntegrationID: integ.ID}},
	}); err != nil {
		t.Fatal(err)
	}

	m, err := s.CreateMonitor(ctx, p.ID, gaugeMonitor())
	if err != nil {
		t.Fatal(err)
	}
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 500, now.Add(-time.Minute), nil))
	if err := s.EvaluateOne(ctx, m, now); err != nil {
		t.Fatal(err)
	}
	queued := func() int64 {
		var n int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM notification_queue`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if queued() != 1 {
		t.Fatalf("queued = %d, want 1 alert for the new issue", queued())
	}

	// Mute the issue, recover, breach again: no new alert is queued.
	found := monitorIssues(t, iss, p.ID)
	if len(found) != 1 {
		t.Fatalf("issues = %d", len(found))
	}
	if err := iss.SetStatus(found[0].ID, issues.StatusMuted); err != nil {
		t.Fatal(err)
	}
	later := now.Add(16 * time.Minute)
	got, _ := s.GetMonitor(p.ID, m.ID)
	if err := s.EvaluateOne(ctx, got, later); err != nil {
		t.Fatal(err)
	}
	// No samples in the new window: avg-like aggregates keep state; p95
	// also has no value, so add a fast sample and re-evaluate to recover.
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 5, later.Add(-time.Minute), nil))
	got, _ = s.GetMonitor(p.ID, m.ID)
	if err := s.EvaluateOne(ctx, got, later); err != nil {
		t.Fatal(err)
	}
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 500, later.Add(-30*time.Second), nil))
	if err := s.EvaluateOne(ctx, got, later); err != nil {
		t.Fatal(err)
	}
	if queued() != 1 {
		t.Errorf("queued = %d, want still 1 (muted suppresses)", queued())
	}
}

func TestMonitorUpdateResetsAndDeleteResolves(t *testing.T) {
	s, _, p, iss, _ := monitorStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	m, err := s.CreateMonitor(ctx, p.ID, gaugeMonitor())
	if err != nil {
		t.Fatal(err)
	}
	insert(t, s, p.ID, sample("checkout.duration", "distribution", 500, now.Add(-time.Minute), nil))
	if err := s.EvaluateOne(ctx, m, now); err != nil {
		t.Fatal(err)
	}
	found := monitorIssues(t, iss, p.ID)
	if len(found) != 1 {
		t.Fatalf("issues = %d, want 1", len(found))
	}
	issueID := found[0].ID

	// Editing the rule starts the monitor over and resolves its issue.
	edit := gaugeMonitor()
	edit.Threshold = 1000
	if _, err := s.UpdateMonitor(ctx, p.ID, m.ID, edit); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetMonitor(p.ID, m.ID)
	if got.Status != "ok" || got.LastValue != nil {
		t.Errorf("after edit status=%q last=%v, want ok/nil", got.Status, got.LastValue)
	}
	resolved, _ := iss.Get(issueID)
	if resolved.Status != issues.StatusResolved {
		t.Errorf("issue after edit = %q, want resolved", resolved.Status)
	}

	// Editing only the name keeps the state machine untouched... but our
	// threshold edit above already reset; breach again, rename, verify
	// the issue stays open.
	edit.Threshold = 100
	if _, err := s.UpdateMonitor(ctx, p.ID, m.ID, edit); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetMonitor(p.ID, m.ID)
	if err := s.EvaluateOne(ctx, got, now); err != nil {
		t.Fatal(err)
	}
	rename := gaugeMonitor()
	rename.Name = "renamed monitor"
	if _, err := s.UpdateMonitor(ctx, p.ID, m.ID, rename); err != nil {
		t.Fatal(err)
	}
	resolved, _ = iss.Get(issueID)
	if resolved.Status != issues.StatusUnresolved {
		t.Errorf("issue after rename = %q, want unresolved", resolved.Status)
	}

	// Deleting resolves the open issue and removes the monitor.
	if err := s.DeleteMonitor(ctx, p.ID, m.ID); err != nil {
		t.Fatal(err)
	}
	resolved, _ = iss.Get(issueID)
	if resolved.Status != issues.StatusResolved {
		t.Errorf("issue after delete = %q, want resolved", resolved.Status)
	}
	if _, err := s.GetMonitor(p.ID, m.ID); err != ErrNotFound {
		t.Errorf("deleted monitor err = %v, want ErrNotFound", err)
	}
}
