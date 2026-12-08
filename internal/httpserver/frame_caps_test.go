package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

// A legacy row can predate the ingestion cap, so the read path has to trim it
// too. Insert directly rather than through events.Store to simulate one.
func TestIssueDetailCapsStoredStacktraceFrames(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	p, err := ps.Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	res, err := s.Issues.Upsert(context.Background(), p.ID, "fp", "t", "E", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("create issue: %v", err)
	}

	const total = sentryprotocol.MaxStacktraceFrames + 9
	frames := make([]map[string]any, total)
	for i := range frames {
		frames[i] = map[string]any{"filename": "app.py", "function": fmt.Sprintf("fn-%03d", i)}
	}
	frameJSON, _ := json.Marshal(frames)
	raw := fmt.Sprintf(`{"values":[{"type":"E","stacktrace":{"frames":%s}}]}`, frameJSON)
	_, err = s.DB.Exec(`INSERT INTO events (event_id, issue_id, project_id, timestamp, exception_type, exception_value, stacktrace_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, "legacy", res.Issue.ID, p.ID, time.Now().UTC().Format(time.RFC3339Nano), "E", "v", raw)
	if err != nil {
		t.Fatalf("insert legacy event: %v", err)
	}

	rec := get(t, s, fmt.Sprintf("/api/v1/issues/%d?event=legacy", res.Issue.ID), sessionCookie(t, a, admin.ID))
	if rec.Code != 200 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Stacktrace     []map[string]any `json:"stacktrace"`
		StacktraceJSON string           `json:"stacktraceJSON"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Stacktrace) != sentryprotocol.MaxStacktraceFrames {
		t.Fatalf("displayed %d frames, want %d", len(body.Stacktrace), sentryprotocol.MaxStacktraceFrames)
	}

	var exc sentryprotocol.ExceptionValues
	if err := json.Unmarshal([]byte(body.StacktraceJSON), &exc); err != nil {
		t.Fatalf("decode stacktraceJSON: %v", err)
	}
	st := exc.Values[0].Stacktrace
	if len(st.Frames) != sentryprotocol.MaxStacktraceFrames {
		t.Fatalf("stacktraceJSON has %d frames, want %d", len(st.Frames), sentryprotocol.MaxStacktraceFrames)
	}
	if st.Frames[0].Function != "fn-000" {
		t.Fatalf("oldest frame = %q", st.Frames[0].Function)
	}
	if want := fmt.Sprintf("fn-%03d", total-1); st.Frames[len(st.Frames)-1].Function != want {
		t.Fatalf("newest frame = %q, want %q", st.Frames[len(st.Frames)-1].Function, want)
	}
}
