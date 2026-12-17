package traces

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

const txnPayload = `{
	"event_id": "abc123", "transaction": "GET /api/users",
	"release": "1.2.3", "environment": "production",
	"start_timestamp": 1719398400.0, "timestamp": 1719398400.25,
	"contexts": {"trace": {"trace_id": "t1", "span_id": "s1", "op": "http.server", "status": "ok"}},
	"spans": [
		{"trace_id": "t1", "span_id": "s2", "parent_span_id": "s1", "op": "db", "description": "SELECT users",
			"status": "ok", "start_timestamp": 1719398400.01, "timestamp": 1719398400.05},
		{"span_id": "s3", "parent_span_id": "s1", "op": "cache",
			"start_timestamp": 1719398400.1, "timestamp": 1719398400.2}
	]
}`

func TestInsertRecentAndTrace(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	txn, err := sentryprotocol.ParseTransaction([]byte(txnPayload))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatal(err)
	}
	// Duplicate delivery (same event_id) is a no-op, not an error.
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatalf("duplicate insert: %v", err)
	}

	recent, err := s.Recent(1, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("recent = %v, %v", recent, err)
	}
	if recent[0].Name != "GET /api/users" || recent[0].TraceID != "t1" || recent[0].SpanCount != 2 {
		t.Fatalf("recent = %+v", recent[0])
	}
	if d := recent[0].DurationMS; d < 249.9 || d > 250.1 {
		t.Fatalf("duration = %v", d)
	}

	txns, spans, err := s.Trace(1, "t1")
	if err != nil || len(txns) != 1 || len(spans) != 2 {
		t.Fatalf("trace = %d/%d, %v", len(txns), len(spans), err)
	}
	// Span without its own trace_id inherits the transaction's.
	if spans[1].TraceID != "t1" || spans[1].Op != "cache" {
		t.Fatalf("span = %+v", spans[1])
	}

	// Other projects and unknown traces read empty.
	if txns, spans, err := s.Trace(2, "t1"); err != nil || len(txns) != 0 || len(spans) != 0 {
		t.Fatalf("cross-project trace = %d/%d, %v", len(txns), len(spans), err)
	}
	if txns, spans, err := s.Trace(1, "nope"); err != nil || len(txns) != 0 || len(spans) != 0 {
		t.Fatalf("unknown trace = %d/%d, %v", len(txns), len(spans), err)
	}
}

func TestTransactionObserverRunsOncePerStoredTransaction(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	calls := 0
	s.SetObserver(func(projectID int64, defaultEnv string, txn *sentryprotocol.Transaction) {
		calls++
		if projectID != 1 || defaultEnv != "production" || txn.Name != "GET /api/users" {
			t.Errorf("observer got %d/%q/%q", projectID, defaultEnv, txn.Name)
		}
	})
	txn, err := sentryprotocol.ParseTransaction([]byte(txnPayload))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatalf("duplicate insert: %v", err)
	}
	if calls != 1 {
		t.Fatalf("observer calls = %d, want 1", calls)
	}
}

func TestSpanDescriptionDedupe(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "dedupe.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	// A repeated SQL description, a short one, and a one-off long URL.
	sql := "SELECT id, name, email FROM users WHERE organization_id = 42 AND active = true ORDER BY created_at DESC LIMIT 100"
	oneOff := "https://example.com/api/orders/9f8e7d6c5b4a39281706/receipt/download"
	ts := json.RawMessage("1719398400.0")
	te := json.RawMessage("1719398400.25")
	txn := &sentryprotocol.Transaction{
		EventID:        "dedupe-1",
		Name:           "GET /api/users",
		StartTimestamp: ts,
		Timestamp:      te,
		Contexts:       json.RawMessage(`{"trace":{"trace_id":"t-dedupe","span_id":"s-root"}}`),
		Spans: []sentryprotocol.Span{
			{SpanID: "s1", Op: "db", Description: sql, StartTimestamp: ts, Timestamp: te},
			{SpanID: "s2", Op: "db", Description: sql, StartTimestamp: ts, Timestamp: te},
			{SpanID: "s3", Op: "cache", Description: "cache get", StartTimestamp: ts, Timestamp: te},
			{SpanID: "s4", Op: "http", Description: oneOff, StartTimestamp: ts, Timestamp: te},
		},
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatal(err)
	}

	// Only the repeated long description earns a shared row; the short
	// and single-use long values stay inline.
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM span_descriptions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("description rows = %d, want 1", count)
	}
	var stored string
	if err := db.QueryRow(`SELECT description FROM span_descriptions`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != sql {
		t.Fatalf("stored description = %q, want %q", stored, sql)
	}
	var shared, inline int
	if err := db.QueryRow(`SELECT COUNT(*) FROM spans WHERE description_id IS NOT NULL`).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM spans WHERE description_id IS NULL AND description <> ''`).Scan(&inline); err != nil {
		t.Fatal(err)
	}
	if shared != 2 || inline != 2 {
		t.Fatalf("shared/inline spans = %d/%d, want 2/2", shared, inline)
	}

	// Reuse from a later transaction references the existing row.
	txn.EventID = "dedupe-2"
	txn.Spans = []sentryprotocol.Span{
		{SpanID: "s5", Op: "db", Description: sql, StartTimestamp: ts, Timestamp: te},
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM span_descriptions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("description rows after reuse = %d, want 1", count)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM spans WHERE description_id IS NOT NULL`).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if shared != 3 {
		t.Fatalf("shared spans after reuse = %d, want 3", shared)
	}

	// Readers still see the original descriptions, unchanged.
	_, spans, err := s.Trace(1, "t-dedupe")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"s1": sql, "s2": sql, "s3": "cache get", "s4": oneOff, "s5": sql}
	if len(spans) != len(want) {
		t.Fatalf("spans = %d, want %d", len(spans), len(want))
	}
	for _, sp := range spans {
		if got := want[sp.SpanID]; sp.Description != got {
			t.Fatalf("span %s description = %q, want %q", sp.SpanID, sp.Description, got)
		}
		delete(want, sp.SpanID)
	}
	if len(want) != 0 {
		t.Fatalf("missing spans: %v", want)
	}
}

func TestLatencyPercentiles(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "latency.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	// Empty project reads zero without error.
	empty, err := s.Latency(1, time.Now().Add(-24*time.Hour), TxnFilter{})
	if err != nil || empty.Count != 0 {
		t.Fatalf("empty latency = %+v, %v", empty, err)
	}

	// 100 transactions, durations 10ms..1000ms in 10ms steps.
	since := time.Now().Add(-time.Hour)
	for i := 1; i <= 100; i++ {
		ts := since.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
		name := "GET /api/users"
		if i > 70 {
			name = "POST /api/orders"
		}
		if _, err := db.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, release, environment,
			 start_timestamp, timestamp, duration_ms, span_count)
			VALUES (?, 1, ?, 't', 's', 'r', 'prod', ?, ?, ?, 0)`,
			fmt.Sprintf("e%d", i), name, ts, ts, float64(i*10)); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.Latency(1, since.Add(-time.Minute), TxnFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Count != 100 {
		t.Fatalf("count = %d", got.Count)
	}
	// Nearest-rank on 10..1000: p50=500, p75=750, p95=950, p99=990.
	if got.P50 != 500 || got.P75 != 750 || got.P95 != 950 || got.P99 != 990 {
		t.Fatalf("overall = p50:%v p75:%v p95:%v p99:%v", got.P50, got.P75, got.P95, got.P99)
	}
	if got.Sampled {
		t.Fatalf("sampled = true for 100 rows")
	}
	if len(got.ByName) != 2 {
		t.Fatalf("byName = %+v", got.ByName)
	}
	if got.ByName[0].Name != "GET /api/users" || got.ByName[0].Count != 70 {
		t.Fatalf("byName[0] = %+v", got.ByName[0])
	}
	if got.ByName[0].P50 != 350 || got.ByName[0].P95 != 670 {
		t.Fatalf("users = %+v", got.ByName[0])
	}
	if got.ByName[1].Name != "POST /api/orders" || got.ByName[1].Count != 30 {
		t.Fatalf("byName[1] = %+v", got.ByName[1])
	}

	// Narrow window excludes everything.
	narrow, err := s.Latency(1, time.Now().Add(time.Hour), TxnFilter{})
	if err != nil || narrow.Count != 0 {
		t.Fatalf("narrow = %+v, %v", narrow, err)
	}

	// Other project reads empty.
	other, err := s.Latency(2, since.Add(-time.Minute), TxnFilter{})
	if err != nil || other.Count != 0 {
		t.Fatalf("other project = %+v, %v", other, err)
	}
}

func TestListWindowAndDetailLookups(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "window.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	now := time.Now()
	old := now.Add(-120 * 24 * time.Hour)
	recent := now.Add(-time.Hour)
	for _, tc := range []struct {
		id     string
		trace  string
		when   time.Time
		spanID string
	}{
		{"old", "old-trace", old, "old-span"},
		{"recent", "recent-trace", recent, "recent-span"},
	} {
		ts := tc.when.UTC().Format(time.RFC3339Nano)
		res, err := db.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, start_timestamp, timestamp)
			VALUES (?, 1, ?, ?, ?, ?, ?)`,
			tc.id, "txn-"+tc.id, tc.trace, "root-"+tc.id, ts, ts)
		if err != nil {
			t.Fatal(err)
		}
		txnID, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO spans
			(transaction_id, project_id, trace_id, span_id, op, start_timestamp, timestamp)
			VALUES (?, 1, ?, ?, 'db', ?, ?)`,
			txnID, tc.trace, tc.spanID, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	window := now.Add(-90 * 24 * time.Hour)
	txns, err := s.Recent(1, 10, window)
	if err != nil || len(txns) != 1 || txns[0].EventID != "recent" {
		t.Fatalf("recent = %+v, %v", txns, err)
	}
	if txns, err := s.Recent(1, 10, time.Time{}); err != nil || len(txns) != 2 {
		t.Fatalf("unbounded recent = %d, %v", len(txns), err)
	}

	// A by-id lookup and a trace_id-filtered span list keep working for
	// rows outside the list window.
	oldTxn, err := s.ByID(1, 1)
	if err != nil || oldTxn.EventID != "old" {
		t.Fatalf("byID = %+v, %v", oldTxn, err)
	}
	if _, err := s.ByID(2, 1); err == nil {
		t.Fatal("cross-project byID returned a transaction")
	}
	spans, err := s.Spans(1, "old-trace", window, 10)
	if err != nil || len(spans) != 1 || spans[0].SpanID != "old-span" {
		t.Fatalf("trace spans = %+v, %v", spans, err)
	}
	if spans, err := s.Spans(1, "old-trace", now, 10); err != nil || len(spans) != 1 {
		t.Fatalf("trace_id must override the window: %d, %v", len(spans), err)
	}
	// A whole-trace read must also ignore the list cap.
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO spans
			(transaction_id, project_id, trace_id, span_id, op, start_timestamp, timestamp)
			VALUES (1, 1, 'old-trace', ?, 'db', ?, ?)`,
			fmt.Sprintf("extra-span-%d", i), old.UTC().Format(time.RFC3339Nano),
			old.UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if spans, err := s.Spans(1, "old-trace", window, 1); err != nil || len(spans) != 3 {
		t.Fatalf("trace_id must ignore the list cap: %d, %v", len(spans), err)
	}
	spans, err = s.Spans(1, "", window, 10)
	if err != nil || len(spans) != 1 || spans[0].SpanID != "recent-span" {
		t.Fatalf("windowed spans = %+v, %v", spans, err)
	}
}

func TestListCountsStopAtCap(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "counts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (id, name, slug, public_key) VALUES
		(1, 'big', 'big', 'k1'), (2, 'small', 'small', 'k2')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	tx, err := db.Begin()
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
		VALUES (1, ?, ?, ?, 'db', ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= ListCountCap+1; i++ {
		stamp := base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
		trace := "trace-A"
		if i == ListCountCap+1 {
			trace = "trace-B" // one match outside the filtered set
		}
		projectID := int64(1)
		if i == 0 {
			projectID = 2 // a small project for the exact-total case
		}
		if _, err := txns.Exec(fmt.Sprintf("e-%d", i), projectID,
			fmt.Sprintf("txn-%d", i), trace, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if projectID == 1 {
			if _, err := spans.Exec(projectID, trace, fmt.Sprintf("sp-%d", i), stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
	}
	txns.Close()
	spans.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, count, err := s.ListTransactions(1, 10, 0, time.Time{}, TransactionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if count.Total != ListCountCap || !count.Capped {
		t.Fatalf("transaction count = %+v, want total=%d capped", count, ListCountCap)
	}
	if len(got) != 10 || got[0].Name != fmt.Sprintf("txn-%d", ListCountCap+1) {
		t.Fatalf("first transaction page = %d rows, first=%q", len(got), got[0].Name)
	}
	page2, _, err := s.ListTransactions(1, 10, 10, time.Time{}, TransactionFilter{})
	if err != nil || len(page2) != 10 || page2[0].Name != fmt.Sprintf("txn-%d", ListCountCap-9) {
		t.Fatalf("second transaction page = %v, %v", page2, err)
	}

	gotSpans, spanCount, err := s.ListSpans(1, "", time.Time{}, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if spanCount.Total != ListCountCap || !spanCount.Capped {
		t.Fatalf("span count = %+v, want total=%d capped", spanCount, ListCountCap)
	}
	if len(gotSpans) != 10 {
		t.Fatalf("first span page = %d rows", len(gotSpans))
	}
	filtered, filteredCount, err := s.ListSpans(1, "trace-B", time.Time{}, 10, 0)
	if err != nil || filteredCount.Total != 1 || filteredCount.Capped || len(filtered) != 1 {
		t.Fatalf("filtered spans = %d rows, count=%+v, %v", len(filtered), filteredCount, err)
	}

	// Below the cap the total is exact.
	_, exact, err := s.ListTransactions(2, 10, 0, time.Time{}, TransactionFilter{})
	if err != nil || exact.Total != 1 || exact.Capped {
		t.Fatalf("small project count = %+v, %v", exact, err)
	}
}

func TestListTransactionsFilters(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "traces-filter.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	base := time.Unix(1719398400, 0)
	rows := []struct {
		eventID, name, release, status, environment string
		durationMS                                  float64
		spanCount                                   int64
	}{
		{"e-checkout", "GET /checkout", "app@1.0.0", "ok", "production", 100, 3},
		{"e-login", "POST /login", "app@2.0.0", "internal_error", "production", 5000, 10},
		{"e-search", "GET /search", "app@1.0.0", "", "staging", 50, 1},
	}
	for i, row := range rows {
		stamp := base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano)
		if _, err := db.Exec(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, status, release, environment, duration_ms, span_count, start_timestamp, timestamp)
			VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			row.eventID, row.name, "trace-"+row.eventID, row.status, row.release, row.environment, row.durationMS, row.spanCount, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}

	names := func(filter TransactionFilter) []string {
		t.Helper()
		got, count, err := s.ListTransactions(1, 10, 0, time.Time{}, filter)
		if err != nil {
			t.Fatal(err)
		}
		if count.Capped || count.Total != int64(len(got)) {
			t.Fatalf("filter %+v: count = %+v with %d rows", filter, count, len(got))
		}
		out := []string{}
		for _, txn := range got {
			out = append(out, txn.Name)
		}
		return out
	}
	cases := []struct {
		filter TransactionFilter
		want   []string // newest first
	}{
		{TransactionFilter{}, []string{"GET /search", "POST /login", "GET /checkout"}},
		{TransactionFilter{Name: "checkout"}, []string{"GET /checkout"}},
		{TransactionFilter{Name: "/"}, []string{"GET /search", "POST /login", "GET /checkout"}},
		{TransactionFilter{Name: "GET"}, []string{"GET /search", "GET /checkout"}},
		{TransactionFilter{Release: "app@1.0.0"}, []string{"GET /search", "GET /checkout"}},
		// Release is exact, not a substring.
		{TransactionFilter{Release: "1.0"}, nil},
		{TransactionFilter{Name: "GET", Release: "app@2.0.0"}, nil},
		{TransactionFilter{Name: "login", Release: "app@2.0.0"}, []string{"POST /login"}},
		// Query matches name or trace id, case-insensitively, with
		// LIKE wildcards in the input treated literally.
		{TransactionFilter{Query: "LOGIN"}, []string{"POST /login"}},
		{TransactionFilter{Query: "trace-e-search"}, []string{"GET /search"}},
		{TransactionFilter{Query: "%"}, nil},
		{TransactionFilter{Query: "get", Environments: []string{"production"}}, []string{"GET /checkout"}},
		// Environment list and status buckets.
		{TransactionFilter{Environments: []string{"production", "staging"}}, []string{"GET /search", "POST /login", "GET /checkout"}},
		{TransactionFilter{Environments: []string{"staging"}}, []string{"GET /search"}},
		{TransactionFilter{Status: "ok"}, []string{"GET /checkout"}},
		{TransactionFilter{Status: "failed"}, []string{"POST /login"}},
		{TransactionFilter{Status: "bogus"}, []string{"GET /search", "POST /login", "GET /checkout"}},
		// Duration floor is inclusive.
		{TransactionFilter{MinDurationMS: 100}, []string{"POST /login", "GET /checkout"}},
		{TransactionFilter{MinDurationMS: 1000}, []string{"POST /login"}},
		// Sort orders.
		{TransactionFilter{Sort: "oldest"}, []string{"GET /checkout", "POST /login", "GET /search"}},
		{TransactionFilter{Sort: "longest"}, []string{"POST /login", "GET /checkout", "GET /search"}},
		{TransactionFilter{Sort: "shortest"}, []string{"GET /search", "GET /checkout", "POST /login"}},
		{TransactionFilter{Sort: "spans"}, []string{"POST /login", "GET /checkout", "GET /search"}},
		{TransactionFilter{Sort: "bogus"}, []string{"GET /search", "POST /login", "GET /checkout"}},
	}
	for _, tc := range cases {
		got := names(tc.filter)
		if fmt.Sprint(got) != fmt.Sprint(tc.want) && !(len(got) == 0 && len(tc.want) == 0) {
			t.Errorf("filter %+v = %v, want %v", tc.filter, got, tc.want)
		}
	}
}

func TestPercentileNearestRank(t *testing.T) {
	if got := percentileNearestRank(nil, 0.5); got != 0 {
		t.Fatalf("empty = %v", got)
	}
	vals := []float64{10, 20, 30, 40}
	if got := percentileNearestRank(vals, 0); got != 10 {
		t.Fatalf("q0 = %v", got)
	}
	if got := percentileNearestRank(vals, 1); got != 40 {
		t.Fatalf("q1 = %v", got)
	}
	if got := percentileNearestRank(vals, 0.5); got != 20 {
		t.Fatalf("p50 = %v", got)
	}
}

func TestInsertSkipsStaleSpansAndClampsFields(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "traces-sanitize.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	traceID := strings.Repeat("a", 100)
	raw := fmt.Sprintf(`{"event_id":"clamped-txn","transaction":%q,"release":%q,
		"start_timestamp":1719398400,"timestamp":1719398401,
		"contexts":{"trace":{"trace_id":%q,"span_id":%q,"status":%q}},
		"spans":[
			{"span_id":"keep","op":%q,"description":%q,"start_timestamp":1719398400,"timestamp":1719398400.1},
			{"span_id":"old","start_timestamp":-5,"timestamp":-4},
			{"span_id":"bad","op":123,"start_timestamp":1719398400,"timestamp":1719398400.1}
		]}`,
		strings.Repeat("n", 300), strings.Repeat("r", 300), traceID,
		strings.Repeat("s", 100), strings.Repeat("x", 100),
		strings.Repeat("o", 300), strings.Repeat("d", 700))
	txn, err := sentryprotocol.ParseTransaction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(1, "production", txn); err != nil {
		t.Fatalf("insert: %v", err)
	}

	recent, err := s.Recent(1, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("recent = %v, %v", recent, err)
	}
	if len(recent[0].Name) != sentryprotocol.MaxName || len(recent[0].Release) != sentryprotocol.MaxRelease ||
		len(recent[0].TraceID) != sentryprotocol.MaxTraceID || len(recent[0].SpanID) != sentryprotocol.MaxSpanID ||
		len(recent[0].Status) != sentryprotocol.MaxStatus || recent[0].SpanCount != 1 {
		t.Fatalf("clamped txn = %+v", recent[0])
	}
	_, spans, err := s.Trace(1, recent[0].TraceID)
	if err != nil || len(spans) != 1 {
		t.Fatalf("spans = %v, %v", spans, err)
	}
	if spans[0].SpanID != "keep" || len(spans[0].Op) != sentryprotocol.MaxSpanOp ||
		len(spans[0].Description) != sentryprotocol.MaxSpanDescription {
		t.Fatalf("clamped span = %+v", spans[0])
	}
}
