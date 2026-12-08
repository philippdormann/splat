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
