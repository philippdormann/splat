package crons

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func newTestStore(t *testing.T) (*Store, *database.DB, *projects.Project, *issues.Store) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "crons.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	projectStore := projects.NewStore(db)
	p, err := projectStore.Create("Demo", "demo", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(discard{}, nil))
	iss := issues.NewStore(db)
	store := NewStore(db, Alerts{
		Issues: iss, Notifications: notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!"),
		Projects: projectStore, Logger: logger, PublicURL: "http://localhost:8080",
	})
	return store, db, p, iss
}

func checkIn(slug, status, env string, config *sentryprotocol.CheckInConfig) *sentryprotocol.CheckIn {
	return &sentryprotocol.CheckIn{MonitorSlug: slug, Status: status, Environment: env, MonitorConfig: config}
}

func cronIssues(t *testing.T, iss *issues.Store, projectID int64) []*issues.Issue {
	t.Helper()
	list, _, err := iss.List(issues.ListFilter{ProjectID: projectID, Query: "Cron monitor"})
	if err != nil {
		t.Fatalf("list cron issues: %v", err)
	}
	return list
}

func TestIngestAutoCreatesMonitorAndEnvironments(t *testing.T) {
	store, _, p, _ := newTestStore(t)
	ctx := context.Background()
	margin, runtime := 5, 30
	cfg := &sentryprotocol.CheckInConfig{
		Schedule:      sentryprotocol.CheckInSchedule{Type: "crontab", Value: "0 2 * * *"},
		Timezone:      "Europe/Berlin",
		CheckinMargin: &margin,
		MaxRuntime:    &runtime,
	}
	for _, env := range []string{"production", "staging"} {
		if err := store.Ingest(ctx, p, checkIn("nightly", "ok", env, cfg)); err != nil {
			t.Fatalf("ingest %s: %v", env, err)
		}
	}

	views, err := store.List(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("monitors = %d, want 1", len(views))
	}
	m := views[0]
	if m.Slug != "nightly" || m.ScheduleType != "crontab" || m.ScheduleValue != "0 2 * * *" || m.Timezone != "Europe/Berlin" || m.CheckinMargin != 5 || m.MaxRuntime != 30 {
		t.Fatalf("auto-created config = %+v", m.Monitor)
	}
	if m.NextRunAt.IsZero() {
		t.Fatal("next run preview missing")
	}
	if len(m.Environments) != 2 {
		t.Fatalf("environments = %d, want 2", len(m.Environments))
	}
	for _, env := range m.Environments {
		if env.Status != "ok" || env.LastCheckinAt.IsZero() || env.NextRunAt.IsZero() {
			t.Fatalf("env state = %+v", env)
		}
	}
	checkins, err := store.Checkins(p.ID, m.ID, 10)
	if err != nil || len(checkins) != 2 {
		t.Fatalf("check-ins = %d, err = %v", len(checkins), err)
	}
}

func TestFailureOpensIssueAndRecoveryResolves(t *testing.T) {
	store, _, p, iss := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Create(p.ID, Input{Slug: "job", Name: "Job", ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Ingest(ctx, p, checkIn("job", "error", "production", nil)); err != nil {
		t.Fatal(err)
	}
	found := cronIssues(t, iss, p.ID)
	if len(found) != 1 || found[0].Status != issues.StatusUnresolved || !strings.Contains(found[0].Title, "failed") {
		t.Fatalf("issues after failure = %+v", found)
	}
	views, _ := store.List(p.ID)
	if views[0].Environments[0].IssueID != found[0].ID {
		t.Fatal("open issue not tracked on environment")
	}
	if err := store.Ingest(ctx, p, checkIn("job", "ok", "production", nil)); err != nil {
		t.Fatal(err)
	}
	found = cronIssues(t, iss, p.ID)
	if len(found) != 1 || found[0].Status != issues.StatusResolved {
		t.Fatalf("issues after recovery = %+v", found)
	}
	views, _ = store.List(p.ID)
	if views[0].Environments[0].IssueID != 0 {
		t.Fatal("resolved issue still tracked")
	}
}

func TestWatcherMissedAndMute(t *testing.T) {
	store, db, p, iss := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Create(p.ID, Input{Slug: "hourly", Name: "Hourly", ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Ingest(ctx, p, checkIn("hourly", "ok", "production", nil)); err != nil {
		t.Fatal(err)
	}
	// Simulate a missed deadline without waiting an hour.
	if _, err := db.Exec(`UPDATE monitor_environments SET expected_at = ?`, stamp(time.Now().UTC().Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatal(err)
	}
	found := cronIssues(t, iss, p.ID)
	if len(found) != 1 || !strings.Contains(found[0].Title, "missed") {
		t.Fatalf("issues after miss = %+v", found)
	}

	// A muted monitor records check-ins but must not open new issues.
	views, _ := store.List(p.ID)
	if err := store.SetMute(p.ID, views[0].ID, time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.Ingest(ctx, p, checkIn("hourly", "ok", "staging", nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE monitor_environments SET expected_at = ? WHERE environment = 'staging'`, stamp(time.Now().UTC().Add(-2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(cronIssues(t, iss, p.ID)); got != 1 {
		t.Fatalf("issues while muted = %d, want 1", got)
	}
}

func TestWatcherTooLong(t *testing.T) {
	store, db, p, iss := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Create(p.ID, Input{Slug: "longjob", Name: "Long job", ScheduleType: "interval", ScheduleValue: "1d", Timezone: "UTC", MaxRuntime: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.Ingest(ctx, p, checkIn("longjob", "in_progress", "production", nil)); err != nil {
		t.Fatal(err)
	}
	started := stamp(time.Now().UTC().Add(-2 * time.Hour))
	if _, err := db.Exec(`UPDATE monitor_environments SET pending_started_at = ?, expected_at = ?`, started, stamp(time.Now().UTC().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := store.Check(ctx); err != nil {
		t.Fatal(err)
	}
	found := cronIssues(t, iss, p.ID)
	if len(found) != 1 || !strings.Contains(found[0].Title, "too long") {
		t.Fatalf("issues after overlong job = %+v", found)
	}
}

func TestFailureAndRecoveryTolerances(t *testing.T) {
	store, _, p, iss := newTestStore(t)
	ctx := context.Background()
	if _, err := store.Create(p.ID, Input{
		Slug: "tolerant", Name: "Tolerant", ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC",
		FailureTolerance: 1, RecoveryTolerance: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// One failure is tolerated; the second opens an issue.
	_ = store.Ingest(ctx, p, checkIn("tolerant", "error", "production", nil))
	if got := len(cronIssues(t, iss, p.ID)); got != 0 {
		t.Fatalf("issues after 1 failure = %d, want 0", got)
	}
	_ = store.Ingest(ctx, p, checkIn("tolerant", "error", "production", nil))
	if got := len(cronIssues(t, iss, p.ID)); got != 1 {
		t.Fatalf("issues after 2 failures = %d, want 1", got)
	}
	// One success is tolerated; the second resolves.
	_ = store.Ingest(ctx, p, checkIn("tolerant", "ok", "production", nil))
	if got := cronIssues(t, iss, p.ID)[0].Status; got != issues.StatusUnresolved {
		t.Fatalf("status after 1 success = %s", got)
	}
	_ = store.Ingest(ctx, p, checkIn("tolerant", "ok", "production", nil))
	if got := cronIssues(t, iss, p.ID)[0].Status; got != issues.StatusResolved {
		t.Fatalf("status after 2 successes = %s", got)
	}
}

func TestCheckinsPurgeAfter90Days(t *testing.T) {
	store, db, p, _ := newTestStore(t)
	ctx := context.Background()
	if err := store.Ingest(ctx, p, checkIn("old", "ok", "production", nil)); err != nil {
		t.Fatal(err)
	}
	old := stamp(time.Now().UTC().AddDate(0, 0, -91))
	if _, err := db.Exec(`UPDATE monitor_checkins SET received_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	n, err := store.Purge(ctx, time.Now().UTC().AddDate(0, 0, -checkinRetentionDays))
	if err != nil || n != 1 {
		t.Fatalf("purge = %d, %v; want 1", n, err)
	}
	views, _ := store.List(p.ID)
	checkins, err := store.Checkins(p.ID, views[0].ID, 10)
	if err != nil || len(checkins) != 0 {
		t.Fatalf("check-ins after purge = %d, %v", len(checkins), err)
	}
}

func TestPurgeByRetentionWindowAndCap(t *testing.T) {
	store, db, p, _ := newTestStore(t)
	ctx := context.Background()
	if err := store.Ingest(ctx, p, checkIn("capped", "ok", "production", nil)); err != nil {
		t.Fatal(err)
	}
	views, _ := store.List(p.ID)
	monitorID := views[0].ID
	now := time.Now().UTC()
	// One check-in older than the configured 7-day window, plus 725
	// recent ones (cap is 720 per monitor/environment).
	if _, err := db.Exec(`INSERT INTO monitor_checkins (monitor_id, environment, check_in_id, status, received_at) VALUES (?, 'production', 'ancient', 'ok', ?)`,
		monitorID, stamp(now.AddDate(0, 0, -30))); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxCheckinsPerMonitorEnv+5; i++ {
		ts := stamp(now.Add(-time.Duration(maxCheckinsPerMonitorEnv+5-i) * time.Minute))
		if _, err := db.Exec(`INSERT INTO monitor_checkins (monitor_id, environment, check_in_id, status, received_at) VALUES (?, 'production', ?, 'ok', ?)`,
			monitorID, fmt.Sprintf("c%d", i), ts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO instance_settings (key, value) VALUES ('retention_default_check_ins', '7') ON CONFLICT(key) DO UPDATE SET value = excluded.value`); err != nil {
		t.Fatalf("set retention default: %v", err)
	}
	if _, err := store.PurgeByRetention(ctx); err != nil {
		t.Fatalf("purge by retention: %v", err)
	}
	var total int
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_checkins`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != maxCheckinsPerMonitorEnv {
		t.Fatalf("check-ins after purge = %d, want cap %d (age window + cap applied)", total, maxCheckinsPerMonitorEnv)
	}
	var ancient int
	_ = db.QueryRow(`SELECT COUNT(*) FROM monitor_checkins WHERE check_in_id = 'ancient'`).Scan(&ancient)
	if ancient != 0 {
		t.Fatal("check-in past the configured window survived")
	}
}

func TestCRUDAndValidation(t *testing.T) {
	store, _, p, _ := newTestStore(t)
	if _, err := store.Create(p.ID, Input{Slug: "", ScheduleType: "interval", ScheduleValue: "1h"}); err == nil {
		t.Fatal("empty slug accepted")
	}
	if _, err := store.Create(p.ID, Input{Slug: "bad", ScheduleType: "crontab", ScheduleValue: "* * *"}); err == nil {
		t.Fatal("bad schedule accepted")
	}
	m, err := store.Create(p.ID, Input{Slug: "a", Name: "A", ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := store.Update(p.ID, m.ID, Input{Slug: "a", Name: "Renamed", ScheduleType: "crontab", ScheduleValue: "*/5 * * * *", Timezone: "UTC"})
	if err != nil || updated.Name != "Renamed" || updated.ScheduleValue != "*/5 * * * *" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if _, err := store.Get(p.ID, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(p.ID, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(p.ID, m.ID); err != ErrNotFound {
		t.Fatalf("get after delete = %v, want ErrNotFound", err)
	}
}
