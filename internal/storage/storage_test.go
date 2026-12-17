package storage

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

func TestUsageOnFreshDB(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	_ = p

	s := NewStore(db, filepath.Join(t.TempDir(), "test.db"))
	u, err := s.Usage(context.Background())
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if u.Driver != "sqlite" {
		t.Fatalf("driver = %q, want sqlite", u.Driver)
	}
	got := map[string]int64{}
	for _, tb := range u.Tables {
		got[tb.Name] = tb.Rows
	}
	if got["projects"] != 1 {
		t.Fatalf("projects rows = %d, want 1", got["projects"])
	}
	if _, ok := got["events"]; !ok {
		t.Fatal("expected events table in usage report")
	}
	// source_maps exists since migration 0007; a genuinely unknown table
	// must be skipped, not fatal (covered implicitly - no error above).
	if _, ok := got["source_maps"]; !ok {
		t.Fatal("expected source_maps table in usage report")
	}
}

func TestAgeBuckets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO issues(project_id, fingerprint, title, first_seen, last_seen) VALUES(?,?,?,?,?)`,
		p.ID, "fingerprint", "Title", now, now); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	var issueID int64
	if err := db.QueryRow(`SELECT id FROM issues WHERE project_id = ?`, p.ID).Scan(&issueID); err != nil {
		t.Fatalf("find issue: %v", err)
	}

	// One event in each bucket: 0-7, 7-14, 14-30, 30-90, 90-180,
	// 180-365 days and older than 365 days.
	days := []int{3, 10, 20, 60, 120, 200, 400}
	for i, d := range days {
		ts := time.Now().UTC().AddDate(0, 0, -d).Format(time.RFC3339Nano)
		if _, err := db.Exec(`INSERT INTO events(event_id, issue_id, project_id, timestamp) VALUES(?,?,?,?)`,
			fmt.Sprintf("event-%d", i), issueID, p.ID, ts); err != nil {
			t.Fatalf("insert event %d: %v", i, err)
		}
	}

	age, err := NewStore(db, path).Age(ctx)
	if err != nil {
		t.Fatalf("age: %v", err)
	}
	if len(age.Buckets) != len(days) {
		t.Fatalf("buckets = %d, want %d", len(age.Buckets), len(days))
	}
	for i, b := range age.Buckets {
		if b.Events != 1 {
			upper := "365+"
			if i < len(age.Bounds) {
				upper = fmt.Sprintf("%d", age.Bounds[i])
			}
			t.Errorf("bucket %d (%s days): events = %d, want 1 (all buckets: %+v)", i, upper, b.Events, age.Buckets)
		}
	}
}

func TestVacuum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	s := NewStore(db, path)
	if err := s.Vacuum(context.Background()); err != nil {
		t.Fatalf("vacuum: %v", err)
	}
}

func TestOneTimeCompactForLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	s := NewStore(db, path)

	if needed := s.Compaction(ctx)["needed"]; needed != false {
		t.Fatalf("new database: needed = %v, want false", needed)
	}

	// Simulate a database created by an older release: no auto-vacuum.
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA auto_vacuum = NONE`); err != nil {
		t.Fatalf("set auto_vacuum: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		t.Fatalf("downgrade vacuum: %v", err)
	}
	conn.Close()
	if needed := s.Compaction(ctx)["needed"]; needed != true {
		t.Fatalf("legacy database: needed = %v, want true", needed)
	}

	if err := s.CheckFreeSpace(ctx); err != nil {
		t.Fatalf("free-space precheck on small temp db: %v", err)
	}
	if !hasRoomForCompact(100, 100) || hasRoomForCompact(100, 99) {
		t.Fatal("hasRoomForCompact must require free >= need")
	}
	if err := s.Compact(ctx); err != nil {
		t.Fatalf("compact: %v", err)
	}
	var mode int
	if err := db.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil || mode != 2 {
		t.Fatalf("auto_vacuum after compact = %d, err = %v; want 2", mode, err)
	}
	if needed := s.Compaction(ctx)["needed"]; needed != false {
		t.Fatalf("compacted database: needed = %v, want false", needed)
	}
}

func TestRetentionSourceMapsAndCheckIns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	s := NewStore(db, path)
	days := func(d int) *int { return &d }
	rs := RetentionSettings{Defaults: RetentionWindows{
		SourceMapsDays: days(30),
		CheckInsDays:   days(30),
	}}
	if err := s.SaveRetention(rs); err != nil {
		t.Fatalf("save retention: %v", err)
	}
	// Source maps age by last use: one unused for 60d (deleted), one
	// uploaded 60d ago but used yesterday (kept).
	old := time.Now().UTC().AddDate(0, 0, -60).Format(time.RFC3339Nano)
	recent := time.Now().UTC().AddDate(0, 0, -1).Format(time.RFC3339Nano)
	for _, row := range [][3]string{{"old.js", old, old}, {"live.js", old, recent}} {
		if _, err := db.Exec(`INSERT INTO source_maps (project_id, release, bundle_url, content, size_bytes, created_at, last_used_at) VALUES (?, '1', ?, 'x', 1, ?, ?)`,
			p.ID, row[0], row[1], row[2]); err != nil {
			t.Fatalf("insert source map: %v", err)
		}
	}
	// Check-ins age by received_at via their monitor's project.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := db.Exec(`INSERT INTO monitors (project_id, slug, schedule_type, schedule_value, timezone, created_at, updated_at) VALUES (?, 'job', 'crontab', '0 * * * *', 'UTC', ?, ?)`, p.ID, now, now)
	if err != nil {
		t.Fatalf("insert monitor: %v", err)
	}
	monitorID, _ := res.LastInsertId()
	for _, row := range [][2]string{{"old-checkin", old}, {"new-checkin", recent}} {
		if _, err := db.Exec(`INSERT INTO monitor_checkins (monitor_id, environment, check_in_id, status, received_at) VALUES (?, 'production', ?, 'ok', ?)`,
			monitorID, row[0], row[1]); err != nil {
			t.Fatalf("insert check-in: %v", err)
		}
	}
	preview := s.Preview(ctx, s.GetRetention(), nil)
	if preview["source_maps"] != 1 || preview["check_ins"] != 1 {
		t.Fatalf("preview = %v, want source_maps=1 check_ins=1", preview)
	}
	removed := map[string]int64{"events": 0, "transactions": 0, "logs": 0, "source_maps": 0, "check_ins": 0}
	if err := s.enforceRetention(ctx, s.GetRetention(), nil, removed, NewCleanupJob()); err != nil {
		t.Fatalf("enforce: %v", err)
	}
	if removed["source_maps"] != 1 || removed["check_ins"] != 1 {
		t.Fatalf("removed = %v, want one of each", removed)
	}
	var mapsLeft, checkinsLeft int
	if err := db.QueryRow(`SELECT COUNT(*) FROM source_maps WHERE bundle_url = 'live.js'`).Scan(&mapsLeft); err != nil || mapsLeft != 1 {
		t.Fatalf("live map must survive: left=%d err=%v", mapsLeft, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM monitor_checkins WHERE check_in_id = 'new-checkin'`).Scan(&checkinsLeft); err != nil || checkinsLeft != 1 {
		t.Fatalf("recent check-in must survive: left=%d err=%v", checkinsLeft, err)
	}
	// Defaults round-trip: source maps forever when unset on a fresh DB
	// is covered by GetRetention returning nil for a negative fallback;
	// here the saved 30 must come back.
	got := s.GetRetention().Defaults
	if got.SourceMapsDays == nil || *got.SourceMapsDays != 30 || got.CheckInsDays == nil || *got.CheckInsDays != 30 {
		t.Fatalf("saved defaults = %+v", got)
	}
}

func TestRetentionMetricsWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	s := NewStore(db, path)
	days := func(d int) *int { return &d }
	rs := RetentionSettings{Defaults: RetentionWindows{MetricsDays: days(30)}}
	if err := s.SaveRetention(rs); err != nil {
		t.Fatalf("save retention: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -60)
	recent := time.Now().UTC().AddDate(0, 0, -1)
	for _, tc := range []struct {
		name string
		ts   time.Time
	}{{"old.metric", old}, {"new.metric", recent}} {
		if _, err := db.Exec(`INSERT INTO trace_metrics (project_id, name, metric_type, value, timestamp, received_at)
			VALUES (?, ?, 'counter', 1, ?, ?)`, p.ID, tc.name, tc.ts.Format(time.RFC3339Nano), tc.ts.Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert sample: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO trace_metric_rollups (project_id, name, metric_type, bucket, samples, weight_sum, value_sum, min_value, max_value, last_at)
			VALUES (?, ?, 'counter', ?, 1, 1, 1, 1, 1, ?)`, p.ID, tc.name, tc.ts.Format("2006-01-02T15:04:05Z"), tc.ts.Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert rollup: %v", err)
		}
	}
	preview := s.Preview(ctx, s.GetRetention(), nil)
	if preview["metrics"] != 1 {
		t.Fatalf("preview metrics = %d, want 1 (%v)", preview["metrics"], preview)
	}
	removed := map[string]int64{"metrics": 0}
	if err := s.enforceRetention(ctx, s.GetRetention(), nil, removed, NewCleanupJob()); err != nil {
		t.Fatalf("enforce: %v", err)
	}
	if removed["metrics"] != 1 {
		t.Fatalf("removed metrics = %d, want 1", removed["metrics"])
	}
	var samples, rollups int
	if err := db.QueryRow(`SELECT COUNT(*) FROM trace_metrics WHERE project_id = ?`, p.ID).Scan(&samples); err != nil || samples != 1 {
		t.Fatalf("samples left = %d err=%v, want exactly the recent one", samples, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM trace_metric_rollups WHERE project_id = ?`, p.ID).Scan(&rollups); err != nil || rollups != 1 {
		t.Fatalf("rollups left = %d err=%v, want 1", rollups, err)
	}
	got := s.GetRetention().Defaults
	if got.MetricsDays == nil || *got.MetricsDays != 30 {
		t.Fatalf("saved metrics default = %+v", got.MetricsDays)
	}
}

func TestRetentionTickRunsWhenDueAndReschedules(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	s := NewStore(db, filepath.Join(t.TempDir(), "test.db"))
	job := NewCleanupJob()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// No schedule exists (operator never saved storage settings): inert.
	s.runRetentionTick(db, job, logger)
	if st := job.Status(); st.State != "idle" {
		t.Fatalf("no schedule must stay idle, got %q", st.State)
	}

	// A due schedule (settings save pokes next_run_at) starts a run and
	// reschedules a day out.
	past := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO scheduler_state (key, next_run_at) VALUES ('storage_cleanup', ?)`, past); err != nil {
		t.Fatal(err)
	}
	s.runRetentionTick(db, job, logger)
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := job.Status()
		if st.State == "done" || st.State == "error" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention run did not finish, state=%q", st.State)
		}
		time.Sleep(20 * time.Millisecond)
	}
	var nextAt string
	if err := db.QueryRow(`SELECT next_run_at FROM scheduler_state WHERE key = 'storage_cleanup'`).Scan(&nextAt); err != nil {
		t.Fatal(err)
	}
	next, err := time.Parse(time.RFC3339Nano, nextAt)
	if err != nil {
		t.Fatalf("next_run_at %q unparseable: %v", nextAt, err)
	}
	if until := time.Until(next); until < retentionInterval-time.Hour {
		t.Fatalf("next run rescheduled too soon: %v", until)
	}
}

func TestFreeDiskBytes(t *testing.T) {
	free, err := FreeDiskBytes(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("free disk bytes: %v", err)
	}
	if free == 0 {
		t.Fatal("expected non-zero free disk bytes in temp dir")
	}
}
