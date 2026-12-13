package events

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

func setup(t *testing.T) (*database.DB, int64, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	res, err := issues.NewStore(db).Upsert(context.Background(), p.ID, "fp", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("create issue: %v", err)
	}
	return db, p.ID, res.Issue.ID
}

func insertEvent(t *testing.T, store *Store, projectID, issueID int64, eventID string, ts time.Time, message string) {
	t.Helper()
	if err := store.Insert(&Event{
		EventID: eventID, IssueID: issueID, ProjectID: projectID, Environment: "production",
		Timestamp: ts, Message: message, ExceptionType: "ValueError", ExceptionValue: message,
		StacktraceJSON: "{}", TagsJSON: "{}", ExtraJSON: "{}", BreadcrumbsJSON: "[]", UserJSON: "{}", SDKJSON: "{}", RequestJSON: "{}",
	}); err != nil {
		t.Fatalf("insert event %s: %v", eventID, err)
	}
}

func TestListByIssueMetaAndIDs(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)
	now := time.Now().UTC().Truncate(time.Second)
	insertEvent(t, store, projectID, issueID, "e1", now, "first")
	insertEvent(t, store, projectID, issueID, "e2", now.Add(time.Second), "second")
	insertEvent(t, store, projectID, issueID, "e3", now.Add(2*time.Second), "third")

	meta, err := store.ListByIssueMeta(issueID, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(meta) != 3 || meta[0].EventID != "e3" || meta[0].Message != "third" || !meta[0].Timestamp.Equal(now.Add(2*time.Second)) {
		t.Fatalf("meta = %+v", meta)
	}
	if meta[0].StacktraceJSON != "" {
		t.Fatal("meta must not load blob columns")
	}
	latest, err := store.LatestID(issueID)
	if err != nil || latest != "e3" {
		t.Fatalf("LatestID = %q, %v", latest, err)
	}
	prev, err := store.NeighborID(issueID, now.Add(2*time.Second), "prev")
	if err != nil || prev != "e2" {
		t.Fatalf("NeighborID prev = %q, %v", prev, err)
	}
	next, err := store.NeighborID(issueID, now, "next")
	if err != nil || next != "e2" {
		t.Fatalf("NeighborID next = %q, %v", next, err)
	}
	if _, err := store.LatestID(issueID + 999); err == nil {
		t.Fatal("LatestID for unknown issue must fail")
	}
}

func TestSearchFullText(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)
	now := time.Now()
	insertEvent(t, store, projectID, issueID, "e1", now, "database connection refused")
	insertEvent(t, store, projectID, issueID, "e2", now.Add(time.Second), "disk quota exceeded")

	results, err := store.Search(SearchFilter{ProjectID: projectID, Text: "connection"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].EventID != "e1" {
		t.Fatalf("expected only e1, got %+v", results)
	}
}

func TestSearchFiltersByEnvironmentAndTime(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)
	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now()
	insertEvent(t, store, projectID, issueID, "old-event", old, "stale")
	insertEvent(t, store, projectID, issueID, "new-event", recent, "fresh")

	results, err := store.Search(SearchFilter{ProjectID: projectID, Since: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(results) != 1 || results[0].EventID != "new-event" {
		t.Fatalf("time filter failed, got %+v", results)
	}
}

func TestNeighborNavigation(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)
	base := time.Now()
	insertEvent(t, store, projectID, issueID, "e1", base, "first")
	insertEvent(t, store, projectID, issueID, "e2", base.Add(time.Minute), "second")
	insertEvent(t, store, projectID, issueID, "e3", base.Add(2*time.Minute), "third")

	mid, err := store.Get("e2")
	if err != nil {
		t.Fatalf("get e2: %v", err)
	}
	prev, err := store.Neighbor(issueID, mid.Timestamp, "prev")
	if err != nil || prev.EventID != "e1" {
		t.Fatalf("prev = %+v, err=%v", prev, err)
	}
	next, err := store.Neighbor(issueID, mid.Timestamp, "next")
	if err != nil || next.EventID != "e3" {
		t.Fatalf("next = %+v, err=%v", next, err)
	}
}

func TestInsertCapsStacktraceFrames(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)

	const total = sentryprotocol.MaxStacktraceFrames + 17
	frames := make([]map[string]any, total)
	for i := range frames {
		frames[i] = map[string]any{"function": fmt.Sprintf("fn-%03d", i)}
	}
	frameJSON, err := json.Marshal(frames)
	if err != nil {
		t.Fatalf("marshal frames: %v", err)
	}
	raw := fmt.Sprintf(`{"values":[{"type":"E","stacktrace":{"frames":%s}}]}`, frameJSON)

	if err := store.Insert(&Event{
		EventID: "capped", IssueID: issueID, ProjectID: projectID, Environment: "production",
		Timestamp: time.Now(), Message: "boom", StacktraceJSON: raw,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}

	got, err := store.Get("capped")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var exc sentryprotocol.ExceptionValues
	if err := json.Unmarshal([]byte(got.StacktraceJSON), &exc); err != nil {
		t.Fatalf("unmarshal stored stacktrace: %v", err)
	}
	st := exc.Values[0].Stacktrace
	if len(st.Frames) != sentryprotocol.MaxStacktraceFrames {
		t.Fatalf("stored %d frames, want %d", len(st.Frames), sentryprotocol.MaxStacktraceFrames)
	}
	if st.Frames[0].Function != "fn-000" {
		t.Fatalf("oldest stored frame = %q", st.Frames[0].Function)
	}
	if want := fmt.Sprintf("fn-%03d", total-1); st.Frames[len(st.Frames)-1].Function != want {
		t.Fatalf("newest stored frame = %q, want %q", st.Frames[len(st.Frames)-1].Function, want)
	}
}

func TestPaginationLimitClamping(t *testing.T) {
	db, projectID, issueID := setup(t)
	store := NewStore(db)
	for i := 0; i < 5; i++ {
		insertEvent(t, store, projectID, issueID, "e"+string(rune('a'+i)), time.Now().Add(time.Duration(i)*time.Second), "m")
	}
	results, err := store.ListByIssue(issueID, 2, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected limit=2 to return 2 rows, got %d", len(results))
	}
}
