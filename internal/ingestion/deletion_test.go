package ingestion

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sessions"
	"github.com/philippdormann/splat/internal/traces"
)

func deletionTestHandler(t *testing.T) (*Handler, *projects.Store, *database.DB) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "deletion.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	ps := projects.NewStore(db)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &Handler{
		Projects:      ps,
		Issues:        issues.NewStore(db),
		Events:        events.NewStore(db),
		Notifications: notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!"),
		Sessions:      sessions.NewStore(db),
		Logs:          logs.NewStore(db),
		Traces:        traces.NewStore(db),
		Logger:        logger,
		PublicURL:     "http://localhost:8080",
	}, ps, db
}

func postEnvelope(srv *httptest.Server, p *projects.Project, eventID string) int {
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(djangoLikeEnvelope(eventID, p.PublicKey))))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return -1
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestConcurrentIngestWhileProjectIsDeleted guards the point of the whole
// feature: the DELETE request answers at once, the background cleaner drains
// the doomed project in bounded batches, and another project can keep
// ingesting throughout without losing events or waiting for the cleanup.
func TestConcurrentIngestWhileProjectIsDeleted(t *testing.T) {
	h, ps, db := deletionTestHandler(t)
	doomed, err := ps.Create("Doomed", "doomed", "production", "", 90)
	if err != nil {
		t.Fatalf("create doomed: %v", err)
	}
	other, err := ps.Create("Other", "other", "production", "", 90)
	if err != nil {
		t.Fatalf("create other: %v", err)
	}

	// A backlog large enough to take the cleaner several batches.
	now := "2026-01-01T00:00:00Z"
	if _, err := db.Exec(`INSERT INTO issues (project_id, fingerprint, title, first_seen, last_seen) VALUES (?, ?, ?, ?, ?)`, doomed.ID, "fp", "boom", now, now); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	var issueID int64
	if err := db.QueryRow(`SELECT id FROM issues WHERE project_id = ?`, doomed.ID).Scan(&issueID); err != nil {
		t.Fatalf("issue id: %v", err)
	}
	for i := 0; i < 2000; i++ {
		if _, err := db.Exec(`INSERT INTO events (event_id, issue_id, project_id, timestamp, message) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprintf("%032x", i), issueID, doomed.ID, now, "boom"); err != nil {
			t.Fatalf("insert event %d: %v", i, err)
		}
	}

	if err := ps.Delete(doomed.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// The old DSN is dead the moment the delete request returns.
	if _, err := ps.GetByPublicKey(doomed.PublicKey); err == nil {
		t.Fatal("deleted project's DSN still resolves")
	}

	srv := httptest.NewServer(mux(h))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cleanerDone := make(chan struct{})
	go func() {
		defer close(cleanerDone)
		projects.NewCleaner(db, h.Logger).Run(ctx)
	}()

	const n = 40
	var wg sync.WaitGroup
	statuses := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses <- postEnvelope(srv, other, fmt.Sprintf("%032x", 10000+i))
		}(i)
	}
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("ingest to other project = %d", status)
		}
	}

	cancel()
	select {
	case <-cleanerDone:
	case <-time.After(10 * time.Second):
		t.Fatal("cleaner did not stop after cancellation")
	}

	for i := 0; i < n; i++ {
		if _, err := h.Events.Get(fmt.Sprintf("%032x", 10000+i)); err != nil {
			t.Fatalf("event %d ingested during deletion was lost: %v", i, err)
		}
	}
	var doomedEvents int
	if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE project_id = ?`, doomed.ID).Scan(&doomedEvents); err != nil || doomedEvents != 0 {
		t.Fatalf("doomed events left = %d, %v; want 0", doomedEvents, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM projects WHERE id = ?`, doomed.ID).Scan(&doomedEvents); err != nil || doomedEvents != 0 {
		t.Fatalf("doomed project rows left = %d, %v; want 0", doomedEvents, err)
	}
	if _, err := ps.Get(other.ID); err != nil {
		t.Fatalf("other project disappeared: %v", err)
	}
	if code := postEnvelope(srv, doomed, fmt.Sprintf("%032x", 99999)); code != http.StatusUnauthorized {
		t.Fatalf("ingest on deleted DSN = %d, want 401", code)
	}
}
