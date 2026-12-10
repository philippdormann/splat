package httpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/mcp"
	"github.com/philippdormann/splat/internal/traces"
)

// mcpRPC sends a JSON-RPC message to /mcp with an optional Bearer token.
func mcpRPC(t *testing.T, s *Server, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func mcpTestServer(t *testing.T) *Server {
	t.Helper()
	s, _, _, _ := fullTestServer(t)
	s.MCP = mcp.NewStore(s.DB)
	return s
}

func TestMCPDisabledByDefault(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	s.MCP = mcp.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)

	if rec := mcpRPC(t, s, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled /mcp = %d, want 404", rec.Code)
	}
	rec := get(t, s, "/api/v1/settings/mcp", cookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("settings = %d %s, want enabled:false", rec.Code, rec.Body.String())
	}
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d %s", rec.Code, rec.Body.String())
	}
	// Enabled, but still requires a Bearer credential.
	if rec := mcpRPC(t, s, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mcp = %d, want 401", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body.String())
	}
	if rec := mcpRPC(t, s, "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("re-disabled /mcp = %d, want 404", rec.Code)
	}
}

func TestMCPBrowserApprovalAndScope(t *testing.T) {
	s := mcpTestServer(t)
	a := s.Auth
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}

	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Claude","scopes":["read"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	var connection struct {
		ID     int64    `json:"id"`
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &connection); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(connection.Token, "mcp_") {
		t.Fatalf("token = %q, want mcp_ prefix", connection.Token)
	}
	if len(connection.Scopes) != 1 || connection.Scopes[0] != "read" {
		t.Fatalf("scopes = %v", connection.Scopes)
	}

	// Even the admin's assistant token cannot touch instance settings.
	settingsReq := httptest.NewRequest(http.MethodGet, "/api/v1/settings/mcp", nil)
	settingsReq.Header.Set("Authorization", "Bearer "+connection.Token)
	settingsRec := httptest.NewRecorder()
	s.Handler().ServeHTTP(settingsRec, settingsReq)
	if settingsRec.Code != http.StatusForbidden {
		t.Fatalf("assistant token on settings = %d, want 403", settingsRec.Code)
	}

	// Listing shows metadata but never the secret.
	list := get(t, s, "/api/v1/mcp/connections", cookie)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), connection.Token) {
		t.Fatalf("list = %d %s (must not leak token)", list.Code, list.Body.String())
	}

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	initRec := mcpRPC(t, s, connection.Token, initBody)
	if initRec.Code != http.StatusOK || !strings.Contains(initRec.Body.String(), `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize = %d %s", initRec.Code, initRec.Body.String())
	}
	if !strings.Contains(initRec.Body.String(), `"serverInfo"`) || !strings.Contains(initRec.Body.String(), `"name":"splat"`) {
		t.Fatalf("initialize missing serverInfo: %s", initRec.Body.String())
	}

	toolsRec := mcpRPC(t, s, connection.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if toolsRec.Code != http.StatusOK || !strings.Contains(toolsRec.Body.String(), `"list_projects"`) {
		t.Fatalf("tools/list = %d %s", toolsRec.Code, toolsRec.Body.String())
	}

	// Read scope passes scope checks and reaches the real API handler.
	readRec := mcpRPC(t, s, connection.Token,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_projects","arguments":{}}}`)
	if readRec.Code != http.StatusOK {
		t.Fatalf("read tool = %d %s", readRec.Code, readRec.Body.String())
	}

	// Write tool with a read-only token is refused before touching data.
	writeRec := mcpRPC(t, s, connection.Token,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"set_issue_status","arguments":{"id":1,"status":"resolved"}}}`)
	if writeRec.Code != http.StatusOK || !strings.Contains(writeRec.Body.String(), `"isError":true`) || !strings.Contains(writeRec.Body.String(), "lacks the scope") {
		t.Fatalf("write with read token = %d %s", writeRec.Code, writeRec.Body.String())
	}

	// A write-scoped connection passes scope checks: the response now
	// comes from the issue handler (404 for a missing issue), not a
	// permission error.
	writeConn := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Writer","scopes":["read","write"]}`)
	var wc struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(writeConn.Body.Bytes(), &wc); err != nil {
		t.Fatal(err)
	}
	allowedRec := mcpRPC(t, s, wc.Token,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"set_issue_status","arguments":{"id":999999,"status":"resolved"}}}`)
	if allowedRec.Code != http.StatusOK || !strings.Contains(allowedRec.Body.String(), "not found") || strings.Contains(allowedRec.Body.String(), "lacks the scope") {
		t.Fatalf("write with write token = %d %s", allowedRec.Code, allowedRec.Body.String())
	}

	// Disconnect revokes the token immediately.
	delRec := postJSON(t, s, http.MethodDelete, "/api/v1/mcp/connections/"+itoa(connection.ID), cookie, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("disconnect = %d %s", delRec.Code, delRec.Body.String())
	}
	if rec := mcpRPC(t, s, connection.Token, initBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked token = %d, want 401", rec.Code)
	}
}

func TestMCPToolsUseCallerPermissions(t *testing.T) {
	s := mcpTestServer(t)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := s.Auth.CreateUser("member", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, s.Auth, admin.ID)
	memberCookie := sessionCookie(t, s.Auth, member.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", adminCookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}

	visible, err := s.Projects.Create("Visible", "visible", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := s.Projects.Create("Hidden", "hidden", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Teams.AddProjectMember(visible.ID, member.ID); err != nil {
		t.Fatal(err)
	}

	// The member approves their own assistant from a signed-in browser.
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", memberCookie, `{"name":"Member assistant"}`)
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	list := mcpRPC(t, s, created.Token,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_projects","arguments":{}}}`)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "Visible") || strings.Contains(list.Body.String(), "Hidden") {
		t.Fatalf("list_projects = %d %s", list.Code, list.Body.String())
	}
	blocked := mcpRPC(t, s, created.Token,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_project","arguments":{"id":`+itoa(hidden.ID)+`}}}`)
	if blocked.Code != http.StatusOK || !strings.Contains(blocked.Body.String(), "not found") {
		t.Fatalf("ungranted project = %d %s", blocked.Code, blocked.Body.String())
	}
}

func TestMCPAcceptsExistingAPIKeys(t *testing.T) {
	s := mcpTestServer(t)
	a := s.Auth
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}
	key, err := s.APIKeys.Create("assistant", sql.NullInt64{}, []string{"read"}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := mcpRPC(t, s, key.Secret,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_issue_status","arguments":{"id":1,"status":"resolved"}}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "lacks the scope") {
		t.Fatalf("read-only API key via MCP = %d %s", rec.Code, rec.Body.String())
	}
}

func TestMCPPerProjectScopesAndEditing(t *testing.T) {
	s := mcpTestServer(t)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}
	alpha, err := s.Projects.Create("Alpha", "alpha", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	beta, err := s.Projects.Create("Beta", "beta", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	gamma, err := s.Projects.Create("Gamma", "gamma", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	upsert := func(projectID int64, fp string) int64 {
		t.Helper()
		res, err := s.Issues.Upsert(context.Background(), projectID, fp, "Bug", "E", "v", "", "error", "production", "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return res.Issue.ID
	}
	issueAlpha := upsert(alpha.ID, "fp-alpha")
	issueBeta := upsert(beta.ID, "fp-beta")
	issueGamma := upsert(gamma.ID, "fp-gamma")

	// read everywhere, but write only on Beta: Alpha and Beta are allowed
	// projects, Gamma is not.
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie,
		`{"name":"Scoped","scopes":["read"],"projectIds":[`+itoa(alpha.ID)+`,`+itoa(beta.ID)+`],`+
			`"projectScopes":[{"projectId":`+itoa(beta.ID)+`,"scopes":["read","write"]}]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create scoped = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		ID            int64              `json:"id"`
		Token         string             `json:"token"`
		ProjectScopes []mcp.ProjectScope `json:"projectScopes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatal(err)
	}
	if conn.Token == "" || len(conn.ProjectScopes) != 1 || conn.ProjectScopes[0].ProjectID != beta.ID {
		t.Fatalf("created = %+v", conn)
	}

	call := func(tool string, args string) string {
		t.Helper()
		rec := mcpRPC(t, s, conn.Token,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", tool, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	// Reads work on every allowed project, including the write-only one.
	for _, id := range []int64{issueAlpha, issueBeta} {
		if body := call("get_issue", `{"id":`+itoa(id)+`}`); strings.Contains(body, `"isError":true`) {
			t.Fatalf("read issue %d = %s", id, body)
		}
	}
	if body := call("get_issue", `{"id":`+itoa(issueGamma)+`}`); !strings.Contains(body, "not found") {
		t.Fatalf("read unlisted project issue = %s", body)
	}
	// Alpha is read-only: the write tool is attempted (a project grant has
	// write) but the project check refuses it.
	if body := call("set_issue_status", `{"id":`+itoa(issueAlpha)+`,"status":"resolved"}`); !strings.Contains(body, "not found") {
		t.Fatalf("write on read-only project = %s", body)
	}
	if body := call("set_issue_status", `{"id":`+itoa(issueBeta)+`,"status":"resolved"}`); strings.Contains(body, `"isError":true`) {
		t.Fatalf("write on writable project = %s", body)
	}

	// Editing keeps the token: change Beta to read-only and grant write to
	// Alpha instead.
	upd := postJSON(t, s, http.MethodPut, "/api/v1/mcp/connections/"+itoa(conn.ID), cookie,
		`{"name":"Renamed","scopes":["read"],"projectIds":[`+itoa(alpha.ID)+`,`+itoa(beta.ID)+`],`+
			`"projectScopes":[{"projectId":`+itoa(alpha.ID)+`,"scopes":["read","write"]},{"projectId":`+itoa(beta.ID)+`,"scopes":["read"]}]}`)
	if upd.Code != http.StatusOK || !strings.Contains(upd.Body.String(), `"name":"Renamed"`) {
		t.Fatalf("update = %d %s", upd.Code, upd.Body.String())
	}
	if body := call("set_issue_status", `{"id":`+itoa(issueAlpha)+`,"status":"resolved"}`); strings.Contains(body, `"isError":true`) {
		t.Fatalf("write after update on Alpha = %s", body)
	}
	if body := call("set_issue_status", `{"id":`+itoa(issueBeta)+`,"status":"resolved"}`); !strings.Contains(body, "not found") {
		t.Fatalf("write after update on Beta = %s", body)
	}

	// A project scope outside projectIds is rejected.
	bad := postJSON(t, s, http.MethodPut, "/api/v1/mcp/connections/"+itoa(conn.ID), cookie,
		`{"name":"Bad","projectIds":[`+itoa(alpha.ID)+`],"projectScopes":[{"projectId":`+itoa(beta.ID)+`,"scopes":["read"]}]}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("inconsistent project scope = %d %s", bad.Code, bad.Body.String())
	}
}

// The project id argument is spelled `id` on most tools but `project` on
// list_issues; both spellings must work everywhere a project id is taken,
// and tools/list must say which name is canonical.
func TestMCPProjectIDAlias(t *testing.T) {
	s := mcpTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}
	proj, err := s.Projects.Create("AliasProj", "aliasproj", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.DB.Exec(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, span_id, release, environment, start_timestamp, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"alias-event", proj.ID, "GET /checkout", "trace-alias", "root", "app@1.0.0", "production", stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Issues.Upsert(context.Background(), proj.ID, "fp-alias", "Bug", "E", "v", "", "error", "production", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Alias","scopes":["read"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create connection = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatal(err)
	}

	call := func(tool, args string) string {
		t.Helper()
		rec := mcpRPC(t, s, conn.Token,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", tool, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	ok := func(tool, args, want string) {
		t.Helper()
		if body := call(tool, args); strings.Contains(body, `"isError":true`) || !strings.Contains(body, want) {
			t.Fatalf("%s %s = %s, want success containing %q", tool, args, body, want)
		}
	}

	// get_trace accepts the project id as `project` (the reported failure)
	// and still accepts the canonical `id`.
	ok("get_trace", `{"project":`+itoa(proj.ID)+`,"traceId":"trace-alias"}`, "trace-alias")
	ok("get_trace", `{"id":`+itoa(proj.ID)+`,"traceId":"trace-alias"}`, "trace-alias")
	// The canonical name wins when both are given.
	ok("get_trace", `{"id":`+itoa(proj.ID)+`,"project":999999,"traceId":"trace-alias"}`, "trace-alias")
	// Neither spelling: the error names both.
	if body := call("get_trace", `{"traceId":"trace-alias"}`); !strings.Contains(body, "missing required argument id") || !strings.Contains(body, "alias `project`") {
		t.Fatalf("get_trace without project id = %s", body)
	}
	// Other project-scoped tools take the alias too.
	ok("get_project", `{"project":`+itoa(proj.ID)+`}`, "AliasProj")
	ok("list_project_traces", `{"project":`+itoa(proj.ID)+`}`, "trace-alias")
	// list_issues is the reverse: canonical `project`, alias `id`.
	ok("list_issues", `{"project":`+itoa(proj.ID)+`}`, "Bug")
	ok("list_issues", `{"id":`+itoa(proj.ID)+`}`, "Bug")

	// tools/list advertises both spellings and states the canonical name.
	toolsRec := mcpRPC(t, s, conn.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if toolsRec.Code != http.StatusOK {
		t.Fatalf("tools/list = %d %s", toolsRec.Code, toolsRec.Body.String())
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Schema      struct {
					Properties map[string]any `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(toolsRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	byName := map[string]int{}
	for i, tool := range listed.Result.Tools {
		byName[tool.Name] = i
	}
	for toolName, canonical := range map[string]string{
		"get_project":          "canonical `id`",
		"list_project_logs":    "canonical `id`",
		"list_project_traces":  "canonical `id`",
		"get_trace":            "canonical `id`",
		"list_releases":        "canonical `id`",
		"get_project_overview": "canonical `id`",
		"update_project":       "canonical `id`",
		"send_test_event":      "canonical `id`",
		"list_issues":          "canonical `project`",
	} {
		i, found := byName[toolName]
		if !found {
			t.Fatalf("tools/list is missing %s", toolName)
		}
		tool := listed.Result.Tools[i]
		if !strings.Contains(tool.Description, canonical) {
			t.Errorf("%s description = %q, want it to state %s", toolName, tool.Description, canonical)
		}
		for _, prop := range []string{"id", "project"} {
			if _, found := tool.Schema.Properties[prop]; !found {
				t.Errorf("%s schema is missing %q property", toolName, prop)
			}
		}
	}
}

// list_project_traces filters by name substring and exact release in the
// API itself, so agents do not fetch a page and filter client-side.
func TestMCPListProjectTracesFilters(t *testing.T) {
	s := mcpTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d", rec.Code)
	}
	proj, err := s.Projects.Create("FilterProj", "filterproj", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	rows := []struct {
		eventID, name, release string
	}{
		{"f-checkout", "GET /checkout", "app@1.0.0"},
		{"f-login", "POST /login", "app@2.0.0"},
		{"f-search", "GET /search", "app@1.0.0"},
	}
	for i, row := range rows {
		stamp := base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
		if _, err := s.DB.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, release, environment, start_timestamp, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.eventID, proj.ID, row.name, "trace-"+row.eventID, "root", row.release, "production", stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Filter","scopes":["read"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create connection = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatal(err)
	}

	// listTraces calls the tool and decodes the replayed API page; the
	// returned names are joined newest-first for compact comparisons.
	listTraces := func(args string) string {
		t.Helper()
		rec := mcpRPC(t, s, conn.Token,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_project_traces","arguments":`+args+`}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("list_project_traces = %d %s", rec.Code, rec.Body.String())
		}
		var outer struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &outer); err != nil {
			t.Fatalf("decode rpc response: %v", err)
		}
		if outer.Result.IsError || len(outer.Result.Content) != 1 {
			t.Fatalf("list_project_traces %s = %s", args, rec.Body.String())
		}
		var page struct {
			Items []struct {
				Name    string `json:"name"`
				Release string `json:"release"`
			} `json:"items"`
			TotalCount int64 `json:"total_count"`
		}
		if err := json.Unmarshal([]byte(outer.Result.Content[0].Text), &page); err != nil {
			t.Fatalf("decode page for %s: %v", args, err)
		}
		if page.TotalCount != int64(len(page.Items)) {
			t.Fatalf("filter %s: total_count = %d with %d items", args, page.TotalCount, len(page.Items))
		}
		names := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			names = append(names, item.Name)
		}
		return strings.Join(names, ",")
	}

	pid := itoa(proj.ID)
	cases := []struct {
		args string
		want string // comma-joined names, newest first
	}{
		{`{"id":` + pid + `}`, "GET /search,POST /login,GET /checkout"},
		{`{"id":` + pid + `,"name":"checkout"}`, "GET /checkout"},
		{`{"id":` + pid + `,"name":"GET"}`, "GET /search,GET /checkout"},
		{`{"id":` + pid + `,"release":"app@1.0.0"}`, "GET /search,GET /checkout"},
		// Release is exact, not a substring.
		{`{"id":` + pid + `,"release":"1.0.0"}`, ""},
		{`{"id":` + pid + `,"name":"GET","release":"app@2.0.0"}`, ""},
		{`{"id":` + pid + `,"name":"login","release":"app@2.0.0"}`, "POST /login"},
		// Filters compose with the project alias.
		{`{"project":` + pid + `,"name":"search"}`, "GET /search"},
	}
	for _, tc := range cases {
		if got := listTraces(tc.args); got != tc.want {
			t.Errorf("list_project_traces %s = %q, want %q", tc.args, got, tc.want)
		}
	}

	// tools/list advertises both filters.
	toolsRec := mcpRPC(t, s, conn.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if toolsRec.Code != http.StatusOK {
		t.Fatalf("tools/list = %d %s", toolsRec.Code, toolsRec.Body.String())
	}
	var listed struct {
		Result struct {
			Tools []struct {
				Name   string `json:"name"`
				Schema struct {
					Properties map[string]any `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(toolsRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Result.Tools {
		if tool.Name != "list_project_traces" {
			continue
		}
		for _, prop := range []string{"name", "release"} {
			if _, found := tool.Schema.Properties[prop]; !found {
				t.Errorf("list_project_traces schema is missing %q property", prop)
			}
		}
	}
}

// A large issue (100 events with long messages) must not push its notes
// past the MCP result cap: core fields and notes survive, bulky arrays
// are truncated first and named in an explicit truncation marker.
func TestMCPGetIssuePreservesNotesWithinCap(t *testing.T) {
	s := mcpTestServer(t)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable = %d %s", rec.Code, rec.Body.String())
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", cookie, `{"name":"Reader","scopes":["read"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body.String())
	}
	var conn struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conn); err != nil {
		t.Fatal(err)
	}

	project, err := s.Projects.Create("Big", "big", "production", "", 30)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Issues.Upsert(context.Background(), project.ID, "fp-big", "Big bug", "Error", "boom", "", "error", "production", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	issueID := res.Issue.ID
	if _, err := s.Issues.AddNote(issueID, "verified-note-body-xyz"); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	for i := 0; i < 100; i++ {
		ev := &events.Event{
			EventID:   fmt.Sprintf("ev-%03d", i),
			IssueID:   issueID,
			ProjectID: project.ID,
			Timestamp: base.Add(time.Duration(i) * time.Second),
			Message:   strings.Repeat("x", 4096),
		}
		if err := s.Events.Insert(ev); err != nil {
			t.Fatal(err)
		}
	}

	resp := mcpRPC(t, s, conn.Token,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_issue","arguments":{"id":`+itoa(issueID)+`}}}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("get_issue = %d %s", resp.Code, resp.Body.String())
	}
	var rpc struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &rpc); err != nil {
		t.Fatalf("decode rpc: %v", err)
	}
	if rpc.Result.IsError || len(rpc.Result.Content) != 1 {
		t.Fatalf("get_issue result = %s", resp.Body.String())
	}
	text := rpc.Result.Content[0].Text
	if len(text) > maxMCPResultBytes {
		t.Fatalf("result text = %d bytes, want <= %d", len(text), maxMCPResultBytes)
	}
	var payload struct {
		Issue struct {
			ID int64 `json:"id"`
		} `json:"issue"`
		Notes []struct {
			Body string `json:"body"`
		} `json:"notes"`
		TruncatedFields []string `json:"truncatedFields"`
		Events          []any    `json:"events"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("inner payload is not valid JSON: %v (tail: %s)", err, text[max(0, len(text)-100):])
	}
	if payload.Issue.ID != issueID {
		t.Fatalf("issue id = %d, want %d", payload.Issue.ID, issueID)
	}
	if len(payload.Notes) != 1 || payload.Notes[0].Body != "verified-note-body-xyz" {
		t.Fatalf("notes = %+v, want the added note", payload.Notes)
	}
	found := false
	for _, f := range payload.TruncatedFields {
		if f == "events" {
			found = true
		}
	}
	if !found {
		t.Fatalf("truncatedFields = %v, want it to name events", payload.TruncatedFields)
	}
}

func TestMCPGetTraceDescriptionDocumentsSummaryAndSpanIDs(t *testing.T) {
	tool, ok := mcpToolByName["get_trace"]
	if !ok {
		t.Fatal("get_trace tool missing")
	}
	for _, want := range []string{"spanId", "parentSpanId", "summary", "byOp", "dbByDescription", "repeated", "byProcedure", "orpc."} {
		if !strings.Contains(tool.Description, want) {
			t.Errorf("get_trace description missing %q: %s", want, tool.Description)
		}
	}
}

func TestMCPGetTraceIncludesSummary(t *testing.T) {
	s := mcpTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := s.Auth.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, s.Auth, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", cookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable mcp = %d %s", rec.Code, rec.Body.String())
	}
	p, err := s.Projects.Create("Traces", "mcp-trace-summary", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	stamp := now.UTC().Format(time.RFC3339Nano)
	res, err := s.DB.Exec(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, span_id, start_timestamp, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"mcp-summary-event", p.ID, "POST /batch", "trace-mcp-summary", "root-span", stamp, stamp)
	if err != nil {
		t.Fatal(err)
	}
	txnID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct{ spanID, parentID, op, description string }{
		{"proc-a", "root-span", "orpc.listUsers", "listUsers"},
		{"db-1", "proc-a", "db.query", "SELECT * FROM users WHERE id = ?"},
		{"db-2", "proc-a", "db.query", "SELECT * FROM users WHERE id = ?"},
		{"db-3", "proc-a", "db.query", "SELECT * FROM users WHERE id = ?"},
		{"db-4", "proc-a", "db.query", "SELECT * FROM orders WHERE id = ?"},
	}
	for _, row := range rows {
		if _, err := s.DB.Exec(`INSERT INTO spans
			(transaction_id, project_id, trace_id, span_id, parent_span_id, op, description, start_timestamp, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			txnID, p.ID, "trace-mcp-summary", row.spanID, row.parentID, row.op, row.description, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	key, err := s.APIKeys.Create("assistant", sql.NullInt64{}, []string{"read"}, "")
	if err != nil {
		t.Fatal(err)
	}
	rec := mcpRPC(t, s, key.Secret,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_trace","arguments":{"id":`+itoa(p.ID)+`,"traceId":"trace-mcp-summary"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("get_trace = %d %s", rec.Code, rec.Body.String())
	}
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rpc); err != nil || len(rpc.Result.Content) != 1 || rpc.Result.IsError {
		t.Fatalf("get_trace response = %s (err %v)", rec.Body.String(), err)
	}
	var trace struct {
		Spans   []map[string]any `json:"spans"`
		Summary struct {
			Repeated []struct {
				Description string `json:"description"`
				Count       int    `json:"count"`
			} `json:"repeated"`
			ByProcedure []struct {
				Procedure string `json:"procedure"`
				DBCount   int    `json:"dbCount"`
			} `json:"byProcedure"`
		} `json:"summary"`
	}
	if err := json.Unmarshal([]byte(rpc.Result.Content[0].Text), &trace); err != nil {
		t.Fatalf("get_trace text is not trace JSON: %v (%s)", err, rpc.Result.Content[0].Text)
	}
	if len(trace.Spans) != len(rows) {
		t.Fatalf("raw spans = %d, want %d unchanged", len(trace.Spans), len(rows))
	}
	if len(trace.Summary.Repeated) != 1 || trace.Summary.Repeated[0].Description != "SELECT * FROM users WHERE id = ?" || trace.Summary.Repeated[0].Count != 3 {
		t.Fatalf("summary.repeated = %+v, want the users query x3 only", trace.Summary.Repeated)
	}
	if len(trace.Summary.ByProcedure) != 1 || trace.Summary.ByProcedure[0].Procedure != "orpc.listUsers" || trace.Summary.ByProcedure[0].DBCount != 4 {
		t.Fatalf("summary.byProcedure = %+v, want orpc.listUsers with 4 DB spans", trace.Summary.ByProcedure)
	}
}
