package forgeclose

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/repolink"
)

// testQueue wires a real DB, linked repo and external links against a local
// forge stub. The queue is created with no throttle so drain tests stay fast.
func testQueue(t *testing.T, handler http.HandlerFunc) (*Queue, *repolink.Store, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "forgeclose.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	res, err := db.Exec(`INSERT INTO issues (project_id, fingerprint, title, first_seen, last_seen)
		VALUES (1, 'fp', 'boom', '2024-01-01T00:00:00Z', '2024-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	issueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("issue id: %v", err)
	}
	links := repolink.NewStore(db, "test-session-secret-32-bytes-minimum!!")
	if _, err := links.Save(1, repolink.RepoInput{
		Provider: "github", BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok",
	}); err != nil {
		t.Fatalf("save repo: %v", err)
	}
	q := NewQueue(db, links, slog.New(slog.NewTextHandler(io.Discard, nil)))
	q.Throttle = 0
	return q, links, issueID
}

func addLink(t *testing.T, links *repolink.Store, issueID, number int64) {
	t.Helper()
	if _, err := links.AddLink(issueID, "github", "o/r", number,
		"https://example.test/o/r/issues/"+strconv.FormatInt(number, 10), "Bug"); err != nil {
		t.Fatalf("add link: %v", err)
	}
}

func okForge(t *testing.T, calls *atomic.Int64) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || !strings.Contains(r.URL.Path, "/issues/") ||
			r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("request = %s %s, auth %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["state"] != "closed" {
			t.Errorf("payload = %v, %v", payload, err)
		}
		calls.Add(1)
		w.Write([]byte(`{}`))
	}
}

func TestEnqueueIssueDeduplicatesPendingJobs(t *testing.T) {
	q, links, issueID := testQueue(t, func(w http.ResponseWriter, r *http.Request) {})
	addLink(t, links, issueID, 12)
	addLink(t, links, issueID, 13)

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := q.EnqueueIssue(ctx, issueID); err != nil {
			t.Fatalf("enqueue: %v", err)
		}
	}
	if err := q.EnqueueIssue(ctx, 9999); err != nil {
		t.Fatalf("enqueue missing issue: %v", err)
	}
	statuses, err := q.jobStatuses(ctx)
	if err != nil {
		t.Fatalf("statuses: %v", err)
	}
	if statuses["pending"] != 2 {
		t.Fatalf("pending = %d, want 2", statuses["pending"])
	}
	if err := q.EnqueueIssues(ctx, []int64{issueID, 9999}); err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	statuses, _ = q.jobStatuses(ctx)
	if statuses["pending"] != 2 {
		t.Fatalf("pending after batch = %d, want 2", statuses["pending"])
	}
}

func TestDrainOnceClosesAndAudits(t *testing.T) {
	var calls atomic.Int64
	q, links, issueID := testQueue(t, okForge(t, &calls))
	addLink(t, links, issueID, 12)
	ctx := context.Background()
	if err := q.EnqueueIssue(ctx, issueID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	processed, err := q.DrainOnce(ctx)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if processed != 1 || calls.Load() != 1 {
		t.Fatalf("processed = %d, forge calls = %d", processed, calls.Load())
	}
	statuses, _ := q.jobStatuses(ctx)
	if statuses["done"] != 1 || statuses["pending"] != 0 {
		t.Fatalf("statuses = %v", statuses)
	}
	// A second drain must not re-close an already delivered job.
	if _, err := q.DrainOnce(ctx); err != nil {
		t.Fatalf("second drain: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("forge calls after second drain = %d, want 1", calls.Load())
	}

	var n int
	err = q.db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND entity_id = ?`,
		audit.IssueForgeClosed, strconv.FormatInt(issueID, 10)).Scan(&n)
	if err != nil {
		t.Fatalf("audit query: %v", err)
	}
	if n != 1 {
		t.Fatalf("audit entries = %d, want 1", n)
	}
}

func TestDrainOnceRetriesThenFails(t *testing.T) {
	var calls atomic.Int64
	q, links, issueID := testQueue(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"message":"outage"}`))
	})
	q.MaxAttempts = 3
	// Sub-second delay formats to the current second, so retries are due
	// immediately without waiting for the production backoff.
	q.RetryDelay = time.Millisecond
	addLink(t, links, issueID, 12)
	ctx := context.Background()
	if err := q.EnqueueIssue(ctx, issueID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := q.DrainOnce(ctx); err != nil {
			t.Fatalf("drain %d: %v", i, err)
		}
	}
	statuses, _ := q.jobStatuses(ctx)
	if statuses["failed"] != 1 || calls.Load() != 3 {
		t.Fatalf("statuses = %v, forge calls = %d", statuses, calls.Load())
	}
	var attempts int
	var lastError string
	if err := q.db.QueryRow(`SELECT attempts, last_error FROM forge_close_queue`).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("job read: %v", err)
	}
	if attempts != 3 || !strings.Contains(lastError, "outage") {
		t.Fatalf("attempts = %d, error = %q", attempts, lastError)
	}
}

func TestDrainOnceIsBoundedAndThrottled(t *testing.T) {
	var calls atomic.Int64
	q, links, issueID := testQueue(t, okForge(t, &calls))
	q.BatchSize = 2
	q.Throttle = 25 * time.Millisecond
	for _, n := range []int64{12, 13, 14, 15, 16} {
		addLink(t, links, issueID, n)
	}
	ctx := context.Background()
	if err := q.EnqueueIssue(ctx, issueID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	started := time.Now()
	processed, err := q.DrainOnce(ctx)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	elapsed := time.Since(started)
	if processed != 2 || calls.Load() != 2 {
		t.Fatalf("processed = %d, forge calls = %d, want 2", processed, calls.Load())
	}
	if elapsed < 20*time.Millisecond {
		t.Fatalf("throttle not applied: %s", elapsed)
	}
	pending, _ := q.pendingCount(ctx)
	if pending != 3 {
		t.Fatalf("pending = %d, want 3", pending)
	}
}

func (q *Queue) pendingCount(ctx context.Context) (int64, error) {
	var n int64
	err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM forge_close_queue WHERE status = 'pending'`).Scan(&n)
	return n, err
}

func (q *Queue) jobStatuses(ctx context.Context) (map[string]int64, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM forge_close_queue GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var status string
		var n int64
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

func TestRelinkedProjectIsNotClosed(t *testing.T) {
	var calls atomic.Int64
	q, links, issueID := testQueue(t, okForge(t, &calls))
	addLink(t, links, issueID, 12)
	ctx := context.Background()
	if err := q.EnqueueIssue(ctx, issueID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	// The project now points at a different repository: the stored link
	// cannot be closed with these credentials and must fail without a call.
	if _, err := links.Save(1, repolink.RepoInput{
		Provider: "github", BaseURL: "https://example.test", Owner: "other", Repo: "r", Token: "tok",
	}); err != nil {
		t.Fatalf("relink: %v", err)
	}
	if _, err := q.DrainOnce(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	statuses, _ := q.jobStatuses(ctx)
	if statuses["failed"] != 1 || calls.Load() != 0 {
		t.Fatalf("statuses = %v, forge calls = %d", statuses, calls.Load())
	}
}
