// Package storage reports how much disk the instance is using and offers
// manual cleanup. On a self-hosted box nobody else notices the disk filling
// up, so the settings page shows the database size plus per-table row
// counts, with one-click cleanup. New SQLite files use incremental
// auto-vacuum, so each cleanup gives freed pages back to disk; legacy files
// need a one-time compact before that works.
package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/philippdormann/splat/internal/database"
)

// Tables we report row counts for. Queried best-effort: a table missing on
// an older database is skipped, not an error.
var reportedTables = []string{
	"projects",
	"issues",
	"events",
	"sessions",
	"notification_queue",
	"notification_rules",
	"integrations",
	"notification_rule_integrations",
	"trace_metrics",
	"source_maps",
	"api_keys",
}

type TableUsage struct {
	Name string `json:"name"`
	Rows int64  `json:"rows"`
}

type Usage struct {
	Driver    string       `json:"driver"`
	SizeBytes int64        `json:"sizeBytes"`
	Tables    []TableUsage `json:"tables"`
}

type Store struct {
	db     *database.DB
	dbPath string // sqlite file path; empty on postgres
}

func NewStore(db *database.DB, dbPath string) *Store {
	if db.IsPostgres() {
		dbPath = ""
	}
	return &Store{db: db, dbPath: dbPath}
}

// Usage returns the database size plus one row count per known table.
func (s *Store) Usage(ctx context.Context) (Usage, error) {
	u := Usage{Driver: string(s.db.Driver()), Tables: []TableUsage{}}
	size, err := s.dbSize(ctx)
	if err != nil {
		return u, err
	}
	u.SizeBytes = size
	for _, t := range reportedTables {
		var n int64
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+t).Scan(&n); err != nil {
			// Table may not exist on databases migrated before it was
			// introduced - skip it rather than failing the whole report.
			continue
		}
		u.Tables = append(u.Tables, TableUsage{Name: t, Rows: n})
	}
	return u, nil
}

func (s *Store) dbSize(ctx context.Context) (int64, error) {
	if s.db.IsPostgres() {
		var n int64
		if err := s.db.QueryRowContext(ctx, `SELECT pg_database_size(current_database())`).Scan(&n); err != nil {
			return 0, err
		}
		return n, nil
	}
	// SQLite: main file plus WAL/sidecar files while running.
	var total int64
	for _, p := range []string{s.dbPath, s.dbPath + "-wal", s.dbPath + "-shm"} {
		if fi, err := os.Stat(p); err == nil {
			total += fi.Size()
		}
	}
	return total, nil
}

// Vacuum gives freed pages back to disk. On SQLite this is an incremental
// vacuum (cheap, no full rewrite) plus a checkpoint so the file actually
// shrinks in WAL mode. On legacy SQLite files it is a no-op until Compact
// has run once. On Postgres it is VACUUM (ANALYZE), which never rewrites the
// whole database.
func (s *Store) Vacuum(ctx context.Context) error {
	if s.db.IsPostgres() {
		_, err := s.db.ExecContext(ctx, `VACUUM (ANALYZE)`)
		return err
	}
	return s.db.ReleaseFreedPages(ctx)
}

// InsufficientDiskError reports that a full vacuum cannot fit on the volume.
type InsufficientDiskError struct {
	Need uint64
	Have uint64
}

func (e *InsufficientDiskError) Error() string {
	return fmt.Sprintf("not enough free disk space to compact: need about %d bytes, have %d bytes free", e.Need, e.Have)
}

// FreeDiskBytes reports free bytes on the filesystem containing path.
func FreeDiskBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(path), &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// CheckFreeSpace preflights a full vacuum, which writes a copy of the whole
// database. Callers should surface the error before starting a compaction.
func (s *Store) CheckFreeSpace(ctx context.Context) error {
	if s.db.IsPostgres() {
		return nil
	}
	size, err := s.dbSize(ctx)
	if err != nil {
		return err
	}
	free, err := FreeDiskBytes(s.dbPath)
	if err != nil {
		return err
	}
	need := uint64(size) + uint64(size)/10 // small headroom for WAL/sort files
	if !hasRoomForCompact(need, free) {
		return &InsufficientDiskError{Need: need, Have: free}
	}
	return nil
}

func hasRoomForCompact(need, free uint64) bool { return free >= need }

// Compact rewrites a legacy SQLite file once so it uses incremental
// auto-vacuum; afterwards every cleanup releases freed pages without a full
// rewrite. CheckFreeSpace must pass first. Postgres reclaims space itself.
func (s *Store) Compact(ctx context.Context) error {
	if s.db.IsPostgres() {
		return nil
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The pragma alone cannot convert a file with tables; VACUUM applies it.
	// Both statements must share one connection.
	if _, err := conn.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	_, _ = conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return nil
}
