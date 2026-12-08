package storage

import (
	"context"
	"fmt"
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

func TestFreeDiskBytes(t *testing.T) {
	free, err := FreeDiskBytes(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("free disk bytes: %v", err)
	}
	if free == 0 {
		t.Fatal("expected non-zero free disk bytes in temp dir")
	}
}
