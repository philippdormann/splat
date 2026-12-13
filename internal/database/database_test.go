package database

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRunsMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	for _, table := range []string{"projects", "issues", "events", "admin_users", "sessions", "integrations", "notification_rule_integrations", "notification_queue", "span_descriptions"} {
		var name string
		if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name); err != nil {
			t.Fatalf("expected table %q to exist: %v", table, err)
		}
	}

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&count); err != nil || count == 0 {
		t.Fatalf("expected at least one recorded migration, count=%d err=%v", count, err)
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db1, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	db1.Close()

	// Reopening an already-migrated database must not re-run migrations
	// (which would fail on CREATE TABLE of an existing table) or error.
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer db2.Close()
}

// TestOpenPostgresMigrations runs the Postgres migration tree against a
// real server (SPLAT_TEST_DATABASE_URL, see the postgres CI job) and
// asserts it lands at the same schema version as SQLite. This is the
// only Postgres coverage in the suite; the store tests still run on
// SQLite unless they grow a driver switch.
func TestOpenPostgresMigrations(t *testing.T) {
	url := os.Getenv("SPLAT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("SPLAT_TEST_DATABASE_URL not set")
	}
	sqliteDB, err := Open(filepath.Join(t.TempDir(), "parity.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	var sqliteCount int
	if err := sqliteDB.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&sqliteCount); err != nil {
		t.Fatalf("sqlite migration count: %v", err)
	}
	sqliteDB.Close()

	db, err := OpenPostgres(url)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	for _, table := range []string{"projects", "issues", "events", "sessions", "integrations", "notification_queue", "span_descriptions"} {
		var exists bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = ?)`, table).Scan(&exists); err != nil || !exists {
			t.Fatalf("postgres table %q missing (exists=%v err=%v)", table, exists, err)
		}
	}
	var pgCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&pgCount); err != nil {
		t.Fatalf("postgres migration count: %v", err)
	}
	if pgCount != sqliteCount {
		t.Fatalf("migration parity: postgres=%d sqlite=%d", pgCount, sqliteCount)
	}
	db.Close()

	// Reopen must be idempotent on Postgres too.
	db2, err := OpenPostgres(url)
	if err != nil {
		t.Fatalf("reopen postgres: %v", err)
	}
	db2.Close()
}

func TestNewDatabaseUsesIncrementalAutoVacuum(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	var mode int
	if err := db.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil {
		t.Fatalf("read auto_vacuum: %v", err)
	}
	if mode != 2 {
		t.Fatalf("auto_vacuum = %d, want 2 (incremental)", mode)
	}
	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal_mode = %q, err = %v; want wal", journal, err)
	}
	db.Close()

	// The setting is stored in the file header, so it survives reopening.
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	if err := db2.QueryRow(`PRAGMA auto_vacuum`).Scan(&mode); err != nil || mode != 2 {
		t.Fatalf("auto_vacuum after reopen = %d, err = %v; want 2", mode, err)
	}
}

func TestReleaseFreedPagesShrinksFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TABLE blob_test (id INTEGER PRIMARY KEY, v BLOB)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for i := 0; i < 200; i++ {
		if _, err := db.Exec(`INSERT INTO blob_test (v) VALUES (randomblob(4000))`); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	before := fi.Size()

	if _, err := db.Exec(`DELETE FROM blob_test`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var freelist int64
	if err := db.QueryRow(`PRAGMA freelist_count`).Scan(&freelist); err != nil || freelist == 0 {
		t.Fatalf("freelist = %d, err = %v; want free pages after delete", freelist, err)
	}
	if err := db.ReleaseFreedPages(ctx); err != nil {
		t.Fatalf("release freed pages: %v", err)
	}
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatalf("stat after release: %v", err)
	}
	if fi.Size() >= before {
		t.Fatalf("file did not shrink: before %d bytes, after %d bytes", before, fi.Size())
	}
	if err := db.QueryRow(`PRAGMA freelist_count`).Scan(&freelist); err != nil || freelist != 0 {
		t.Fatalf("freelist = %d, err = %v; want 0", freelist, err)
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	_, err = db.Exec(`INSERT INTO issues (project_id, fingerprint, title, status, first_seen, last_seen) VALUES (999, 'x', 'x', 'unresolved', '2024-01-01', '2024-01-01')`)
	if err == nil {
		t.Fatal("expected foreign key violation when inserting an issue for a non-existent project")
	}
}
