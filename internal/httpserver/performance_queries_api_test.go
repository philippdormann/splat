package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/traces"
)

func apiRawTime(t time.Time) json.RawMessage {
	return json.RawMessage(strconv.FormatFloat(float64(t.UnixNano())/1e9, 'f', 6, 64))
}

func apiInsertTrace(t *testing.T, s *Server, event, endpoint, sql string, start time.Time, duration float64) {
	t.Helper()
	txn := &sentryprotocol.Transaction{
		EventID:        event,
		Name:           endpoint,
		StartTimestamp: apiRawTime(start),
		Timestamp:      apiRawTime(start.Add(time.Duration(duration * float64(time.Millisecond)))),
		Contexts:       json.RawMessage(fmt.Sprintf(`{"trace":{"trace_id":"trace-%s","span_id":"root"}}`, event)),
		Spans: []sentryprotocol.Span{{
			SpanID: "span-" + event, Op: "db", Description: sql,
			StartTimestamp: apiRawTime(start),
			Timestamp:      apiRawTime(start.Add(time.Duration(duration * float64(time.Millisecond)))),
		}},
	}
	if err := s.Traces.Insert(1, "production", txn); err != nil {
		t.Fatal(err)
	}
}

func TestPerformanceQueriesAndEndpointsAPIs(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	s.Traces = traces.NewStore(s.DB)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	if _, err := ps.Create("Traces", "traces", "production", "go", 0); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	apiInsertTrace(t, s, "cur-a", "GET /a", "SELECT * FROM users WHERE id = 1", now.Add(-time.Hour), 100)
	apiInsertTrace(t, s, "cur-b", "GET /b", "select * from users where id = 2", now.Add(-50*time.Minute), 300)
	apiInsertTrace(t, s, "cur-c", "GET /a", "SELECT * FROM orders WHERE id = 3", now.Add(-2*time.Hour), 50)
	apiInsertTrace(t, s, "prev", "GET /a", "SELECT * FROM orders WHERE id = 4", now.Add(-8*24*time.Hour), 80)

	base := fmt.Sprintf("/api/v1/projects/%d", 1)

	// The overview compares equal-length windows.
	rec := get(t, s, base+"/performance?period=7d", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("performance = %d %s", rec.Code, rec.Body.String())
	}
	var perf struct {
		Count    int64 `json:"count"`
		Previous struct {
			Count int64 `json:"count"`
		} `json:"previous"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &perf)
	if perf.Count != 3 || perf.Previous.Count != 1 {
		t.Fatalf("performance windows = current %d, previous %d", perf.Count, perf.Previous.Count)
	}

	rec = get(t, s, base+"/queries?period=7d&sort=total", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("queries = %d %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Items []struct {
			Hash  string `json:"hash"`
			Shape string `json:"shape"`
			Runs  int64  `json:"runs"`
		} `json:"items"`
		Sort string `json:"sort"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &list)
	if len(list.Items) != 2 || list.Sort != "total" {
		t.Fatalf("query list = %+v", list)
	}
	users := list.Items[0]
	if users.Runs != 2 || users.Shape != "select*from users where id=?" {
		t.Fatalf("grouped query = %+v", users)
	}

	rec = get(t, s, base+"/queries/"+users.Hash+"?period=7d", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("query detail = %d %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		Runs      int64 `json:"runs"`
		Endpoints []struct {
			Endpoint string `json:"endpoint"`
		} `json:"endpoints"`
		SlowestCalls []struct {
			TraceID string `json:"traceId"`
		} `json:"slowestCalls"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &detail)
	if detail.Runs != 2 || len(detail.Endpoints) != 2 || len(detail.SlowestCalls) != 2 {
		t.Fatalf("detail = %+v", detail)
	}
	if rec := get(t, s, base+"/queries/not-a-hash?period=7d", cookie); rec.Code != http.StatusNotFound {
		t.Fatalf("invalid hash = %d %s", rec.Code, rec.Body.String())
	}

	rec = get(t, s, base+"/endpoints?period=7d", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("endpoints = %d %s", rec.Code, rec.Body.String())
	}
	var breakdown struct {
		Items []struct {
			Name    string  `json:"name"`
			AvgMS   float64 `json:"avgMs"`
			AvgDBMS float64 `json:"avgDbMs"`
		} `json:"items"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &breakdown)
	if len(breakdown.Items) != 2 || breakdown.Items[0].AvgDBMS <= 0 {
		t.Fatalf("endpoint breakdown = %+v", breakdown)
	}

	// A signed-in user without a project grant still sees nothing.
	member, err := a.CreateUser("member", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	memberCookie := sessionCookie(t, a, member.ID)
	for _, path := range []string{"/queries?period=7d", "/endpoints?period=7d", "/performance?period=7d"} {
		if rec := get(t, s, base+path, memberCookie); rec.Code != http.StatusNotFound {
			t.Errorf("ungranted %s = %d, want 404", path, rec.Code)
		}
	}
}
