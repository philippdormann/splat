package traces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

func rawTime(t time.Time) json.RawMessage {
	return json.RawMessage(strconv.FormatFloat(float64(t.UnixNano())/1e9, 'f', 6, 64))
}

func queryTestStore(t *testing.T) (*Store, *database.DB) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "queries.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	return NewStore(db), db
}

func queryTestTxn(eventID, endpoint string, start time.Time, durationMS float64, spans []sentryprotocol.Span) *sentryprotocol.Transaction {
	return &sentryprotocol.Transaction{
		EventID:        eventID,
		Name:           endpoint,
		StartTimestamp: rawTime(start),
		Timestamp:      rawTime(start.Add(time.Duration(durationMS * float64(time.Millisecond)))),
		Contexts:       json.RawMessage(fmt.Sprintf(`{"trace":{"trace_id":"trace-%s","span_id":"root"}}`, eventID)),
		Spans:          spans,
	}
}

func near(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 0.01
}

func dbSpan(id, sql string, start time.Time, durationMS float64) sentryprotocol.Span {
	return sentryprotocol.Span{
		SpanID: id, Op: "db", Description: sql,
		StartTimestamp: rawTime(start),
		Timestamp:      rawTime(start.Add(time.Duration(durationMS * float64(time.Millisecond)))),
	}
}

func TestQueriesGroupByShapeAndRank(t *testing.T) {
	store, _ := queryTestStore(t)
	now := time.Now()
	sqlUsers := "SELECT * FROM users WHERE id = 42"
	sqlOrders := "SELECT * FROM orders WHERE id = 7"
	sqlPing := "SELECT 1"
	for _, tc := range []struct {
		event, endpoint, sql string
		start                time.Time
		duration             float64
	}{
		{"a1", "GET /a", sqlUsers, now.Add(-time.Hour), 100},
		{"a2", "GET /b", "select * from users where id = 99", now.Add(-50 * time.Minute), 300},
		{"b1", "GET /a", sqlOrders, now.Add(-40 * time.Minute), 50},
		{"p1", "GET /a", sqlPing, now.Add(-30 * time.Minute), 10},
		{"p2", "GET /a", sqlPing, now.Add(-29 * time.Minute), 10},
		{"p3", "GET /a", sqlPing, now.Add(-28 * time.Minute), 10},
		{"p4", "GET /a", sqlPing, now.Add(-27 * time.Minute), 10},
		{"p5", "GET /a", sqlPing, now.Add(-26 * time.Minute), 10},
	} {
		txn := queryTestTxn(tc.event, tc.endpoint, tc.start, tc.duration+20,
			[]sentryprotocol.Span{dbSpan("s-"+tc.event, tc.sql, tc.start, tc.duration)})
		if err := store.Insert(1, "production", txn); err != nil {
			t.Fatal(err)
		}
	}

	since := now.Add(-7 * 24 * time.Hour)
	rows, count, err := store.Queries(1, since, "runs", "desc", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if count.Total != 3 || count.Capped {
		t.Fatalf("count = %+v, want 3 exact", count)
	}
	if len(rows) != 3 || rows[0].Runs != 5 {
		t.Fatalf("rank by runs = %+v, want ping first", rows)
	}
	var users QueryStat
	for _, q := range rows {
		if q.Runs == 2 {
			users = q
		}
	}
	if !near(users.TotalMS, 400) || !near(users.AvgMS, 200) || !near(users.SlowestMS, 300) {
		t.Fatalf("users = %+v, want 400/200/300", users)
	}
	if users.Shape != "select*from users where id=?" {
		t.Fatalf("shape = %q", users.Shape)
	}
	if users.LastSeen == "" {
		t.Fatal("lastSeen missing")
	}

	totalRows, _, err := store.Queries(1, since, "total", "desc", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if totalRows[0].Hash != users.Hash {
		t.Fatalf("rank by total = %+v, want users first", totalRows)
	}

	detail, err := store.QueryDetail(1, users.Hash, since)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Runs != 2 || !near(detail.TotalMS, 400) || !near(detail.AvgMS, 200) || !near(detail.SlowestMS, 300) {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Endpoints) != 2 || detail.Endpoints[0].Endpoint != "GET /b" {
		t.Fatalf("endpoints = %+v, want GET /b first by total", detail.Endpoints)
	}
	if len(detail.SlowestCalls) != 2 || !near(detail.SlowestCalls[0].DurationMS, 300) {
		t.Fatalf("slowest calls = %+v", detail.SlowestCalls)
	}
	trendRuns := int64(0)
	for _, p := range detail.Trend {
		trendRuns += p.Runs
	}
	if len(detail.Trend) == 0 || trendRuns != 2 {
		t.Fatalf("trend = %+v, want 2 runs across days", detail.Trend)
	}
	if _, err := store.QueryDetail(1, "bogus", since); !errors.Is(err, ErrQueryNotFound) {
		t.Fatalf("invalid hash error = %v", err)
	}
	if _, err := store.QueryDetail(1, "0123456789abcdef0123456789abcdef", since); !errors.Is(err, ErrQueryNotFound) {
		t.Fatalf("unknown hash error = %v", err)
	}

	// Rollup buckets are daily, and a future window has no buckets at all.
	empty, _, err := store.Queries(1, now.Add(24*time.Hour), "total", "desc", 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("future window queries = %+v, want none", empty)
	}
}

func TestBackfillQueryHashesIsIdempotent(t *testing.T) {
	store, db := queryTestStore(t)
	now := time.Now()
	ts := rawTime(now.Add(-time.Hour))
	legacy := queryTestTxn("legacy", "GET /legacy", now.Add(-time.Hour), 100,
		[]sentryprotocol.Span{{
			SpanID: "s-legacy", Op: "db", Description: "SELECT * FROM legacy WHERE id = 5",
			StartTimestamp: ts, Timestamp: rawTime(now.Add(-time.Hour).Add(100 * time.Millisecond)),
		}})
	if err := store.Insert(1, "production", legacy); err != nil {
		t.Fatal(err)
	}
	// Mimic a span stored before the query_hash migration backfilled it.
	if _, err := db.Exec(`UPDATE spans SET query_hash = '' WHERE span_id = 's-legacy'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM query_stats; DELETE FROM query_endpoints; DELETE FROM query_shapes;`); err != nil {
		t.Fatal(err)
	}

	n, err := store.BackfillQueryHashes(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v; want 1", n, err)
	}
	n, err = store.BackfillQueryHashes(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("second backfill = %d, %v; want 0", n, err)
	}
	rows, _, err := store.Queries(1, now.Add(-7*24*time.Hour), "total", "desc", 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Runs != 1 {
		t.Fatalf("backfilled queries = %+v, %v", rows, err)
	}

	// Retention drops rollup buckets together with the spans they summarize.
	if _, err := store.SweepBefore(1, now.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, _, err = store.Queries(1, now.Add(-7*24*time.Hour), "total", "desc", 10, 0)
	if err != nil || len(rows) != 0 {
		t.Fatalf("queries after sweep = %+v, %v", rows, err)
	}
}

func TestEndpointTimesCountOverlapsOnce(t *testing.T) {
	store, _ := queryTestStore(t)
	now := time.Now()
	start := now.Add(-time.Hour)
	spans := []sentryprotocol.Span{
		dbSpan("db-1", "SELECT 1", start, 400),
		{
			SpanID: "http-1", Op: "http.client", Description: "https://example.com/api",
			StartTimestamp: rawTime(start.Add(200 * time.Millisecond)),
			Timestamp:      rawTime(start.Add(500 * time.Millisecond)),
		},
		{
			SpanID: "cache-1", Op: "cache", Description: "get",
			StartTimestamp: rawTime(start.Add(600 * time.Millisecond)),
			Timestamp:      rawTime(start.Add(700 * time.Millisecond)),
		},
	}
	if err := store.Insert(1, "production", queryTestTxn("overlap", "GET /overlap", start, 1000, spans)); err != nil {
		t.Fatal(err)
	}
	rows, sampled, err := store.EndpointTimes(1, now.Add(-7*24*time.Hour), 10, TxnFilter{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if sampled || len(rows) != 1 {
		t.Fatalf("rows = %+v sampled = %v", rows, sampled)
	}
	e := rows[0]
	if e.Name != "GET /overlap" || e.Count != 1 {
		t.Fatalf("endpoint = %+v", e)
	}
	if !near(e.DBMS, 400) || !near(e.HTTPMS, 100) || !near(e.AppMS, 500) {
		t.Fatalf("breakdown = db %v http %v app %v, want 400/100/500", e.DBMS, e.HTTPMS, e.AppMS)
	}
	if !near(e.DBMS+e.HTTPMS+e.AppMS, e.TotalMS) {
		t.Fatalf("parts do not add up: %v + %v + %v != %v", e.DBMS, e.HTTPMS, e.AppMS, e.TotalMS)
	}
}

func TestEndpointTimesSampledOnLargeHistory(t *testing.T) {
	store, _ := queryTestStore(t)
	now := time.Now()
	for i := 0; i < EndpointTimeMaxTxns+1; i++ {
		start := now.Add(-time.Duration(i) * time.Second)
		if err := store.Insert(1, "production", queryTestTxn(fmt.Sprintf("bulk-%d", i), "GET /bulk", start, 10, nil)); err != nil {
			t.Fatal(err)
		}
	}
	_, sampled, err := store.EndpointTimes(1, now.Add(-7*24*time.Hour), 10, TxnFilter{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !sampled {
		t.Fatal("sampled flag should mark a truncated transaction set")
	}
}
