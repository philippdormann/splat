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
)

type statusDetailsResponse struct {
	Issue struct {
		Status        string `json:"status"`
		StatusDetails struct {
			InNextRelease bool   `json:"inNextRelease"`
			InRelease     string `json:"inRelease"`
		} `json:"statusDetails"`
	} `json:"issue"`
}

// issueSummary is the postcondition returned by the status and bulk
// endpoints under issue/issues.
type issueSummary struct {
	ID            int64  `json:"id"`
	Status        string `json:"status"`
	StatusDetails struct {
		InNextRelease bool   `json:"inNextRelease"`
		InRelease     string `json:"inRelease"`
	} `json:"statusDetails"`
}

type issueStatusResponse struct {
	OK     bool           `json:"ok"`
	Issue  issueSummary   `json:"issue"`
	Issues []issueSummary `json:"issues"`
}

func TestStatusDetailsJSONRoundTrip(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("status-admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Status Project", "status-project", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	issue, err := s.Issues.Upsert(context.Background(), project.ID, "fp-status", "t", "T", "v", "c", "error", "production", "app@1.0.0", time.Now())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	path := fmt.Sprintf("/api/v1/issues/%d", issue.Issue.ID)

	rec := postJSON(t, s, http.MethodPost, path+"/status", cookie,
		`{"status":"resolved","statusDetails":{"inNextRelease":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var statusResp issueStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &statusResp); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if !statusResp.OK || statusResp.Issue.ID != issue.Issue.ID || statusResp.Issue.Status != "resolved" ||
		!statusResp.Issue.StatusDetails.InNextRelease || statusResp.Issue.StatusDetails.InRelease != "app@1.0.0" {
		t.Fatalf("status response summary = %+v", statusResp.Issue)
	}
	rec = get(t, s, path, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d, body %s", rec.Code, rec.Body.String())
	}
	var got statusDetailsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if got.Issue.Status != "resolved" || !got.Issue.StatusDetails.InNextRelease || got.Issue.StatusDetails.InRelease != "app@1.0.0" {
		t.Fatalf("statusDetails = %+v", got.Issue)
	}

	second, err := s.Issues.Upsert(context.Background(), project.ID, "fp-status-2", "t", "T", "v", "c", "error", "production", "app@1.0.0", time.Now())
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	rec = postJSON(t, s, http.MethodPost, "/api/v1/issues/bulk", cookie,
		fmt.Sprintf(`{"ids":[%d,%d],"status":"resolved","statusDetails":{"inRelease":"app@3.0.0"}}`, issue.Issue.ID, second.Issue.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk = %d, body %s", rec.Code, rec.Body.String())
	}
	var bulkResp issueStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bulkResp); err != nil {
		t.Fatalf("decode bulk response: %v", err)
	}
	if !bulkResp.OK || len(bulkResp.Issues) != 2 {
		t.Fatalf("bulk response = %+v", bulkResp)
	}
	for i, id := range []int64{issue.Issue.ID, second.Issue.ID} {
		sum := bulkResp.Issues[i]
		if sum.ID != id || sum.Status != "resolved" || sum.StatusDetails.InNextRelease || sum.StatusDetails.InRelease != "app@3.0.0" {
			t.Fatalf("bulk summary %d = %+v", i, sum)
		}
	}
	for _, id := range []int64{issue.Issue.ID, second.Issue.ID} {
		stored, err := s.Issues.Get(id)
		if err != nil {
			t.Fatalf("get %d: %v", id, err)
		}
		if stored.ResolvedInRelease != "app@3.0.0" || stored.ResolvedInNextRelease {
			t.Fatalf("issue %d pin = %q (next=%v)", id, stored.ResolvedInRelease, stored.ResolvedInNextRelease)
		}
		rec = get(t, s, fmt.Sprintf("/api/v1/issues/%d", id), cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail %d = %d, body %s", id, rec.Code, rec.Body.String())
		}
		var got2 statusDetailsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got2); err != nil {
			t.Fatalf("decode detail %d: %v", id, err)
		}
		if got2.Issue.StatusDetails.InNextRelease || got2.Issue.StatusDetails.InRelease != "app@3.0.0" {
			t.Fatalf("issue %d statusDetails = %+v", id, got2.Issue.StatusDetails)
		}
	}
}

// mcpToolTextCall calls an MCP tool and returns the inner text payload,
// failing the test on a tool error.
func mcpToolTextCall(t *testing.T, s *Server, token, tool, args string) string {
	t.Helper()
	rec := mcpRPC(t, s, token, fmt.Sprintf(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", tool, rec.Code, rec.Body.String())
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s response %s: %v", tool, rec.Body.String(), err)
	}
	if len(resp.Result.Content) == 0 {
		t.Fatalf("%s returned no content: %s", tool, rec.Body.String())
	}
	text := resp.Result.Content[0].Text
	if resp.Result.IsError {
		t.Fatalf("%s failed: %s", tool, text)
	}
	return text
}

func mcpStatusSummary(t *testing.T, text string) issueStatusResponse {
	t.Helper()
	var resp issueStatusResponse
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("decode status summary %q: %v", text, err)
	}
	return resp
}

// TestMCPResolveInReleaseStatusDetails covers the live bug where
// set_issue_status({status:"resolved", resolveInRelease:true}) returned
// ok but a fresh get_issue showed inNextRelease=false (and the issue
// reopened on the next same-release event): the flat MCP param must be
// translated to the HTTP statusDetails pin and read back faithfully.
func TestMCPResolveInReleaseStatusDetails(t *testing.T) {
	s := mcpTestServer(t)
	admin, err := s.Auth.CreateUser("status-admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable mcp = %d %s", rec.Code, rec.Body.String())
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Writer","scopes":["read","write"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("approve connection = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatalf("decode connection: %v", err)
	}
	if conn.Token == "" {
		t.Fatalf("connection token empty: %s", rec.Body.String())
	}

	// tools/list must advertise the pin params on both status tools.
	list := mcpRPC(t, s, conn.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(list.Body.String(), `"resolveInRelease"`) || !strings.Contains(list.Body.String(), `"inRelease"`) {
		t.Fatalf("tools/list missing pin params: %s", list.Body.String())
	}

	project, err := s.Projects.Create("Status Project", "status-project", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	upsert := func(fp, release string) int64 {
		t.Helper()
		res, err := s.Issues.Upsert(context.Background(), project.ID, fp, "t", "T", "v", "c", "error", "production", release, time.Now())
		if err != nil {
			t.Fatalf("upsert %s: %v", fp, err)
		}
		return res.Issue.ID
	}
	getIssue := func(id int64) statusDetailsResponse {
		t.Helper()
		text := mcpToolTextCall(t, s, conn.Token, "get_issue", fmt.Sprintf(`{"id":%d}`, id))
		var got statusDetailsResponse
		if err := json.Unmarshal([]byte(text), &got); err != nil {
			t.Fatalf("decode get_issue %d %q: %v", id, text, err)
		}
		return got
	}

	issueID := upsert("fp-mcp-next", "app@1.0.0")

	// The reported bug: resolveInRelease:true must persist the pin and
	// the tool response itself must carry the verification summary.
	text := mcpToolTextCall(t, s, conn.Token, "set_issue_status",
		fmt.Sprintf(`{"id":%d,"status":"resolved","resolveInRelease":true}`, issueID))
	resp := mcpStatusSummary(t, text)
	if !resp.OK || resp.Issue.ID != issueID || resp.Issue.Status != "resolved" ||
		!resp.Issue.StatusDetails.InNextRelease || resp.Issue.StatusDetails.InRelease != "app@1.0.0" {
		t.Fatalf("set_issue_status summary = %+v", resp.Issue)
	}
	got := getIssue(issueID)
	if got.Issue.Status != "resolved" || !got.Issue.StatusDetails.InNextRelease || got.Issue.StatusDetails.InRelease != "app@1.0.0" {
		t.Fatalf("get_issue after resolveInRelease = %+v", got.Issue)
	}

	// Same release: pinned issue stays resolved, pin still readable.
	upsert("fp-mcp-next", "app@1.0.0")
	got = getIssue(issueID)
	if got.Issue.Status != "resolved" || !got.Issue.StatusDetails.InNextRelease {
		t.Fatalf("same-release event must keep pin, got %+v", got.Issue)
	}

	// A later release reopens it and clears the pin (HTTP semantics).
	upsert("fp-mcp-next", "app@2.0.0")
	got = getIssue(issueID)
	if got.Issue.Status != "unresolved" || got.Issue.StatusDetails.InNextRelease || got.Issue.StatusDetails.InRelease != "" {
		t.Fatalf("later release must reopen unpinned, got %+v", got.Issue)
	}

	// Re-resolving plainly (the live session's second attempt) must not
	// resurrect a pin.
	text = mcpToolTextCall(t, s, conn.Token, "set_issue_status",
		fmt.Sprintf(`{"id":%d,"status":"resolved"}`, issueID))
	resp = mcpStatusSummary(t, text)
	if resp.Issue.Status != "resolved" || resp.Issue.StatusDetails.InNextRelease || resp.Issue.StatusDetails.InRelease != "" {
		t.Fatalf("plain resolve summary = %+v", resp.Issue)
	}

	// Bulk resolve-in-next-release: each issue pins to its own current
	// release, including one with no release recorded (pin string
	// empty, flag still true and readable back).
	bulkA := upsert("fp-mcp-bulk-a", "app@1.5.0")
	bulkB := upsert("fp-mcp-bulk-b", "")
	text = mcpToolTextCall(t, s, conn.Token, "bulk_update_issues",
		fmt.Sprintf(`{"ids":[%d,%d],"status":"resolved","resolveInRelease":true}`, bulkA, bulkB))
	resp = mcpStatusSummary(t, text)
	if !resp.OK || len(resp.Issues) != 2 {
		t.Fatalf("bulk summary = %+v", resp)
	}
	wantPins := []string{"app@1.5.0", ""}
	for i, id := range []int64{bulkA, bulkB} {
		sum := resp.Issues[i]
		if sum.ID != id || sum.Status != "resolved" || !sum.StatusDetails.InNextRelease || sum.StatusDetails.InRelease != wantPins[i] {
			t.Fatalf("bulk summary %d = %+v", i, sum)
		}
		stored, err := s.Issues.Get(id)
		if err != nil {
			t.Fatalf("get %d: %v", id, err)
		}
		if !stored.ResolvedInNextRelease || stored.ResolvedInRelease != wantPins[i] {
			t.Fatalf("issue %d stored pin = %q (next=%v)", id, stored.ResolvedInRelease, stored.ResolvedInNextRelease)
		}
	}
	if got := getIssue(bulkA); got.Issue.Status != "resolved" || !got.Issue.StatusDetails.InNextRelease || got.Issue.StatusDetails.InRelease != "app@1.5.0" {
		t.Fatalf("get_issue bulkA = %+v", got.Issue)
	}

	// Explicit named-release pin via the flat inRelease param: reports
	// inRelease and not inNextRelease.
	text = mcpToolTextCall(t, s, conn.Token, "set_issue_status",
		fmt.Sprintf(`{"id":%d,"status":"resolved","inRelease":"app@9.0.0"}`, bulkA))
	resp = mcpStatusSummary(t, text)
	if resp.Issue.StatusDetails.InNextRelease || resp.Issue.StatusDetails.InRelease != "app@9.0.0" {
		t.Fatalf("explicit inRelease summary = %+v", resp.Issue)
	}
}
