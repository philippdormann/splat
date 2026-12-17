// MCP (Model Context Protocol) Streamable HTTP endpoint and the settings
// API for browser-approved assistant connections.
//
// The endpoint speaks JSON-RPC 2.0 over POST /mcp. Tools deliberately do
// not duplicate the REST handlers: each tool maps to an existing
// /api/v1/... route, which is replayed internally with the caller's Bearer
// token. That keeps permissions, project scoping and 404 semantics
// identical to the documented API as it evolves.
package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/mcp"
)

// MCP tools/list advertises this protocol version; initialize echoes the
// version a client asks for so older clients can still bootstrap.
const mcpProtocolVersion = "2025-06-18"

const maxMCPResultBytes = 256 << 10 // keep a single tool result model-sized

// --- settings / connection management ---

func (s *Server) mcpSettingsData() map[string]any {
	enabled := false
	if s.MCP != nil {
		enabled = s.MCP.Enabled()
	}
	return map[string]any{
		"enabled":  enabled,
		"endpoint": strings.TrimRight(s.PublicURL, "/") + "/mcp",
	}
}

func (s *Server) apiMCPSettingsGet(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.mcpSettingsData())
}

func (s *Server) apiMCPSettingsSave(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "mcp not configured")
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.MCP.SetEnabled(input.Enabled); err != nil {
		s.Logger.Error("save mcp settings", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SettingsSaved, "mcp", "", `{"enabled":`+strconv.FormatBool(input.Enabled)+`}`)
	s.apiMCPSettingsGet(w, r)
}

func (s *Server) apiMCPConnectionsList(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "mcp not configured")
		return
	}
	userID, ok := s.sessionUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	connections, err := s.MCP.List(userID)
	if err != nil {
		s.Logger.Error("list mcp connections", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := s.mcpSettingsData()
	out["connections"] = connections
	writeJSON(w, http.StatusOK, out)
}

// viewerWriteConnectionDenied rejects write-scoped connections for viewers:
// a read-only user must not delegate write access to an assistant token.
// Read-only connections remain available. It writes the error response.
func (s *Server) viewerWriteConnectionDenied(w http.ResponseWriter, userID int64, input mcpConnectionInput) bool {
	if s.Auth == nil || s.Auth.RoleOf(userID) != auth.RoleViewer {
		return false
	}
	if scopeAllows(input.Scopes, mcp.ScopeWrite) {
		writeAPIError(w, http.StatusForbidden, "viewers are read-only")
		return true
	}
	for _, ps := range append(input.ProjectScopes, input.ProjectScopesSnake...) {
		if scopeAllows(ps.Scopes, mcp.ScopeWrite) {
			writeAPIError(w, http.StatusForbidden, "viewers are read-only")
			return true
		}
	}
	return false
}

func (s *Server) apiMCPConnectionsCreate(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "mcp not configured")
		return
	}
	userID, ok := s.sessionUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var input mcpConnectionInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if s.viewerWriteConnectionDenied(w, userID, input) {
		return
	}
	name, scopes, projectIDs, projectScopes, ok := s.mcpConnectionConfig(w, r, input)
	if !ok {
		return
	}
	c, err := s.MCP.Create(userID, name, scopes, projectIDs, projectScopes)
	if err != nil {
		if isMCPInputError(err) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.Logger.Error("create mcp connection", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SettingsSaved, "mcp_connection", strconv.FormatInt(c.ID, 10), `{"op":"connect"}`)
	writeJSON(w, http.StatusCreated, c)
}

// apiMCPConnectionsUpdate replaces a connection's name, scopes and project
// access. The bearer token stays the same, so the assistant keeps working
// with its existing secret.
func (s *Server) apiMCPConnectionsUpdate(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "mcp not configured")
		return
	}
	userID, ok := s.sessionUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	var input mcpConnectionInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if s.viewerWriteConnectionDenied(w, userID, input) {
		return
	}
	name, scopes, projectIDs, projectScopes, ok := s.mcpConnectionConfig(w, r, input)
	if !ok {
		return
	}
	c, err := s.MCP.Update(id, userID, name, scopes, projectIDs, projectScopes)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		if isMCPInputError(err) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.Logger.Error("update mcp connection", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SettingsSaved, "mcp_connection", strconv.FormatInt(c.ID, 10), `{"op":"update"}`)
	writeJSON(w, http.StatusOK, c)
}

// mcpConnectionInput accepts the browser UI's camelCase fields plus the
// snake_case and single-project aliases older clients send.
type mcpConnectionInput struct {
	Name               string             `json:"name"`
	Scopes             []string           `json:"scopes"`
	ProjectID          *int64             `json:"projectId"`
	ProjectIDs         []int64            `json:"projectIds"`
	Projects           []int64            `json:"projects"`
	ProjectIds         []int64            `json:"project_ids"`
	ProjectScopes      []mcp.ProjectScope `json:"projectScopes"`
	ProjectScopesSnake []mcp.ProjectScope `json:"project_scopes"`
}

func isMCPInputError(err error) bool {
	msg := err.Error()
	for _, prefix := range []string{"unknown scope", "name ", "project scope", "duplicate project scope"} {
		if strings.HasPrefix(msg, prefix) {
			return true
		}
	}
	return false
}

// mcpConnectionConfig merges the project aliases, de-duplicates them and
// verifies every referenced project exists and is accessible to the
// approving user. An admin may pick any project; members are limited to
// their grants. It writes the error response itself.
func (s *Server) mcpConnectionConfig(w http.ResponseWriter, r *http.Request, input mcpConnectionInput) (string, []string, []int64, []mcp.ProjectScope, bool) {
	projectIDs := []int64{}
	if input.ProjectID != nil {
		projectIDs = append(projectIDs, *input.ProjectID)
	}
	projectIDs = append(projectIDs, input.ProjectIDs...)
	projectIDs = append(projectIDs, input.Projects...)
	projectIDs = append(projectIDs, input.ProjectIds...)
	seen := map[int64]bool{}
	validated := []int64{}
	for _, pid := range projectIDs {
		if pid <= 0 || seen[pid] {
			continue
		}
		seen[pid] = true
		if _, err := s.Projects.Get(pid); err != nil {
			writeAPIError(w, http.StatusBadRequest, "unknown project")
			return "", nil, nil, nil, false
		}
		if !s.canAccessProject(r, pid) {
			writeAPIError(w, http.StatusForbidden, "no access to project")
			return "", nil, nil, nil, false
		}
		validated = append(validated, pid)
	}
	projectScopes := append([]mcp.ProjectScope{}, input.ProjectScopes...)
	projectScopes = append(projectScopes, input.ProjectScopesSnake...)
	for _, ps := range projectScopes {
		if ps.ProjectID <= 0 {
			writeAPIError(w, http.StatusBadRequest, "project scope requires a positive projectId")
			return "", nil, nil, nil, false
		}
		if _, err := s.Projects.Get(ps.ProjectID); err != nil {
			writeAPIError(w, http.StatusBadRequest, "unknown project")
			return "", nil, nil, nil, false
		}
		if !s.canAccessProject(r, ps.ProjectID) {
			writeAPIError(w, http.StatusForbidden, "no access to project")
			return "", nil, nil, nil, false
		}
		if len(validated) > 0 && !seen[ps.ProjectID] {
			writeAPIError(w, http.StatusBadRequest, "project scope for a project outside projectIds")
			return "", nil, nil, nil, false
		}
	}
	return input.Name, input.Scopes, validated, projectScopes, true
}

func (s *Server) apiMCPConnectionsDelete(w http.ResponseWriter, r *http.Request) {
	if s.MCP == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "mcp not configured")
		return
	}
	userID, ok := s.sessionUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.MCP.Delete(id, userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		s.Logger.Error("delete mcp connection", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SettingsSaved, "mcp_connection", strconv.FormatInt(id, 10), `{"op":"disconnect"}`)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- JSON-RPC transport ---

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

func writeMCPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func mcpFail(id json.RawMessage, code int, message string) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}}
}

func mcpOK(id json.RawMessage, result any) mcpResponse {
	return mcpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func (s *Server) apiMCP(w http.ResponseWriter, r *http.Request) {
	// Disabled by default: no route leakage, no auth hints, plain 404.
	if s.MCP == nil || !s.MCP.Enabled() {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPost:
		// handled below
	case http.MethodDelete:
		// Stateless server: nothing to tear down. Clients may send this
		// when they drop a session; acknowledge it.
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	a := s.authenticateBearer(r)
	if !a.ok() {
		w.Header().Set("WWW-Authenticate", `Bearer realm="splat"`)
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIBodyBytes))
	if err != nil {
		writeMCPJSON(w, http.StatusBadRequest, mcpFail(nil, -32700, "parse error"))
		return
	}
	var raw json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		writeMCPJSON(w, http.StatusBadRequest, mcpFail(nil, -32700, "parse error"))
		return
	}

	if len(raw) > 0 && raw[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(raw, &batch); err != nil {
			writeMCPJSON(w, http.StatusBadRequest, mcpFail(nil, -32700, "parse error"))
			return
		}
		responses := make([]mcpResponse, 0, len(batch))
		for _, item := range batch {
			if resp, ok := s.handleMCPMessage(r, a, item); ok {
				responses = append(responses, resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeMCPJSON(w, http.StatusOK, responses)
		return
	}
	resp, ok := s.handleMCPMessage(r, a, raw)
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeMCPJSON(w, http.StatusOK, resp)
}

// handleMCPMessage handles one JSON-RPC message. The boolean is false for
// notifications, which must not receive a response.
func (s *Server) handleMCPMessage(r *http.Request, a apiAuth, raw json.RawMessage) (mcpResponse, bool) {
	var req mcpRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.JSONRPC != "2.0" {
		return mcpFail(nil, -32600, "invalid request"), true
	}
	notification := len(req.ID) == 0 || string(req.ID) == "null"
	if notification {
		// Notifications are fire-and-forget; unknown ones are ignored.
		s.dispatchMCP(r, a, req)
		return mcpResponse{}, false
	}
	return s.dispatchMCP(r, a, req), true
}

func (s *Server) dispatchMCP(r *http.Request, a apiAuth, req mcpRequest) mcpResponse {
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		version := params.ProtocolVersion
		if version == "" {
			version = mcpProtocolVersion
		}
		return mcpOK(req.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "splat", "version": s.Version},
		})
	case "ping":
		return mcpOK(req.ID, map[string]any{})
	case "notifications/initialized", "notifications/cancelled":
		return mcpResponse{}
	case "tools/list":
		return mcpOK(req.ID, map[string]any{"tools": mcpTools})
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return mcpFail(req.ID, -32602, "invalid params: name is required")
		}
		tool, ok := mcpToolByName[params.Name]
		if !ok {
			return mcpFail(req.ID, -32602, "unknown tool: "+params.Name)
		}
		args := map[string]any{}
		if len(params.Arguments) > 0 && string(params.Arguments) != "null" {
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				return mcpFail(req.ID, -32602, "invalid params: arguments must be an object")
			}
		}
		allowed := a.canRead()
		if tool.Write {
			allowed = a.canWrite()
		}
		if !allowed {
			return mcpToolError(req.ID, "this credential lacks the scope required for "+params.Name)
		}
		return mcpOK(req.ID, s.callMCPTool(r, tool, args))
	default:
		return mcpFail(req.ID, -32601, "method not found: "+req.Method)
	}
}

func mcpToolText(text string) map[string]any {
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

func mcpToolErrorResult(message string) map[string]any {
	result := mcpToolText(message)
	result["isError"] = true
	return result
}

func mcpToolError(id json.RawMessage, message string) mcpResponse {
	return mcpOK(id, mcpToolErrorResult(message))
}

// --- tool catalog ---

type mcpTool struct {
	Write       bool              `json:"-"`
	Method      string            `json:"-"`
	Path        string            `json:"-"`
	Aliases     map[string]string `json:"-"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Schema      map[string]any    `json:"inputSchema"`
}

func mcpObject(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		req := make([]any, 0, len(required))
		for _, field := range required {
			req = append(req, field)
		}
		schema["required"] = req
	}
	return schema
}

func mcpString(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpInteger(description string) map[string]any {
	return map[string]any{"type": "integer", "description": description}
}

func mcpBool(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

// The canonical project-id argument is `id` (the REST path parameter),
// except on list_issues where the REST query parameter is `project`.
// The other name is accepted as an alias so agents do not have to guess
// which spelling a tool expects; the canonical name wins on conflict.
const (
	projectIDArgNote     = "Project id: canonical `id`; `project` is accepted as an alias."
	projectFilterArgNote = "Project filter: canonical `project`; `id` is accepted as an alias."
)

var (
	mcpProjectIDAliases     = map[string]string{"project": "id"}
	mcpProjectFilterAliases = map[string]string{"id": "project"}
)

// mcpAliasedObject builds a schema where one argument may be given under
// its canonical name or its alias: anyOf expresses that either suffices.
func mcpAliasedObject(props map[string]any, canonical, alias string, otherRequired ...string) map[string]any {
	schema := mcpObject(props, otherRequired...)
	schema["anyOf"] = []any{
		map[string]any{"required": []string{canonical}},
		map[string]any{"required": []string{alias}},
	}
	return schema
}

var mcpTools = []mcpTool{
	{
		Name: "list_projects", Description: "List projects visible to the caller, with optional search, platform/activity filters and pagination.",
		Method: http.MethodGet, Path: "/api/v1/projects",
		Schema: mcpObject(map[string]any{
			"query":    mcpString("Filter by project name or slug."),
			"platform": mcpString("Comma-separated platform ids, e.g. python-django,node-express."),
			"seen":     mcpString("Keep projects with an issue seen in this window (24h, 7d, ... up to 90d)."),
			"page":     mcpInteger("1-based page, default 1."),
			"per_page": mcpInteger("Page size, default 25, max 100."),
		}),
	},
	{
		Name: "get_project", Description: "Get one project's settings, DSN and setup snippets. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":      mcpInteger("Project id (canonical name)."),
			"project": mcpInteger("Project id (alias for `id`)."),
		}, "id", "project"),
	},
	{
		Name: "list_issues", Description: "List issues with filters; results are limited to the caller's granted projects. " + projectFilterArgNote + " The release filter matches issues whose last-seen release (the get_issue release field) equals the given release.",
		Method: http.MethodGet, Path: "/api/v1/issues", Aliases: mcpProjectFilterAliases,
		Schema: mcpObject(map[string]any{
			"q": mcpString("Free-text search."), "status": mcpString("unresolved, resolved, ignored or muted."),
			"environment": mcpString("Environment filter."),
			"project":     mcpInteger("Project id filter (canonical name)."),
			"id":          mcpInteger("Project id filter (alias for `project`)."),
			"release":     mcpString("Only issues whose last-seen release \u2014 the release of the issue's most recent event, i.e. the release field returned by get_issue \u2014 exactly equals this value (see list_releases for version names). It is not \"ever seen in\" this release."),
			"page":        mcpInteger("1-based page."), "per_page": mcpInteger("Page size, 10-200."),
			"sort": mcpString("Sort order."),
		}),
	},
	{
		Name: "get_issue", Description: "Get an issue with stack trace, tags, breadcrumbs and notes. latestTraceId/exampleTraceIds are structured trace references for get_trace. Large payloads shrink bulky fields first (named in truncatedFields); core issue fields and notes are preserved.",
		Method: http.MethodGet, Path: "/api/v1/issues/{id}",
		Schema: mcpObject(map[string]any{
			"id": mcpInteger("Issue id (not a project id)."), "event": mcpString("Optional event id to inspect."),
		}, "id"),
	},
	{
		Name: "list_project_logs", Description: "List stored log entries for a project. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/logs", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"level":       mcpString("Level filter; comma-separated for several levels."),
			"environment": mcpString("Environment filter; comma-separated for several."),
			"q":           mcpString("Message substring search."),
			"trace":       mcpString("Trace id filter; comma-separated for several."),
			"attributes":  mcpString("Attribute filter, e.g. service:api status>400 dur:10..20 tags:[a,b]."),
			"limit":       mcpInteger("Max entries."), "offset": mcpInteger("Offset."),
		}, "id", "project"),
	},
	{
		Name: "list_project_traces", Description: "List recent transactions (traces) for a project, optionally filtered by name substring and exact release. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/traces", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
			"name":    mcpString("Only transactions whose name contains this substring."),
			"release": mcpString("Only transactions with exactly this release."),
			"limit":   mcpInteger("Max transactions."),
		}, "id", "project"),
	},
	{
		Name: "list_project_metrics", Description: "List a project's application metrics (trace_metric samples) in a window, with type, unit, sample count, last value and sparkline. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"period":      mcpString("Window: 1h, 24h/1d, 7d, 14d, 30d or 90d (default 24h)."),
			"environment": mcpString("Environment filter; comma-separated for several."),
		}, "id", "project"),
	},
	{
		Name: "get_metrics_overview", Description: "Get a project's metric overview: current vs previous window figures, samples per bucket by type, and per-metric trends. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics/overview", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"period":      mcpString("Window: 1h, 24h/1d, 7d, 14d, 30d or 90d (default 24h)."),
			"environment": mcpString("Environment filter; comma-separated for several."),
		}, "id", "project"),
	},
	{
		Name: "get_metric_timeseries", Description: "Get one metric's bucketed aggregates over time, optionally split by an attribute. Aggregates are type-scoped: counter sum/per_second/per_minute; gauge avg/last/min/max/sum/count/rates; distribution p50/p75/p90/p95/p99/avg/sum/min/max/count/rates. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics/timeseries", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"name":        mcpString("Metric name."),
			"type":        mcpString("counter, gauge or distribution."),
			"unit":        mcpString("Exact unit (empty = no unit); omit with anyUnit for any unit."),
			"anyUnit":     mcpBool("Match every unit."),
			"aggregate":   mcpString("Aggregate or comma-separated list."),
			"group_by":    mcpString("Attribute key to split by."),
			"attributes":  mcpString("Attribute filter, e.g. carrier:dhl status>=400."),
			"environment": mcpString("Environment filter."),
			"period":      mcpString("Window preset (default 24h)."),
		}, "id", "project", "name", "type", "aggregate"),
	},
	{
		Name: "get_metric_aggregates", Description: "Get one metric's aggregates over the whole window, one row per group. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics/aggregates", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"name":        mcpString("Metric name."),
			"type":        mcpString("counter, gauge or distribution."),
			"unit":        mcpString("Exact unit (empty = no unit); omit with anyUnit for any unit."),
			"anyUnit":     mcpBool("Match every unit."),
			"aggregate":   mcpString("Aggregate or comma-separated list."),
			"group_by":    mcpString("Attribute key to split by."),
			"attributes":  mcpString("Attribute filter, e.g. carrier:dhl status>=400."),
			"environment": mcpString("Environment filter."),
			"period":      mcpString("Window preset (default 24h)."),
		}, "id", "project", "name", "type", "aggregate"),
	},
	{
		Name: "list_metric_samples", Description: "List one metric's samples with capped totals, sortable by timestamp or value. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics/samples", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":          mcpInteger("Project id (canonical name)."),
			"project":     mcpInteger("Project id (alias for `id`)."),
			"name":        mcpString("Metric name."),
			"type":        mcpString("counter, gauge or distribution."),
			"unit":        mcpString("Exact unit (empty = no unit); omit with anyUnit for any unit."),
			"anyUnit":     mcpBool("Match every unit."),
			"attributes":  mcpString("Attribute filter, e.g. carrier:dhl status>=400."),
			"environment": mcpString("Environment filter."),
			"period":      mcpString("Window preset (default 24h)."),
			"sort":        mcpString("timestamp, -timestamp (default), value or -value."),
			"limit":       mcpInteger("Max samples (default 50, max 200)."),
			"offset":      mcpInteger("Offset."),
		}, "id", "project", "name", "type"),
	},
	{
		Name: "get_metric_sample", Description: "Get one metric sample plus what else its trace holds: errors, logs, spans/transactions and other metric samples. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/metrics/samples/{sampleId}", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id":       mcpInteger("Project id (canonical name)."),
			"project":  mcpInteger("Project id (alias for `id`)."),
			"sampleId": mcpInteger("Sample id (from list_metric_samples)."),
		}, "id", "project", "sampleId"),
	},
	{
		Name: "get_trace", Description: "Get one transaction with its spans and events. " + projectIDArgNote + " Includes a server-side summary (byOp op counts, dbByDescription DB counts by op+description, repeated = the >=3 subset, byProcedure per-procedure splits attributed by walking parentSpanId to the orpc.<procedure> ancestor or root operation) so callers need not count spans themselves; the raw spans array is unchanged. Span objects use camelCase spanId and parentSpanId fields (plus op and description) to link each span to its parent.",
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/traces/{traceId}", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
			"traceId": mcpString("Trace id."),
		}, "id", "project", "traceId"),
	},
	{
		Name: "list_releases", Description: "List releases and their crash-free health for a project. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/releases", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
		}, "id", "project"),
	},
	{
		Name: "get_dashboard", Description: "Get fleet-wide dashboard stats and charts.",
		Method: http.MethodGet, Path: "/api/v1/dashboard",
		Schema: mcpObject(map[string]any{"range": mcpString("24h (default), 7d or 30d.")}),
	},
	{
		Name: "get_project_overview", Description: "Get a project's event volume, top issues and session health. " + projectIDArgNote,
		Method: http.MethodGet, Path: "/api/v1/projects/{id}/overview", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
			"period": mcpString("24h (default), 7d or 30d."),
		}, "id", "project"),
	},
	{
		Name: "set_issue_status", Write: true, Description: "Resolve, ignore, reopen or mute an issue. Returns the updated issue summary (id, status, statusDetails).",
		Method: http.MethodPost, Path: "/api/v1/issues/{id}/status",
		Schema: mcpObject(map[string]any{
			"id": mcpInteger("Issue id (not a project id)."), "status": mcpString("resolved, unresolved, ignored or muted."),
			"mutedUntil": mcpString("RFC3339 timestamp for timed mute."), "mutedCount": mcpInteger("Mute the next N appearances."),
			"resolveInRelease": mcpBool("With status resolved: pin the resolve to the issue's current release (resolve in next release); only a later release reopens it."),
			"inRelease":        mcpString("With status resolved: pin the resolve to this named release instead; only a later release reopens it."),
		}, "id", "status"),
	},
	{
		Name: "add_issue_note", Write: true, Description: "Add a triage note to an issue.",
		Method: http.MethodPost, Path: "/api/v1/issues/{id}/notes",
		Schema: mcpObject(map[string]any{
			"id": mcpInteger("Issue id (not a project id)."), "body": mcpString("Note text."),
		}, "id", "body"),
	},
	{
		Name: "delete_issue_note", Write: true, Description: "Delete a triage note from an issue.",
		Method: http.MethodDelete, Path: "/api/v1/issues/{id}/notes/{noteId}",
		Schema: mcpObject(map[string]any{
			"id": mcpInteger("Issue id (not a project id)."), "noteId": mcpInteger("Note id."),
		}, "id", "noteId"),
	},
	{
		Name: "bulk_update_issues", Write: true, Description: "Change the status of up to 100 issues at once. Returns one updated issue summary (id, status, statusDetails) per issue under issues.",
		Method: http.MethodPost, Path: "/api/v1/issues/bulk",
		Schema: mcpObject(map[string]any{
			"ids":        map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "1-100 issue ids."},
			"status":     mcpString("resolved, unresolved, ignored or muted."),
			"mutedUntil": mcpString("RFC3339 timestamp for timed mute."), "mutedCount": mcpInteger("Mute the next N appearances."),
			"resolveInRelease": mcpBool("With status resolved: pin every resolve to each issue's current release (resolve in next release); only a later release reopens it."),
			"inRelease":        mcpString("With status resolved: pin every resolve to this named release instead; only a later release reopens it."),
		}, "ids", "status"),
	},
	{
		Name: "update_project", Write: true, Description: "Update a project's name, platform, environment, retention, logo or enabled flag. " + projectIDArgNote,
		Method: http.MethodPatch, Path: "/api/v1/projects/{id}", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
			"name":               mcpString("New name."),
			"defaultEnvironment": mcpString("New default environment."), "platform": mcpString("New platform id."),
			"retentionDays": mcpInteger("Event retention in days."), "enabled": mcpBool("Enable or disable ingestion."),
			"logo": mcpString("Logo as an http(s) URL or image data URI; empty string clears it."),
		}, "id", "project"),
	},
	{
		Name: "send_test_event", Write: true, Description: "Send a synthetic error through the real ingestion pipeline to verify a project. " + projectIDArgNote,
		Method: http.MethodPost, Path: "/api/v1/projects/{id}/test-event", Aliases: mcpProjectIDAliases,
		Schema: mcpAliasedObject(map[string]any{
			"id": mcpInteger("Project id (canonical name)."), "project": mcpInteger("Project id (alias for `id`)."),
		}, "id", "project"),
	},
}

var mcpToolByName = func() map[string]mcpTool {
	out := make(map[string]mcpTool, len(mcpTools))
	for _, tool := range mcpTools {
		out[tool.Name] = tool
	}
	return out
}()

func mcpPathArg(path, key string) bool {
	return strings.Contains(path, "{"+key+"}")
}

func mcpPathArgs(path string) []string {
	var out []string
	for {
		start := strings.IndexByte(path, '{')
		if start < 0 {
			return out
		}
		end := strings.IndexByte(path[start:], '}')
		if end < 0 {
			return out
		}
		out = append(out, path[start+1:start+end])
		path = path[start+end+1:]
	}
}

// normalizeMCPArgAliases folds each declared alias argument into its
// canonical name and drops the alias, so it never leaks into the query
// string or request body. The canonical name wins when both are given.
func normalizeMCPArgAliases(tool mcpTool, args map[string]any) {
	for alias, canonical := range tool.Aliases {
		value, ok := args[alias]
		if !ok {
			continue
		}
		delete(args, alias)
		if existing, present := args[canonical]; present && existing != nil && mcpValueString(existing) != "" {
			continue
		}
		args[canonical] = value
	}
}

func mcpToolAlias(tool mcpTool, canonical string) string {
	for alias, canon := range tool.Aliases {
		if canon == canonical {
			return alias
		}
	}
	return ""
}

// translateMCPResolvePin folds the status tools' flat release-pin
// params (resolveInRelease, inRelease) into the statusDetails object
// the HTTP status/bulk endpoints understand. Forwarded verbatim the
// flat keys were ignored by the handlers, so a resolve-in-next-release
// silently degraded to a plain resolve that reopened on the next event
// in the same release. An explicit inRelease wins over
// resolveInRelease, matching the HTTP handler, which passes the named
// release through and only treats an empty one as "next release".
func translateMCPResolvePin(args map[string]any) {
	resolveInRelease, hasResolve := args["resolveInRelease"]
	inRelease, hasInRelease := args["inRelease"]
	if !hasResolve && !hasInRelease {
		return
	}
	delete(args, "resolveInRelease")
	delete(args, "inRelease")
	details, _ := args["statusDetails"].(map[string]any)
	if details == nil {
		details = map[string]any{}
	}
	if s, ok := inRelease.(string); ok && s != "" {
		details["inRelease"] = s
	}
	if b, ok := resolveInRelease.(bool); ok && b {
		details["inNextRelease"] = true
	}
	if len(details) > 0 {
		args["statusDetails"] = details
	} else {
		delete(args, "statusDetails")
	}
}

// callMCPTool replays a tool call against the real JSON API with the
// caller's Bearer token. Path placeholders come from arguments; the rest
// become query parameters (reads) or the JSON body (writes).
func (s *Server) callMCPTool(r *http.Request, tool mcpTool, args map[string]any) map[string]any {
	normalizeMCPArgAliases(tool, args)
	path := tool.Path
	for _, key := range mcpPathArgs(tool.Path) {
		value, ok := args[key]
		if !ok || value == nil || mcpValueString(value) == "" {
			message := "invalid params: missing required argument " + key
			if alias := mcpToolAlias(tool, key); alias != "" {
				message += " (or its alias `" + alias + "`)"
			}
			return mcpToolErrorResult(message)
		}
		path = strings.ReplaceAll(path, "{"+key+"}", url.PathEscape(mcpValueString(value)))
	}

	if tool.Name == "set_issue_status" || tool.Name == "bulk_update_issues" {
		translateMCPResolvePin(args)
	}

	query := url.Values{}
	body := map[string]any{}
	for key, value := range args {
		if mcpPathArg(tool.Path, key) || value == nil {
			continue
		}
		if tool.Method == http.MethodGet || tool.Method == http.MethodDelete {
			query.Set(key, mcpValueString(value))
		} else {
			body[key] = value
		}
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reader io.Reader
	if tool.Method != http.MethodGet && tool.Method != http.MethodDelete {
		encoded, err := json.Marshal(body)
		if err != nil {
			return mcpToolErrorResult("invalid params: arguments could not be encoded")
		}
		reader = bytes.NewReader(encoded)
	}
	if s.mux == nil {
		return mcpToolErrorResult("internal error: router not configured")
	}
	internalReq, err := http.NewRequestWithContext(r.Context(), tool.Method, target, reader)
	if err != nil {
		return mcpToolErrorResult("invalid params: bad request target")
	}
	internalReq.Header.Set("Authorization", r.Header.Get("Authorization"))
	internalReq.Header.Set("Content-Type", "application/json")
	rec := &mcpCapture{header: make(http.Header)}
	s.mux.ServeHTTP(rec, internalReq)

	text := strings.TrimSpace(rec.body.String())
	if rec.status >= http.StatusBadRequest {
		var payload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(rec.body.Bytes(), &payload) == nil && payload.Error != "" {
			text = payload.Error
		}
		if text == "" {
			text = "splat API returned " + strconv.Itoa(rec.status)
		}
		return mcpToolErrorResult(text)
	}
	return mcpToolText(truncateMCPResult(tool, text))
}

// truncateMCPResult caps a tool result at maxMCPResultBytes. For get_issue
// it shrinks bulky fields first so core issue fields, trace ids and notes
// survive; every shrunk field is named in the payload's truncatedFields
// marker instead of a key silently vanishing past a byte cut. Other tools
// keep the plain byte cap.
func truncateMCPResult(tool mcpTool, text string) string {
	if len(text) <= maxMCPResultBytes {
		return text
	}
	if tool.Name == "get_issue" {
		if shrunk, ok := shrinkIssuePayload(text); ok {
			return shrunk
		}
	}
	return text[:maxMCPResultBytes] + "\n… result truncated"
}

// shrinkIssuePayload rewrites an oversized issue-detail payload to fit
// maxMCPResultBytes. Omission order is least-value first: the duplicated
// rawEvent/stacktraceJSON/exception views, then the events list and
// breadcrumbs (halved repeatedly), then per-frame stacktrace detail and
// frames, then contexts/tags/links. Note bodies are halved only as a last
// resort and the notes themselves are never dropped.
func shrinkIssuePayload(text string) (string, bool) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		return "", false
	}
	var truncated []string
	mark := func(field string) {
		for _, f := range truncated {
			if f == field {
				return
			}
		}
		truncated = append(truncated, field)
	}
	fits := func() bool {
		if len(truncated) > 0 {
			payload["truncatedFields"] = truncated
		} else {
			delete(payload, "truncatedFields")
		}
		b, err := json.Marshal(payload)
		return err == nil && len(b) <= maxMCPResultBytes
	}
	result := func() (string, bool) {
		if len(truncated) > 0 {
			payload["truncatedFields"] = truncated
		}
		b, err := json.Marshal(payload)
		return string(b), err == nil
	}
	for _, field := range []string{"rawEvent", "stacktraceJSON", "exception"} {
		if _, ok := payload[field]; !ok {
			continue
		}
		delete(payload, field)
		mark(field)
		if fits() {
			return result()
		}
	}
	halve := func(field string) {
		for !fits() {
			arr, ok := payload[field].([]any)
			if !ok || len(arr) == 0 {
				return
			}
			payload[field] = arr[:len(arr)/2]
			mark(field)
		}
	}
	halve("events")
	if fits() {
		return result()
	}
	halve("breadcrumbs")
	if fits() {
		return result()
	}
	if frames, ok := payload["stacktrace"].([]any); ok && len(frames) > 0 {
		changed := false
		for _, frame := range frames {
			m, ok := frame.(map[string]any)
			if !ok {
				continue
			}
			for _, key := range []string{"vars", "preContext", "postContext", "contextLine"} {
				if _, present := m[key]; present {
					delete(m, key)
					changed = true
				}
			}
		}
		if changed {
			mark("stacktrace")
			if fits() {
				return result()
			}
		}
	}
	halve("stacktrace")
	halve("contexts")
	halve("tags")
	halve("links")
	if fits() {
		return result()
	}
	if notes, ok := payload["notes"].([]any); ok {
		for !fits() {
			changed := false
			for _, note := range notes {
				m, ok := note.(map[string]any)
				if !ok {
					continue
				}
				body, _ := m["body"].(string)
				if body == "" {
					continue
				}
				runes := []rune(body)
				m["body"] = string(runes[:len(runes)/2])
				changed = true
			}
			if !changed {
				break
			}
			mark("notes")
		}
	}
	if fits() {
		return result()
	}
	return "", false
}

func mcpValueString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case nil:
		return ""
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

// mcpCapture is a minimal http.ResponseWriter used to collect the
// internal API response for a tool call.
type mcpCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *mcpCapture) Header() http.Header { return c.header }

func (c *mcpCapture) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func (c *mcpCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}
