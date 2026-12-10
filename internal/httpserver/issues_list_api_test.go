package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/events"
)

type listResponse struct {
	Issues []struct {
		ID        int64   `json:"id"`
		Release   string  `json:"release"`
		Sparkline []int64 `json:"sparkline"`
	} `json:"issues"`
	Total int `json:"total"`
}

func seedListIssues(t *testing.T, s *Server) {
	t.Helper()
	p, err := s.Projects.Create("P", "p", "production", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	up := func(fp, release string, at time.Time) int64 {
		t.Helper()
		res, err := s.Issues.Upsert(context.Background(), p.ID, fp, "t-"+fp, "T", "v", "c", "error", "production", release, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Events.Insert(&events.Event{
			EventID: fp + "-ev", IssueID: res.Issue.ID, ProjectID: p.ID,
			Environment: "production", Release: release, Timestamp: at,
		}); err != nil {
			t.Fatal(err)
		}
		return res.Issue.ID
	}
	up("fp-old", "app@1.0.0", now)
	up("fp-new", "app@2.0.0", now)
	moved := up("fp-moved", "app@1.0.0", now)
	// Most recent occurrence is in app@2.0.0, so the issue's last-seen
	// release — and therefore the release filter — follows it there.
	res, err := s.Issues.Upsert(context.Background(), p.ID, "fp-moved", "t-fp-moved", "T", "v", "c", "error", "production", "app@2.0.0", now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Issue.ID != moved {
		t.Fatal("moved issue id mismatch")
	}
	if err := s.Events.Insert(&events.Event{
		EventID: "fp-moved-ev2", IssueID: moved, ProjectID: p.ID,
		Environment: "production", Release: "app@2.0.0", Timestamp: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func adminCookie(t *testing.T, s *Server) string {
	t.Helper()
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return sessionCookie(t, s.Auth, admin.ID)
}

// TestIssuesListSparklineJustSeenIssue guards the list endpoint against
// regressing to the all-zero sparkline reported live: an issue with an
// event minutes ago must show a non-zero current-hour bucket.
func TestIssuesListSparklineJustSeenIssue(t *testing.T) {
	s, _, _, _ := fullTestServer(t)
	p, err := s.Projects.Create("P", "p", "production", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	seenAt := time.Now().UTC()
	res, err := s.Issues.Upsert(context.Background(), p.ID, "fp-fresh", "Boom", "Boom", "x", "c", "error", "production", "1.0.0", seenAt)
	if err != nil {
		t.Fatal(err)
	}
	// Two events: right now and two minutes ago. Depending on where the
	// hour boundary falls they share the current bucket or straddle the
	// last two, so the assertions below only assume the last two buckets.
	for _, ev := range []struct {
		id string
		at time.Time
	}{
		{"fp-fresh-ev1", seenAt},
		{"fp-fresh-ev2", seenAt.Add(-2 * time.Minute)},
	} {
		if err := s.Events.Insert(&events.Event{
			EventID: ev.id, IssueID: res.Issue.ID, ProjectID: p.ID,
			Environment: "production", Release: "1.0.0", Timestamp: ev.at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	cookie := adminCookie(t, s)

	rec := get(t, s, "/api/v1/issues", cookie)
	if rec.Code != 200 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var out listResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Issues) != 1 {
		t.Fatalf("want 1 issue, got %+v", out)
	}
	spark := out.Issues[0].Sparkline
	if len(spark) != 24 {
		t.Fatalf("sparkline has %d buckets, want 24 (%v)", len(spark), spark)
	}
	var total int64
	for _, v := range spark {
		total += v
	}
	if total == 0 {
		t.Fatalf("sparkline is all zeros for an issue seen minutes ago: %v", spark)
	}
	if spark[22]+spark[23] != 2 {
		t.Fatalf("just-seen events should land in the last two buckets, got %v", spark)
	}
}

func TestIssuesListReleaseFilter(t *testing.T) {
	s, _, _, _ := fullTestServer(t)
	seedListIssues(t, s)
	cookie := adminCookie(t, s)

	rec := get(t, s, "/api/v1/issues?release=app%402.0.0", cookie)
	if rec.Code != 200 {
		t.Fatalf("list by release = %d %s", rec.Code, rec.Body.String())
	}
	var out listResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 2 || len(out.Issues) != 2 {
		t.Fatalf("release=app@2.0.0 should match the 2.0.0 and moved issues (last-seen semantics), got %+v", out)
	}
	for _, iss := range out.Issues {
		if iss.Release != "app@2.0.0" {
			t.Fatalf("listed issue release = %q, want app@2.0.0", iss.Release)
		}
	}

	rec = get(t, s, "/api/v1/issues?release=app%401.0.0", cookie)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Issues) != 1 || out.Issues[0].Release != "app@1.0.0" {
		t.Fatalf("release=app@1.0.0 should match only the issue last seen there, got %+v", out)
	}

	// Unfiltered listing is unchanged and rows now carry their release.
	rec = get(t, s, "/api/v1/issues", cookie)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 3 {
		t.Fatalf("unfiltered total = %d, want 3", out.Total)
	}
}

func TestMCPListIssuesReleaseFilter(t *testing.T) {
	s := mcpTestServer(t)
	seedListIssues(t, s)
	cookie := adminCookie(t, s)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != 200 {
		t.Fatalf("enable mcp = %d %s", rec.Code, rec.Body.String())
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"triage","scopes":["read"]}`)
	if rec.Code != 201 {
		t.Fatalf("create connection = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatal(err)
	}

	// tools/list advertises the release parameter with last-seen semantics.
	list := mcpRPC(t, s, conn.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Schema      struct {
					Properties map[string]struct {
						Description string `json:"description"`
					} `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, tool := range listed.Result.Tools {
		if tool.Name != "list_issues" {
			continue
		}
		found = true
		rel, ok := tool.Schema.Properties["release"]
		if !ok {
			t.Fatal("list_issues schema has no release parameter")
		}
		if !strings.Contains(rel.Description, "last-seen") {
			t.Fatalf("release parameter description should document last-seen semantics, got %q", rel.Description)
		}
		if !strings.Contains(tool.Description, "last-seen release") {
			t.Fatalf("list_issues description should document release semantics, got %q", tool.Description)
		}
	}
	if !found {
		t.Fatal("list_issues tool not advertised")
	}

	// tools/call round-trips the filter through to the REST handler.
	call := mcpRPC(t, s, conn.Token,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_issues","arguments":{"release":"app@2.0.0"}}}`)
	var called struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(call.Body.Bytes(), &called); err != nil {
		t.Fatal(err)
	}
	if called.Result.IsError || len(called.Result.Content) != 1 {
		t.Fatalf("list_issues call failed: %s", call.Body.String())
	}
	var out listResponse
	if err := json.Unmarshal([]byte(called.Result.Content[0].Text), &out); err != nil {
		t.Fatalf("tool result is not a list response: %v (%s)", err, called.Result.Content[0].Text)
	}
	if out.Total != 2 {
		t.Fatalf("MCP release filter total = %d, want 2 (%s)", out.Total, called.Result.Content[0].Text)
	}
	for _, iss := range out.Issues {
		if iss.Release != "app@2.0.0" {
			t.Fatalf("MCP-listed issue release = %q, want app@2.0.0", iss.Release)
		}
	}
}
