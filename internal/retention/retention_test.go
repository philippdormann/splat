package retention

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/projects"
)

func TestSweepDeletesOldEventsButKeepsIssueSummary(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	p, err := projects.NewStore(db).Create("P", "p", "production", "", 1) // 1-day retention
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	issStore := issues.NewStore(db)
	oldTime := time.Now().AddDate(0, 0, -5)
	recentTime := time.Now()
	res, err := issStore.Upsert(context.Background(), p.ID, "fp", "old issue", "T", "v", "c", "error", "production", "", oldTime)
	if err != nil {
		t.Fatalf("upsert old: %v", err)
	}
	// A second occurrence, same as ingestion would do per event: Upsert
	// bumps the issue's lifetime event_count, then the raw event row is
	// stored separately.
	if _, err := issStore.Upsert(context.Background(), p.ID, "fp", "old issue", "T", "v", "c", "error", "production", "", recentTime); err != nil {
		t.Fatalf("upsert recent: %v", err)
	}

	evStore := events.NewStore(db)
	if err := evStore.Insert(&events.Event{
		EventID: "old-event", IssueID: res.Issue.ID, ProjectID: p.ID, Timestamp: oldTime,
		StacktraceJSON: "{}", TagsJSON: "{}", ExtraJSON: "{}", BreadcrumbsJSON: "[]", UserJSON: "{}", SDKJSON: "{}", RequestJSON: "{}",
	}); err != nil {
		t.Fatalf("insert old event: %v", err)
	}
	if err := evStore.Insert(&events.Event{
		EventID: "recent-event", IssueID: res.Issue.ID, ProjectID: p.ID, Timestamp: recentTime,
		StacktraceJSON: "{}", TagsJSON: "{}", ExtraJSON: "{}", BreadcrumbsJSON: "[]", UserJSON: "{}", SDKJSON: "{}", RequestJSON: "{}",
	}); err != nil {
		t.Fatalf("insert recent event: %v", err)
	}

	sweeper := NewSweeper(db, slog.Default())
	sweeper.sweepOnce(context.Background())

	if _, err := evStore.Get("old-event"); err == nil {
		t.Fatal("old event should have been deleted by retention sweep")
	}
	if _, err := evStore.Get("recent-event"); err != nil {
		t.Fatalf("recent event should survive retention sweep: %v", err)
	}

	issue, err := issStore.Get(res.Issue.ID)
	if err != nil {
		t.Fatalf("issue summary should remain after its events age out: %v", err)
	}
	if issue.EventCount != 2 {
		t.Fatalf("retention must not rewrite the issue's event_count (it's a lifetime counter, not derived from live rows), got %d", issue.EventCount)
	}
}

func TestSweepRemovesUnusedSpanDescriptions(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "span-dedupe.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	p, err := projects.NewStore(db).Create("P", "p", "production", "", 1) // 1-day retention
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	long := "SELECT id, name, email FROM users WHERE organization_id = 42 AND active = true ORDER BY created_at DESC LIMIT 100"
	if _, err := db.Exec(`INSERT INTO span_descriptions (project_id, description) VALUES (?, ?)`, p.ID, long); err != nil {
		t.Fatal(err)
	}
	var descID int64
	if err := db.QueryRow(`SELECT id FROM span_descriptions`).Scan(&descID); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -5).UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, span_id, start_timestamp, timestamp)
		VALUES ('old-txn', ?, 'GET /api', 't1', 's1', ?, ?)`, p.ID, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO spans
		(transaction_id, project_id, trace_id, span_id, description, description_id, start_timestamp, timestamp)
		VALUES (1, ?, 't1', 's2', '', ?, ?, ?)`, p.ID, descID, old, old); err != nil {
		t.Fatal(err)
	}

	NewSweeper(db, slog.Default()).sweepOnce(context.Background())

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("old span survived sweep: %d", n)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM span_descriptions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unused span description survived sweep: %d", n)
	}
}
