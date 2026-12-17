package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/traces"
)

func TestPerformanceEndpointsWindow(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Traces", "traces", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	old := now.Add(-120 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	recent := now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	var oldID int64
	for _, row := range []struct {
		eventID, ts string
	}{
		{"old-event", old},
		{"recent-event", recent},
	} {
		res, err := s.DB.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, start_timestamp, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			row.eventID, p.ID, "txn", "trace-"+row.eventID, "root", row.ts, row.ts)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if row.eventID == "old-event" {
			oldID = id
		}
		if _, err := s.DB.Exec(`INSERT INTO spans
			(transaction_id, project_id, trace_id, span_id, op, start_timestamp, timestamp)
			VALUES (?, ?, ?, ?, 'db', ?, ?)`,
			id, p.ID, "trace-"+row.eventID, "span-"+row.eventID, row.ts, row.ts); err != nil {
			t.Fatal(err)
		}
	}

	base := fmt.Sprintf("/api/v1/projects/%d", p.ID)
	for _, path := range []string{"/traces", "/traces?period=all", "/traces?period=90d"} {
		rec := get(t, s, base+path, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
		var page struct {
			Items []struct {
				EventID string `json:"eventId"`
			} `json:"items"`
		}
		jsonUnmarshal(t, rec.Body.Bytes(), &page)
		if len(page.Items) != 1 || page.Items[0].EventID != "recent-event" {
			t.Errorf("%s = %+v", path, page.Items)
		}
	}
	if rec := get(t, s, base+"/traces?period=24h", cookie); rec.Code != http.StatusOK {
		t.Errorf("24h fallback = %d %s", rec.Code, rec.Body.String())
	}

	// Detail reads are not bounded by the list window.
	if rec := get(t, s, fmt.Sprintf("%s/transactions/%d", base, oldID), cookie); rec.Code != http.StatusOK {
		t.Errorf("old transaction by id = %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base+"/spans?trace_id=trace-old-event", cookie); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "span-old-event") {
		t.Errorf("old trace spans = %d %s", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, base+"/spans", cookie); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "span-old-event") || !strings.Contains(rec.Body.String(), "span-recent-event") {
		t.Errorf("windowed spans = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPerformanceFilterEnvironmentKindAndOrder(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Perf", "perf", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ts := now.Add(-time.Hour).Format(time.RFC3339Nano)
	for _, row := range []struct{ id, env, op string }{
		{"web-prod", "production", "http.server"},
		{"web-staging", "staging", "http.server"},
		{"job-prod", "production", "queue.process"},
		{"page-prod", "production", ""},
	} {
		if _, err := s.DB.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, environment, op, start_timestamp, timestamp, duration_ms)
			VALUES (?, ?, 'txn', ?, 'root', ?, ?, ?, ?, 10)`,
			row.id, p.ID, "trace-"+row.id, row.env, row.op, ts, ts); err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}
	bucket := now.Format("2006-01-02")
	for _, row := range []struct {
		hash string
		runs int64
		tot  float64
	}{
		{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1, 10},
		{"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", 5, 50},
	} {
		if _, err := s.DB.Exec(`INSERT INTO query_stats (project_id, hash, bucket, runs, total_ms, slowest_ms) VALUES (?, ?, ?, ?, ?, ?)`,
			p.ID, row.hash, bucket, row.runs, row.tot, row.tot); err != nil {
			t.Fatalf("insert query stat: %v", err)
		}
	}
	base := fmt.Sprintf("/api/v1/projects/%d", p.ID)
	count := func(path string) int64 {
		rec := get(t, s, base+path, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body.String())
		}
		var out struct {
			Count          int64                        `json:"count"`
			SlowestQueries []map[string]any             `json:"slowestQueries"`
			Kind           string                       `json:"kind"`
			Environments   []string                     `json:"environments"`
			Items          []map[string]json.RawMessage `json:"items"`
		}
		jsonUnmarshal(t, rec.Body.Bytes(), &out)
		return out.Count
	}
	if got := count("/performance?period=24h"); got != 4 {
		t.Fatalf("unfiltered count = %d, want 4", got)
	}
	if got := count("/performance?period=24h&environment=production"); got != 3 {
		t.Fatalf("environment count = %d, want 3", got)
	}
	if got := count("/performance?period=24h&environment=production,staging"); got != 4 {
		t.Fatalf("multi-environment count = %d, want 4", got)
	}
	if got := count("/performance?period=24h&kind=web"); got != 2 {
		t.Fatalf("web count = %d, want 2", got)
	}
	if got := count("/performance?period=24h&kind=jobs&environment=production"); got != 1 {
		t.Fatalf("jobs+production count = %d, want 1", got)
	}
	if got := count("/latency?period=24h&kind=web"); got != 2 {
		t.Fatalf("latency web count = %d, want 2", got)
	}
	// Slowest queries ride along on the overview, biggest total first.
	rec := get(t, s, base+"/performance?period=24h", cookie)
	var perf struct {
		SlowestQueries []struct {
			Hash string `json:"hash"`
		} `json:"slowestQueries"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &perf)
	if len(perf.SlowestQueries) != 2 || perf.SlowestQueries[0].Hash[:1] != "b" {
		t.Fatalf("slowestQueries = %+v, want the 50ms shape first", perf.SlowestQueries)
	}
	// Ascending order flips the ranking.
	rec = get(t, s, base+"/queries?period=90d&sort=total&order=asc", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("queries asc = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Order string `json:"order"`
		Items []struct {
			Hash string `json:"hash"`
		} `json:"items"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &list)
	if list.Order != "asc" || len(list.Items) != 2 || list.Items[0].Hash[:1] != "a" {
		t.Fatalf("queries asc = %+v, want the 10ms shape first", list)
	}
}

func TestListEndpointsCapTotals(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	big, err := ps.Create("Big", "big", "big-key", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	small, err := ps.Create("Small", "small", "small-key", "go", 0)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	txns, err := tx.Prepare(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, start_timestamp, timestamp)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := tx.Prepare(`INSERT INTO spans
		(transaction_id, project_id, trace_id, span_id, op, start_timestamp, timestamp)
		VALUES (?, ?, ?, ?, 'db', ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= traces.ListCountCap+1; i++ {
		stamp := now.Add(-time.Duration(i) * time.Minute).UTC().Format(time.RFC3339Nano)
		trace := "trace-A"
		if i == traces.ListCountCap+1 {
			trace = "trace-B"
		}
		projectID := big.ID
		if i == 0 {
			projectID = small.ID // one row for the exact-total case
		}
		res, err := txns.Exec(fmt.Sprintf("e-%d", i), projectID,
			fmt.Sprintf("txn-%d", i), trace, stamp, stamp)
		if err != nil {
			t.Fatal(err)
		}
		if projectID == big.ID {
			id, err := res.LastInsertId()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := spans.Exec(id, projectID, trace, fmt.Sprintf("sp-%d", i), stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
	}
	txns.Close()
	spans.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path      string
		wantCount int64
		wantCap   bool
		wantItems int
	}{
		{fmt.Sprintf("/api/v1/projects/%d/traces?limit=10", big.ID), traces.ListCountCap, true, 10},
		{fmt.Sprintf("/api/v1/projects/%d/spans?limit=10", big.ID), traces.ListCountCap, true, 10},
		{fmt.Sprintf("/api/v1/projects/%d/spans?limit=10&trace_id=trace-B", big.ID), 1, false, 1},
		{fmt.Sprintf("/api/v1/projects/%d/traces?limit=10", small.ID), 1, false, 1},
	} {
		rec := get(t, s, tc.path, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %s", tc.path, rec.Code, rec.Body.String())
		}
		var body struct {
			Items       []json.RawMessage `json:"items"`
			TotalCount  int64             `json:"total_count"`
			TotalCapped bool              `json:"total_capped"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: bad JSON: %v", tc.path, err)
		}
		if body.TotalCount != tc.wantCount || body.TotalCapped != tc.wantCap || len(body.Items) != tc.wantItems {
			t.Errorf("%s: count=%d capped=%v items=%d, want %d/%v/%d",
				tc.path, body.TotalCount, body.TotalCapped, len(body.Items),
				tc.wantCount, tc.wantCap, tc.wantItems)
		}
	}
}

func TestOverviewPeriod90Days(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		query  string
		period string
		days   int
	}{
		{"", "24h", 1},
		// 1d is the performance-periods name for the same 24h window.
		{"?period=1d", "1d", 1},
		{"?period=90d", "90d", 90},
		{"?period=all", "90d", 90},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/1/overview"+tc.query, nil)
		period, since := overviewPeriod(r)
		if period != tc.period {
			t.Errorf("%q: period = %q, want %q", tc.query, period, tc.period)
		}
		want := now.Add(-time.Duration(tc.days) * 24 * time.Hour)
		if d := since.Sub(want); d < -time.Minute || d > time.Minute {
			t.Errorf("%q: since = %v, want ~%v", tc.query, since, want)
		}
	}
}

func TestPerformancePeriod(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		query  string
		period string
		days   int
	}{
		{"", "90d", 90},
		{"?period=1d", "1d", 1},
		{"?period=7d", "7d", 7},
		{"?period=30d", "30d", 30},
		{"?period=90d", "90d", 90},
		// Legacy and unknown values must never widen the window.
		{"?period=all", "90d", 90},
		{"?period=bogus", "90d", 90},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/1/traces"+tc.query, nil)
		period, since := performancePeriod(r)
		if period != tc.period {
			t.Errorf("%q: period = %q, want %q", tc.query, period, tc.period)
		}
		want := now.Add(-time.Duration(tc.days) * 24 * time.Hour)
		if d := since.Sub(want); d < -time.Minute || d > time.Minute {
			t.Errorf("%q: since = %v, want ~%v", tc.query, since, want)
		}
		if since.Before(now.Add(-90*24*time.Hour - time.Minute)) {
			t.Errorf("%q: window wider than 90 days", tc.query)
		}
	}
}

func TestProjectLogsFilterParams(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Logs = logs.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Logs", "logs", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		level, message, trace, env, attrs string
	}{
		{"info", "alpha", "t1", "production", `{"service":"api","status":200}`},
		{"error", "beta", "t2", "staging", `{"service":"web","status":404}`},
		{"warn", "gamma", "t3", "production", `{"service":"api","status":500}`},
	}
	for i, row := range rows {
		ts := time.Unix(int64(1719398400+i), 0).UTC().Format(time.RFC3339Nano)
		if _, err := s.DB.Exec(`INSERT INTO logs
			(project_id, timestamp, level, message, trace_id, environment, attributes_json)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, p.ID, ts, row.level, row.message, row.trace, row.env, row.attrs); err != nil {
			t.Fatal(err)
		}
	}

	check := func(q url.Values, wantStatus, wantCount int) {
		t.Helper()
		rec := get(t, s, fmt.Sprintf("/api/v1/projects/%d/logs?%s", p.ID, q.Encode()), cookie)
		if rec.Code != wantStatus {
			t.Fatalf("%s = %d %s", q.Encode(), rec.Code, rec.Body.String())
		}
		if wantStatus != http.StatusOK {
			return
		}
		var entries []struct {
			Attributes map[string]any `json:"attributes"`
		}
		jsonUnmarshal(t, rec.Body.Bytes(), &entries)
		if len(entries) != wantCount {
			t.Errorf("%s: got %d entries, want %d", q.Encode(), len(entries), wantCount)
		}
		for _, e := range entries {
			if len(e.Attributes) == 0 {
				t.Errorf("%s: attributes missing from response", q.Encode())
			}
		}
	}

	cases := []struct {
		q     url.Values
		count int
	}{
		{url.Values{"level": {"info,error"}}, 2},
		{url.Values{"level": {"info", "warn"}}, 2},
		{url.Values{"environment": {"production,staging"}}, 3},
		{url.Values{"trace": {"t1", "t3"}}, 2},
		{url.Values{"q": {"alpha", "gamma"}}, 2},
		{url.Values{"attributes": {"service:api"}}, 2},
		{url.Values{"attributes": {"status>400"}}, 2},
		{url.Values{"attributes": {"status:[404, 500]"}}, 2},
		{url.Values{"attributes": {"service:api", "status>400"}}, 1},
		{url.Values{"level": {"info,error"}, "attributes": {"service:api"}}, 1},
		{url.Values{"attr": {"service:web"}}, 1},
	}
	for _, tc := range cases {
		check(tc.q, http.StatusOK, tc.count)
	}
	// A malformed expression is a client error, not a server failure.
	check(url.Values{"attributes": {"service>"}}, http.StatusBadRequest, 0)
}

func TestProjectTracesFilterParams(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Traces", "trace-filters", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		eventID, name, traceID, status, env string
		durationMS                          float64
	}{
		{"f-checkout", "GET /checkout", "trace-checkout", "ok", "production", 100},
		{"f-login", "POST /login", "trace-login", "internal_error", "production", 5000},
		{"f-search", "GET /search", "trace-search", "", "staging", 50},
	}
	now := time.Now()
	for i, row := range rows {
		stamp := now.Add(-time.Duration(3-i) * time.Minute).UTC().Format(time.RFC3339Nano)
		if _, err := s.DB.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, status, environment, duration_ms, start_timestamp, timestamp)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.eventID, p.ID, row.name, row.traceID, row.status, row.env, row.durationMS, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	check := func(q url.Values, want []string) {
		t.Helper()
		rec := get(t, s, fmt.Sprintf("/api/v1/projects/%d/traces?%s", p.ID, q.Encode()), cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", q.Encode(), rec.Code, rec.Body.String())
		}
		var body struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		jsonUnmarshal(t, rec.Body.Bytes(), &body)
		got := []string{}
		for _, it := range body.Items {
			got = append(got, it.Name)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) && !(len(got) == 0 && len(want) == 0) {
			t.Errorf("%s: got %v, want %v", q.Encode(), got, want)
		}
	}

	check(url.Values{}, []string{"GET /search", "POST /login", "GET /checkout"})
	check(url.Values{"q": {"login"}}, []string{"POST /login"})
	check(url.Values{"q": {"trace-checkout"}}, []string{"GET /checkout"})
	check(url.Values{"environment": {"production,staging"}}, []string{"GET /search", "POST /login", "GET /checkout"})
	check(url.Values{"environment": {"staging"}}, []string{"GET /search"})
	check(url.Values{"status": {"failed"}}, []string{"POST /login"})
	check(url.Values{"status": {"ok"}}, []string{"GET /checkout"})
	check(url.Values{"min_duration_ms": {"1000"}}, []string{"POST /login"})
	// A malformed duration is ignored, not an error.
	check(url.Values{"min_duration_ms": {"soon"}}, []string{"GET /search", "POST /login", "GET /checkout"})
	check(url.Values{"sort": {"longest"}}, []string{"POST /login", "GET /checkout", "GET /search"})
	check(url.Values{"sort": {"oldest"}}, []string{"GET /checkout", "POST /login", "GET /search"})
}

func TestProjectTraceDetailSummary(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Traces", "trace-summary", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}

	const traceID = "trace-summary"
	now := time.Now()
	stamp := func(min int) string {
		return now.Add(time.Duration(min) * time.Minute).UTC().Format(time.RFC3339Nano)
	}
	res, err := s.DB.Exec(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, span_id, start_timestamp, timestamp)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"summary-event", p.ID, "POST /batch", traceID, "root-span", stamp(0), stamp(30))
	if err != nil {
		t.Fatal(err)
	}
	txnID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	type spanRow struct{ spanID, parentID, op, description string }
	rows := []spanRow{
		{"proc-a", "root-span", "orpc.listUsers", "listUsers"},
		{"proc-b", "root-span", "orpc.listOrders", "listOrders"},
		{"mw-a", "proc-a", "middleware", "loadUsers"},
		{"http-b", "proc-b", "http.client", "GET https://example.invalid/x"},
	}
	addDB := func(parent, description string, n int) {
		for i := 0; i < n; i++ {
			rows = append(rows, spanRow{
				fmt.Sprintf("db-%d", len(rows)),
				parent, "db.query", description,
			})
		}
	}
	const (
		usersQ  = "SELECT * FROM users WHERE id = ?"
		ordersQ = "SELECT * FROM orders WHERE id = ?"
		itemsQ  = "SELECT * FROM items WHERE id = ?"
	)
	addDB("mw-a", usersQ, 4)          // orpc.listUsers, via a middleware hop
	addDB("proc-b", usersQ, 3)        // orpc.listOrders
	addDB("mw-a", itemsQ, 2)          // split 2+2 across procedures
	addDB("proc-b", itemsQ, 2)        //
	addDB("proc-b", ordersQ, 2)       // below the >= 3 threshold everywhere
	addDB("root-span", "SELECT 1", 1) // no orpc ancestor: transaction fallback

	for i, row := range rows {
		if _, err := s.DB.Exec(`INSERT INTO spans
			(transaction_id, project_id, trace_id, span_id, parent_span_id, op, description, start_timestamp, timestamp, duration_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`,
			txnID, p.ID, traceID, row.spanID, row.parentID, row.op, row.description, stamp(i+1), stamp(i+1)); err != nil {
			t.Fatal(err)
		}
	}

	rec := get(t, s, fmt.Sprintf("/api/v1/projects/%d/traces/%s", p.ID, traceID), cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("trace detail = %d %s", rec.Code, rec.Body.String())
	}
	type descCount struct {
		Op          string `json:"op"`
		Description string `json:"description"`
		Count       int    `json:"count"`
		ByProcedure []struct {
			Procedure string `json:"procedure"`
			Count     int    `json:"count"`
		} `json:"byProcedure"`
	}
	type body struct {
		Spans []struct {
			SpanID       string `json:"spanId"`
			ParentSpanID string `json:"parentSpanId"`
		} `json:"spans"`
		Summary struct {
			SpanCount int `json:"spanCount"`
			ByOp      []struct {
				Op    string `json:"op"`
				Count int    `json:"count"`
			} `json:"byOp"`
			DBByDescription []descCount `json:"dbByDescription"`
			Repeated        []descCount `json:"repeated"`
			ByProcedure     []struct {
				Procedure       string      `json:"procedure"`
				SpanCount       int         `json:"spanCount"`
				DBCount         int         `json:"dbCount"`
				DBByDescription []descCount `json:"dbByDescription"`
				Repeated        []descCount `json:"repeated"`
			} `json:"byProcedure"`
		} `json:"summary"`
	}
	var got body
	jsonUnmarshal(t, rec.Body.Bytes(), &got)

	// The raw spans array is unchanged and still carries the camelCase ids.
	if len(got.Spans) != len(rows) || got.Summary.SpanCount != len(rows) {
		t.Fatalf("spans = %d, summary.spanCount = %d, want %d", len(got.Spans), got.Summary.SpanCount, len(rows))
	}
	foundParent := false
	for _, sp := range got.Spans {
		if sp.SpanID == "mw-a" && sp.ParentSpanID == "proc-a" {
			foundParent = true
		}
	}
	if !foundParent {
		t.Fatalf("spans missing spanId/parentSpanId link for mw-a: %+v", got.Spans)
	}

	// Overall op counts across all spans.
	byOp := map[string]int{}
	for _, o := range got.Summary.ByOp {
		byOp[o.Op] = o.Count
	}
	wantByOp := map[string]int{"db.query": 14, "orpc.listUsers": 1, "orpc.listOrders": 1, "middleware": 1, "http.client": 1}
	if len(byOp) != len(wantByOp) {
		t.Fatalf("byOp = %v, want %v", byOp, wantByOp)
	}
	for op, count := range wantByOp {
		if byOp[op] != count {
			t.Errorf("byOp[%q] = %d, want %d (all: %v)", op, byOp[op], count, byOp)
		}
	}

	// DB counts by exact (op, description), split by procedure.
	descByText := map[string]descCount{}
	for _, d := range got.Summary.DBByDescription {
		if d.Op != "db.query" {
			t.Errorf("dbByDescription op = %q, want db.query", d.Op)
		}
		descByText[d.Description] = d
	}
	wantDesc := map[string]int{usersQ: 7, itemsQ: 4, ordersQ: 2, "SELECT 1": 1}
	if len(descByText) != len(wantDesc) {
		t.Fatalf("dbByDescription = %v, want counts %v", got.Summary.DBByDescription, wantDesc)
	}
	for desc, count := range wantDesc {
		if descByText[desc].Count != count {
			t.Errorf("dbByDescription[%q] = %d, want %d", desc, descByText[desc].Count, count)
		}
	}
	usersSplit := map[string]int{}
	for _, p := range descByText[usersQ].ByProcedure {
		usersSplit[p.Procedure] = p.Count
	}
	if usersSplit["orpc.listUsers"] != 4 || usersSplit["orpc.listOrders"] != 3 {
		t.Errorf("users byProcedure = %v, want listUsers:4 listOrders:3", usersSplit)
	}

	// Trace-wide repeated subset: count >= 3 (users 7, items 4; not orders).
	if len(got.Summary.Repeated) != 2 {
		t.Fatalf("repeated = %+v, want users and items only", got.Summary.Repeated)
	}
	repeatedTotals := map[string]int{}
	for _, r := range got.Summary.Repeated {
		if r.Count < 3 {
			t.Errorf("repeated entry %+v below threshold 3", r)
		}
		repeatedTotals[r.Description] = r.Count
	}
	if repeatedTotals[usersQ] != 7 || repeatedTotals[itemsQ] != 4 {
		t.Errorf("repeated totals = %v, want users:7 items:4", repeatedTotals)
	}

	// Per-procedure grouping: repeated is judged within each procedure, so
	// items (2+2) repeats trace-wide but under neither procedure, while
	// users repeats under both (4 and 3). The orphan DB span falls back to
	// the transaction name.
	procByName := map[string]struct {
		spanCount, dbCount int
		desc, repeated     map[string]int
	}{}
	for _, pr := range got.Summary.ByProcedure {
		entry := struct {
			spanCount, dbCount int
			desc, repeated     map[string]int
		}{spanCount: pr.SpanCount, dbCount: pr.DBCount, desc: map[string]int{}, repeated: map[string]int{}}
		for _, d := range pr.DBByDescription {
			entry.desc[d.Description] = d.Count
		}
		for _, r := range pr.Repeated {
			entry.repeated[r.Description] = r.Count
		}
		procByName[pr.Procedure] = entry
	}
	procA, ok := procByName["orpc.listUsers"]
	if !ok {
		t.Fatalf("byProcedure missing orpc.listUsers: %v", procByName)
	}
	if procA.dbCount != 6 || procA.desc[usersQ] != 4 || procA.desc[itemsQ] != 2 {
		t.Errorf("orpc.listUsers = %+v, want dbCount 6, users 4, items 2", procA)
	}
	if len(procA.repeated) != 1 || procA.repeated[usersQ] != 4 {
		t.Errorf("orpc.listUsers repeated = %v, want users:4 only", procA.repeated)
	}
	procB, ok := procByName["orpc.listOrders"]
	if !ok {
		t.Fatalf("byProcedure missing orpc.listOrders: %v", procByName)
	}
	if procB.dbCount != 7 || procB.desc[usersQ] != 3 || procB.desc[ordersQ] != 2 || procB.desc[itemsQ] != 2 {
		t.Errorf("orpc.listOrders = %+v, want dbCount 7, users 3, orders 2, items 2", procB)
	}
	if len(procB.repeated) != 1 || procB.repeated[usersQ] != 3 {
		t.Errorf("orpc.listOrders repeated = %v, want users:3 only (items 2+2 must not qualify per-procedure)", procB.repeated)
	}
	if fallback, ok := procByName["POST /batch"]; !ok || fallback.dbCount != 1 || fallback.desc["SELECT 1"] != 1 {
		t.Errorf("transaction fallback procedure = %+v (present %v), want POST /batch with SELECT 1:1", procByName["POST /batch"], ok)
	}
}
