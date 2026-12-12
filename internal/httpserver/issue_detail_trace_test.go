package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/nplusone"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

type issueDetailTracePayload struct {
	Issue struct {
		LatestTraceID  string `json:"latestTraceId"`
		ExceptionValue string `json:"exceptionValue"`
		ExceptionType  string `json:"exceptionType"`
	} `json:"issue"`
	Notes []struct {
		Body string `json:"body"`
	} `json:"notes"`
	TraceID         string   `json:"traceId"`
	LatestTraceID   string   `json:"latestTraceId"`
	ExampleTraceIDs []string `json:"exampleTraceIds"`
}

func getIssueDetail(t *testing.T, s *Server, cookie string, id int64) issueDetailTracePayload {
	t.Helper()
	rec := get(t, s, fmt.Sprintf("/api/v1/issues/%d", id), cookie)
	if rec.Code != 200 {
		t.Fatalf("get issue %d = %d: %s", id, rec.Code, rec.Body.String())
	}
	var payload issueDetailTracePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode issue detail: %v", err)
	}
	return payload
}

// An N+1-detected issue has no event row; its trace id used to exist only
// as free text in the exception value. The detail payload must expose it
// structurally (latestTraceId/exampleTraceIds, also on the issue itself),
// keep the exception value unchanged, and still return notes.
func TestIssueDetailExposesTraceIDsForNPlusOneIssue(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Traced", "traced", "production", "", 90)
	if err != nil {
		t.Fatal(err)
	}

	const traceID = "a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6"
	base := time.Now().UTC()
	spans := make([]map[string]any, 0, 4)
	for i := 0; i < 4; i++ {
		start := base.Add(time.Duration(i) * time.Millisecond)
		spans = append(spans, map[string]any{
			"span_id":         fmt.Sprintf("s%d", i),
			"op":              "db.query",
			"description":     fmt.Sprintf("SELECT * FROM users WHERE id = %d", i+1),
			"start_timestamp": float64(start.UnixNano()) / 1e9,
			"timestamp":       float64(start.Add(5*time.Millisecond).UnixNano()) / 1e9,
		})
	}
	payload, err := json.Marshal(map[string]any{
		"event_id":        "txn-trace-test",
		"transaction":     "GET /users",
		"environment":     "production",
		"release":         "v1",
		"start_timestamp": float64(base.UnixNano()) / 1e9,
		"timestamp":       float64(base.Add(100*time.Millisecond).UnixNano()) / 1e9,
		"contexts":        map[string]any{"trace": map[string]any{"trace_id": traceID}},
		"spans":           spans,
	})
	if err != nil {
		t.Fatal(err)
	}
	txn, err := sentryprotocol.ParseTransaction(payload)
	if err != nil {
		t.Fatal(err)
	}
	det := nplusone.New(nplusone.Alerts{Issues: s.Issues, Logger: s.Logger},
		nplusone.Config{MinQueries: 3, MaxSpans: 500})
	if err := det.Inspect(context.Background(), project.ID, "", txn); err != nil {
		t.Fatal(err)
	}

	list, total, err := s.Issues.List(issues.ListFilter{ProjectID: project.ID})
	if err != nil || total != 1 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	iss := list[0]
	if iss.ExceptionType != "NPlusOneQuery" {
		t.Fatalf("issue type = %q, want NPlusOneQuery", iss.ExceptionType)
	}
	if iss.LatestTraceID != traceID {
		t.Fatalf("stored latest trace = %q, want %q", iss.LatestTraceID, traceID)
	}
	if !strings.Contains(iss.ExceptionValue, "Trace: "+traceID) {
		t.Fatalf("exception value lost its Trace suffix: %q", iss.ExceptionValue)
	}
	if _, err := s.Issues.AddNote(iss.ID, "n+1 verified"); err != nil {
		t.Fatal(err)
	}
	// Simulate a row created before the column existed: the payload must
	// still resolve the trace id server-side from the exception value.
	if _, err := s.DB.Exec(`UPDATE issues SET latest_trace_id = '' WHERE id = ?`, iss.ID); err != nil {
		t.Fatal(err)
	}

	got := getIssueDetail(t, s, cookie, iss.ID)
	if got.LatestTraceID != traceID {
		t.Fatalf("latestTraceId = %q, want %q", got.LatestTraceID, traceID)
	}
	if got.Issue.LatestTraceID != traceID {
		t.Fatalf("issue.latestTraceId = %q, want %q", got.Issue.LatestTraceID, traceID)
	}
	if len(got.ExampleTraceIDs) != 1 || got.ExampleTraceIDs[0] != traceID {
		t.Fatalf("exampleTraceIds = %v, want [%s]", got.ExampleTraceIDs, traceID)
	}
	if got.TraceID != traceID {
		t.Fatalf("traceId = %q, want %q", got.TraceID, traceID)
	}
	if !strings.Contains(got.Issue.ExceptionValue, "Trace: "+traceID) {
		t.Fatalf("exceptionValue changed: %q", got.Issue.ExceptionValue)
	}
	if len(got.Notes) != 1 || got.Notes[0].Body != "n+1 verified" {
		t.Fatalf("notes = %+v, want the added note", got.Notes)
	}
}

// Regular issues resolve their structured trace ids from event trace
// contexts (most recent event first).
func TestIssueDetailExposesTraceIDsFromEvents(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Events", "events-trace", "production", "", 90)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Issues.Upsert(context.Background(), project.ID, "fp-events", "Boom", "Error", "boom", "", "error", "production", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	for i, traceID := range []string{"11111111111111111111111111111111", "22222222222222222222222222222222"} {
		ev := &events.Event{
			EventID:      fmt.Sprintf("trace-ev-%d", i),
			IssueID:      res.Issue.ID,
			ProjectID:    project.ID,
			Timestamp:    base.Add(time.Duration(i) * time.Minute),
			ContextsJSON: fmt.Sprintf(`{"trace":{"trace_id":"%s"}}`, traceID),
		}
		if err := s.Events.Insert(ev); err != nil {
			t.Fatal(err)
		}
	}

	got := getIssueDetail(t, s, cookie, res.Issue.ID)
	if got.LatestTraceID != "22222222222222222222222222222222" {
		t.Fatalf("latestTraceId = %q, want the newest event's trace", got.LatestTraceID)
	}
	if len(got.ExampleTraceIDs) != 2 || got.ExampleTraceIDs[1] != "11111111111111111111111111111111" {
		t.Fatalf("exampleTraceIds = %v", got.ExampleTraceIDs)
	}
}

// An explicit ?event= must belong to the requested issue: another issue's
// event id resolves as 404 instead of leaking that event's payload.
func TestIssueDetailEventMustBelongToIssue(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Events", "events-idor", "production", "", 90)
	if err != nil {
		t.Fatal(err)
	}
	mkIssue := func(fp string) int64 {
		t.Helper()
		res, err := s.Issues.Upsert(context.Background(), project.ID, fp, "Boom", "Error", "boom", "", "error", "production", "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return res.Issue.ID
	}
	issueA := mkIssue("fp-a")
	issueB := mkIssue("fp-b")
	insert := func(eventID string, issueID int64, message string) {
		t.Helper()
		ev := &events.Event{EventID: eventID, IssueID: issueID, ProjectID: project.ID, Timestamp: time.Now(), Message: message}
		if err := s.Events.Insert(ev); err != nil {
			t.Fatal(err)
		}
	}
	insert("ev-own", issueA, "own-event-marker")
	insert("ev-other", issueB, "other-issue-secret-marker")

	rec := get(t, s, fmt.Sprintf("/api/v1/issues/%d?event=ev-other", issueA), cookie)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-issue event = %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "other-issue-secret-marker") {
		t.Fatalf("cross-issue event leaked payload: %s", rec.Body.String())
	}
	if rec := get(t, s, fmt.Sprintf("/api/v1/issues/%d?event=ev-own", issueA), cookie); rec.Code != http.StatusOK {
		t.Fatalf("own event = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, fmt.Sprintf("/api/v1/issues/%d", issueA), cookie); rec.Code != http.StatusOK {
		t.Fatalf("latest event = %d: %s", rec.Code, rec.Body.String())
	}
}
