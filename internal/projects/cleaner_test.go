package projects

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/philippdormann/splat/internal/database"
)

func testStore(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "delete.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db), db
}

func testCleaner(db *database.DB) *Cleaner {
	return NewCleaner(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func countRows(t *testing.T, db *database.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestDeleteTombstonesProjectImmediately(t *testing.T) {
	store, db := testStore(t)
	p, err := store.Create("My Project", "my-project", "production", "", 90)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	name, slug, key := p.Name, p.Slug, p.PublicKey

	if err := store.Delete(p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := store.Get(p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after delete = %v, want ErrNotFound", err)
	}
	if _, err := store.GetBySlug(slug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetBySlug after delete = %v, want ErrNotFound", err)
	}
	if _, err := store.GetByPublicKey(key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByPublicKey after delete = %v, want ErrNotFound", err)
	}
	if list, err := store.List(); err != nil || len(list) != 0 {
		t.Fatalf("List after delete = %v, %v; want empty", list, err)
	}
	if err := store.Delete(p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}

	// The row is still there (the cleaner owns it), but its unique fields
	// were freed so the name, slug and DSN key can be reused right away.
	var deleting int
	var storedName, storedSlug, storedKey string
	if err := db.QueryRow(`SELECT deleting, name, slug, public_key FROM projects WHERE id = ?`, p.ID).
		Scan(&deleting, &storedName, &storedSlug, &storedKey); err != nil {
		t.Fatalf("tombstone row missing: %v", err)
	}
	if deleting != 1 || storedName == name || storedSlug == slug || storedKey == key {
		t.Fatalf("tombstone = (%d, %q, %q, %q)", deleting, storedName, storedSlug, storedKey)
	}
	reuse, err := store.Create(name, slug, "production", "", 90)
	if err != nil {
		t.Fatalf("reuse name/slug after delete: %v", err)
	}
	if reuse.ID == p.ID {
		t.Fatal("reused project got the deleted project's id")
	}
}

func TestCleanerDrainsRowsInResumableBatches(t *testing.T) {
	store, db := testStore(t)
	p, err := store.Create("Bulk", "bulk", "production", "", 90)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := db.Exec(`INSERT INTO issues (project_id, fingerprint, title, first_seen, last_seen) VALUES (?, ?, ?, ?, ?)`, p.ID, "fp", "boom", now, now); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	var issueID int64
	if err := db.QueryRow(`SELECT id FROM issues WHERE project_id = ?`, p.ID).Scan(&issueID); err != nil {
		t.Fatalf("issue id: %v", err)
	}
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("%032x", i)
		if _, err := db.Exec(`INSERT INTO events (event_id, issue_id, project_id, timestamp, message) VALUES (?, ?, ?, ?, ?)`, id, issueID, p.ID, now, "boom"); err != nil {
			t.Fatalf("insert event: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO logs (project_id, timestamp, message) VALUES (?, ?, ?)`, p.ID, now, "log"); err != nil {
			t.Fatalf("insert log: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO transactions (event_id, project_id, name, start_timestamp, timestamp) VALUES (?, ?, ?, ?, ?)`, "tx"+id, p.ID, "tx", now, now); err != nil {
			t.Fatalf("insert transaction: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO api_keys (name, key_hash, project_id) VALUES (?, ?, ?)`, "key", "hash", p.ID); err != nil {
		t.Fatalf("insert api key: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO project_repos (project_id, provider, owner, repo) VALUES (?, ?, ?, ?)`, p.ID, "gitea", "o", "r"); err != nil {
		t.Fatalf("insert repo: %v", err)
	}

	if err := store.Delete(p.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	ctx := context.Background()

	// One bounded sweep leaves rows behind: progress is committed per batch.
	first := testCleaner(db)
	first.batchSize = 10
	pending, err := first.SweepOnce(ctx)
	if err != nil || pending != 1 {
		t.Fatalf("first sweep = pending %d, %v; want 1, nil", pending, err)
	}
	if got := countRows(t, db, "events"); got != 15 {
		t.Fatalf("events after first sweep = %d, want 15", got)
	}
	if got := countRows(t, db, "projects"); got != 1 {
		t.Fatalf("project row should survive until all data is gone, got %d", got)
	}

	// A fresh cleaner (i.e. a restarted process) resumes from the flag.
	resumed := testCleaner(db)
	resumed.batchSize = 10
	for i := 0; i < 30; i++ {
		pending, err = resumed.SweepOnce(ctx)
		if err != nil {
			t.Fatalf("resumed sweep: %v", err)
		}
		if pending == 0 {
			break
		}
	}
	if pending != 0 {
		t.Fatalf("project still pending after resumed sweeps")
	}
	for _, table := range []string{"projects", "events", "logs", "transactions", "issues", "api_keys", "project_repos"} {
		if got := countRows(t, db, table); got != 0 {
			t.Fatalf("%s after cleanup = %d, want 0", table, got)
		}
	}
	if _, err := store.Get(p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after cleanup = %v, want ErrNotFound", err)
	}
	if err := store.Delete(p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete after cleanup = %v, want ErrNotFound", err)
	}
}

func TestCleanerDoesNotTouchOtherProjects(t *testing.T) {
	store, db := testStore(t)
	doomed, err := store.Create("Doomed", "doomed", "production", "", 90)
	if err != nil {
		t.Fatalf("create doomed: %v", err)
	}
	other, err := store.Create("Other", "other", "production", "", 90)
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	now := "2026-01-01T00:00:00Z"
	for _, p := range []*Project{doomed, other} {
		if _, err := db.Exec(`INSERT INTO logs (project_id, timestamp, message) VALUES (?, ?, ?)`, p.ID, now, "log"); err != nil {
			t.Fatalf("insert log: %v", err)
		}
	}
	if err := store.Delete(doomed.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	cleaner := testCleaner(db)
	cleaner.batchSize = 1
	for i := 0; i < 10; i++ {
		pending, err := cleaner.SweepOnce(context.Background())
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if pending == 0 {
			break
		}
	}
	if _, err := store.Get(other.ID); err != nil {
		t.Fatalf("other project disappeared: %v", err)
	}
	var logs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM logs WHERE project_id = ?`, other.ID).Scan(&logs); err != nil || logs != 1 {
		t.Fatalf("other project logs = %d, %v; want 1", logs, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM projects WHERE id = ?`, doomed.ID).Scan(&logs); err != nil || logs != 0 {
		t.Fatalf("doomed project rows = %d, %v; want 0", logs, err)
	}
	// The surviving project keeps its original identity.
	p, err := store.Get(other.ID)
	if err != nil || p.Name != "Other" || p.Slug != "other" {
		t.Fatalf("other project = %+v, %v", p, err)
	}
}
