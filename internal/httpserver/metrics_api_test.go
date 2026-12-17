package httpserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/teams"
	"github.com/philippdormann/splat/internal/tracemetrics"
)

const metricsTraceID = "5b8efff798038103d269b633813fc60c"

func metricsTestServer(t *testing.T) (*Server, *auth.Store, *teams.Store, *projects.Store) {
	t.Helper()
	s, a, teams, ps := fullTestServer(t)
	s.TraceMetrics = tracmetrics.NewStore(s.DB)
	s.Logs = logs.NewStore(s.DB)
	return s, a, teams, ps
}

func insertMetricSample(t *testing.T, s *Server, projectID int64, name, typ string, value float64, ts time.Time, attrs string) tracmetrics.Sample {
	t.Helper()
	var rawAttrs json.RawMessage
	if attrs != "" {
		rawAttrs = json.RawMessage(attrs)
	}
	batch := &sentryprotocol.TraceMetricBatch{Items: []sentryprotocol.TraceMetric{{
		Timestamp:  json.RawMessage(`"` + ts.Format(time.RFC3339Nano) + `"`),
		TraceID:    metricsTraceID,
		Name:       name,
		Type:       typ,
		Value:      &value,
		Attributes: rawAttrs,
	}}}
	if _, dropped, err := s.TraceMetrics.InsertBatch(projectID, "production", batch, ""); err != nil || dropped != 0 {
		t.Fatalf("insert sample: stored err=%v dropped=%d", err, dropped)
	}
	items, err := s.TraceMetrics.SamplesByTrace(projectID, metricsTraceID, 50)
	if err != nil || len(items) == 0 {
		t.Fatalf("read back sample: %v %v", items, err)
	}
	return items[len(items)-1]
}

func TestMetricsAPIReadsAndScoping(t *testing.T) {
	s, a, _, ps := metricsTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	member, err := a.CreateUser("member", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	memberCookie := sessionCookie(t, a, member.ID)
	p, err := ps.Create("Metrics", "metrics", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	insertMetricSample(t, s, p.ID, "checkout.duration", "distribution", 245.7, now.Add(-time.Minute), `{"carrier":"dhl"}`)

	base := "/api/v1/projects/" + strconv.FormatInt(p.ID, 10)
	// Admin reads everything.
	for _, path := range []string{
		base + "/metrics?period=24h",
		base + "/metrics/overview?period=24h",
		base + "/metrics/timeseries?name=checkout.duration&type=distribution&aggregate=p95",
		base + "/metrics/aggregates?name=checkout.duration&type=distribution&aggregate=p95,p50",
		base + "/metrics/samples?name=checkout.duration&type=distribution",
		base + "/metrics/attributes?name=checkout.duration&type=distribution",
	} {
		rec := get(t, s, path, adminCookie)
		if rec.Code != http.StatusOK {
			t.Errorf("admin %s = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	// Ungranted member: 404 everywhere (no existence leak).
	for _, path := range []string{base + "/metrics", base + "/metrics/timeseries?name=checkout.duration&type=distribution&aggregate=p95"} {
		if rec := get(t, s, path, memberCookie); rec.Code != http.StatusNotFound {
			t.Errorf("ungranted %s = %d, want 404", path, rec.Code)
		}
	}
	// Granted member: reads work.
	if err := s.Teams.AddProjectMember(p.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if rec := get(t, s, base+"/metrics", memberCookie); rec.Code != http.StatusOK {
		t.Errorf("granted member metrics = %d: %s", rec.Code, rec.Body.String())
	}
	// Bad aggregate and malformed attribute filter are 400s.
	if rec := get(t, s, base+"/metrics/timeseries?name=checkout.duration&type=distribution&aggregate=bogus", adminCookie); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus aggregate = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base+"/metrics/aggregates?name=checkout.duration&type=distribution&aggregate=sum&attributes=carrier", adminCookie); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed attributes = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base+"/metrics/timeseries?type=distribution&aggregate=p95", adminCookie); rec.Code != http.StatusBadRequest {
		t.Errorf("missing name = %d, want 400", rec.Code)
	}
}

func TestMetricsAPISampleDrillDown(t *testing.T) {
	s, a, _, ps := metricsTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Metrics", "metrics", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	smp := insertMetricSample(t, s, p.ID, "checkout.duration", "distribution", 100, now.Add(-time.Minute), `{"carrier":"dhl"}`)
	// A log and an error event in the same trace.
	if err := s.Logs.InsertBatch(p.ID, "production", &sentryprotocol.LogBatch{Items: []sentryprotocol.LogRecord{{
		Timestamp: json.RawMessage(`"` + now.Add(-time.Minute).Format(time.RFC3339Nano) + `"`),
		TraceID:   metricsTraceID, SeverityText: "info", Body: "checkout started",
	}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO issues (project_id, fingerprint, title, exception_type, level, status, event_count, first_seen, last_seen, environment)
		VALUES (?, 'fp1', 'Boom', 'BoomError', 'error', 'unresolved', 1, ?, ?, 'production')`,
		p.ID, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	var issueID int64
	if err := s.DB.QueryRow(`SELECT id FROM issues WHERE fingerprint = 'fp1'`).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO events (event_id, issue_id, project_id, environment, timestamp, message, trace_id)
		VALUES ('evt-trace-1', ?, ?, 'production', ?, 'Boom happened', ?)`,
		issueID, p.ID, now.Format(time.RFC3339Nano), metricsTraceID); err != nil {
		t.Fatal(err)
	}

	rec := get(t, s, "/api/v1/projects/"+strconv.FormatInt(p.ID, 10)+"/metrics/samples/"+strconv.FormatInt(smp.ID, 10), cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("drill-down = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Sample struct {
			Name string `json:"name"`
		} `json:"sample"`
		Trace struct {
			ErrorCount  int64 `json:"errorCount"`
			LogCount    int   `json:"logCount"`
			MetricCount int64 `json:"metricCount"`
			Errors      []struct {
				EventID string `json:"eventId"`
				Level   string `json:"level"`
			} `json:"errors"`
			Logs []struct {
				Message string `json:"message"`
			} `json:"logs"`
			Metrics []struct {
				Name string `json:"name"`
			} `json:"metrics"`
		} `json:"trace"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &out)
	if out.Sample.Name != "checkout.duration" {
		t.Fatalf("sample = %+v", out.Sample)
	}
	if out.Trace.ErrorCount != 1 || len(out.Trace.Errors) != 1 || out.Trace.Errors[0].EventID != "evt-trace-1" {
		t.Errorf("trace errors = %+v count=%d", out.Trace.Errors, out.Trace.ErrorCount)
	}
	if out.Trace.LogCount < 1 || len(out.Trace.Logs) == 0 || out.Trace.Logs[0].Message != "checkout started" {
		t.Errorf("trace logs = %+v count=%d", out.Trace.Logs, out.Trace.LogCount)
	}
	if out.Trace.MetricCount != 1 {
		t.Errorf("trace metricCount = %d, want 1", out.Trace.MetricCount)
	}
	if rec := get(t, s, "/api/v1/projects/"+strconv.FormatInt(p.ID, 10)+"/metrics/samples/99999", cookie); rec.Code != http.StatusNotFound {
		t.Errorf("missing sample = %d, want 404", rec.Code)
	}
}

func TestMetricsMCPTools(t *testing.T) {
	s := mcpTestServer(t)
	s.TraceMetrics = tracmetrics.NewStore(s.DB)
	a := s.Auth
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/mcp", adminCookie, `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable mcp = %d %s", rec.Code, rec.Body.String())
	}
	p, err := s.Projects.Create("Metrics", "metrics", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	insertMetricSample(t, s, p.ID, "checkout.duration", "distribution", 245.7, time.Now().UTC().Add(-time.Minute), `{"carrier":"dhl"}`)

	conn := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", adminCookie, `{"name":"Claude","scopes":["read"]}`)
	var connection struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(conn.Body.Bytes(), &connection); err != nil || connection.Token == "" {
		t.Fatalf("connection = %d %v %s", conn.Code, err, conn.Body.String())
	}
	pid := strconv.FormatInt(p.ID, 10)
	for _, call := range []struct{ name, args, want string }{
		{"list_project_metrics", `{"id":` + pid + `}`, "checkout.duration"},
		{"get_metrics_overview", `{"id":` + pid + `}`, `samples`},
		{"get_metric_timeseries", `{"id":` + pid + `,"name":"checkout.duration","type":"distribution","aggregate":"p95"}`, "p95"},
		{"get_metric_aggregates", `{"id":` + pid + `,"name":"checkout.duration","type":"distribution","aggregate":"p95"}`, "p95"},
		{"list_metric_samples", `{"id":` + pid + `,"name":"checkout.duration","type":"distribution"}`, "245.7"},
	} {
		body := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"` + call.name + `","arguments":` + call.args + `}}`
		rec := mcpRPC(t, s, connection.Token, body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), call.want) || strings.Contains(rec.Body.String(), `"isError":true`) {
			t.Errorf("%s = %d %s, want text containing %q", call.name, rec.Code, rec.Body.String(), call.want)
		}
	}
	// tools/list advertises the metric tools.
	rec := mcpRPC(t, s, connection.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	for _, name := range []string{"list_project_metrics", "get_metric_timeseries", "list_metric_samples", "get_metric_sample"} {
		if !strings.Contains(rec.Body.String(), `"`+name+`"`) {
			t.Errorf("tools/list missing %s", name)
		}
	}

	// A member-owned read connection without a project grant gets the
	// same 404-as-error the REST API returns.
	member, err := a.CreateUser("member", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	memberCookie := sessionCookie(t, a, member.ID)
	mconn := postJSON(t, s, http.MethodPost, "/api/v1/mcp/connections", memberCookie, `{"name":"MemberBot","scopes":["read"]}`)
	var mtoken struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(mconn.Body.Bytes(), &mtoken); err != nil || mtoken.Token == "" {
		t.Fatalf("member connection = %d %s", mconn.Code, mconn.Body.String())
	}
	body := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_project_metrics","arguments":{"id":` + pid + `}}}`
	rec = mcpRPC(t, s, mtoken.Token, body)
	if !strings.Contains(rec.Body.String(), "not found") {
		t.Errorf("ungranted member MCP metrics = %s, want not found error", rec.Body.String())
	}
}

func TestMetricMonitorsAPIAdminOnly(t *testing.T) {
	s, a, _, ps := metricsTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	member, err := a.CreateUser("member", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	memberCookie := sessionCookie(t, a, member.ID)
	viewer, err := a.CreateUser("viewer", "password123", auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	viewerCookie := sessionCookie(t, a, viewer.ID)
	p, err := ps.Create("Metrics", "metrics", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Teams.AddProjectMember(p.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Teams.AddProjectMember(p.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}

	base := "/api/v1/projects/" + strconv.FormatInt(p.ID, 10) + "/metric-monitors"
	valid := `{"name":"slow checkout","metricName":"checkout.duration","metricType":"distribution","aggregate":"p95","windowMinutes":15,"comparison":"above","threshold":1500}`

	// Members and viewers may read but not create monitors.
	if rec := postJSON(t, s, "POST", base, memberCookie, valid); rec.Code != http.StatusForbidden {
		t.Errorf("member create = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if rec := postJSON(t, s, "POST", base, viewerCookie, valid); rec.Code != http.StatusForbidden {
		t.Errorf("viewer create = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base, memberCookie); rec.Code != http.StatusOK {
		t.Errorf("member list = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base, viewerCookie); rec.Code != http.StatusOK {
		t.Errorf("viewer list = %d (%s)", rec.Code, rec.Body.String())
	}
	// Admin creates; invalid input is a 400 with the reason.
	bad := `{"name":"x","metricName":"orders.created","metricType":"counter","aggregate":"p95","windowMinutes":15,"comparison":"above","threshold":3}`
	if rec := postJSON(t, s, "POST", base, adminCookie, bad); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "p95") {
		t.Errorf("admin bad create = %d %s, want 400 naming p95", rec.Code, rec.Body.String())
	}
	rec := postJSON(t, s, "POST", base, adminCookie, valid)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create = %d: %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &created)
	if created.ID == 0 || created.Name != "slow checkout" {
		t.Fatalf("created = %+v", created)
	}
	// Update + delete as admin; member update stays forbidden.
	rec = postJSON(t, s, "PUT", base+"/"+strconv.FormatInt(created.ID, 10), memberCookie, valid)
	if rec.Code != http.StatusForbidden {
		t.Errorf("member update = %d, want 403", rec.Code)
	}
	rec = postJSON(t, s, "PUT", base+"/"+strconv.FormatInt(created.ID, 10), adminCookie, strings.Replace(valid, "1500", "900", 1))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"threshold":900`) {
		t.Errorf("admin update = %d %s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, s, "DELETE", base+"/"+strconv.FormatInt(created.ID, 10), adminCookie, "")
	if rec.Code != http.StatusOK {
		t.Errorf("admin delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base+"/"+strconv.FormatInt(created.ID, 10), adminCookie); rec.Code != http.StatusNotFound {
		t.Errorf("deleted monitor get = %d, want 404", rec.Code)
	}
}
