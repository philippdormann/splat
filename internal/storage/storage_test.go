package storage

import (
	"context"
	"path/filepath"
	"testing"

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
