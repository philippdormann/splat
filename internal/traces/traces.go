// Package traces stores the distributed traces SDKs send as envelope
// items with {"type":"transaction"}: one row per transaction plus its
// span list. Streamed v2 span items are reassembled into the same shape,
// so both trace lifecycles land in the same tables. This is trace
// *visibility* for an error tracker - recent traces per project and a
// span listing per trace id - not an APM backend: no metrics, no
// profiling, no sampling decisions.
package traces

import (
	"database/sql"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/strutil"
)

type Store struct {
	db       *database.DB
	segments *SegmentAssembler
	observer TransactionObserver
}

// TransactionObserver is called once for each newly stored transaction,
// after its spans have been written. Duplicate deliveries are not reported.
// It lets callers derive alerts from both transaction items and streamed v2
// spans without changing either ingestion path.
type TransactionObserver func(projectID int64, defaultEnv string, txn *sentryprotocol.Transaction)

func NewStore(db *database.DB) *Store {
	s := &Store{db: db}
	s.segments = newSegmentAssembler(s)
	return s
}

// SetObserver installs the transaction observer. It is set once at startup,
// before the HTTP server begins accepting requests.
func (s *Store) SetObserver(fn TransactionObserver) { s.observer = fn }

func (s *Store) notify(txn *sentryprotocol.Transaction, projectID int64, defaultEnv string) {
	if s.observer != nil {
		s.observer(projectID, defaultEnv, txn)
	}
}

// IngestSpans reassembles streamed v2 span items into transactions. Child
// spans that arrive before their segment root are held briefly until it
// arrives; spans that finish after the root are appended to the stored
// transaction as they come in.
func (s *Store) IngestSpans(projectID int64, defaultEnv string, spans []sentryprotocol.StreamedSpan) (int, error) {
	return s.segments.Apply(projectID, defaultEnv, spans)
}

type Transaction struct {
	ID          int64
	ProjectID   int64
	EventID     string
	Name        string
	TraceID     string
	SpanID      string
	Status      string
	Platform    string
	Release     string
	Environment string
	// Op is the root span operation (http.server for web requests,
	// queue.* for background jobs); empty on rows stored before it
	// was persisted.
	Op         string
	Start      time.Time
	End        time.Time
	DurationMS float64
	SpanCount  int64
}

type Span struct {
	ID            int64
	TransactionID int64
	TraceID       string
	SpanID        string
	ParentSpanID  string
	Op            string
	Description   string
	Status        string
	Start         time.Time
	End           time.Time
	DurationMS    float64
}

// MaxSpans caps stored spans per transaction: SDKs can emit hundreds per
// transaction and readBody already bounds the request, so this only drops
// pathological overflow, keeping the earliest spans.
const MaxSpans = 500

const (
	// Descriptions shorter than this stay in the span row: the shared
	// table would cost more than the text it saves.
	inlineDescriptionMax = 64
	// Keep the previous truncation bound for oversized descriptions.
	maxDescriptionLen = 500
)

// ListCountCap is how many matches a list endpoint counts. Counting every
// match on a large transactions or spans table is too slow, so lists report
// Total = ListCountCap and Capped = true past that point. Clients that need
// every row keep paging until a page comes back short.
const ListCountCap = 1000

// Count is a list total whose exact value is only known up to ListCountCap.
type Count struct {
	Total  int64
	Capped bool
}

// cappedCount counts at most ListCountCap+1 rows matching q (a
// "SELECT 1 FROM ..." query without ORDER BY). The extra row tells us there
// are more matches without scanning the whole table.
func (s *Store) cappedCount(q string, args ...any) (Count, error) {
	limit := strconv.Itoa(ListCountCap + 1)
	var n int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (`+q+` LIMIT `+limit+`)`, args...).Scan(&n); err != nil {
		return Count{}, err
	}
	if n > ListCountCap {
		return Count{Total: ListCountCap, Capped: true}, nil
	}
	return Count{Total: n}, nil
}

func listLimit(limit int) int {
	if limit <= 0 || limit > 200 {
		return 50
	}
	return limit
}

// Insert persists one parsed transaction and its spans. Retried deliveries
// (same event_id) are deduplicated: the second insert is a no-op.
func (s *Store) Insert(projectID int64, defaultEnv string, txn *sentryprotocol.Transaction) error {
	if txn.Stale() {
		return nil // Relay drops a transaction dated before 1970
	}
	env := txn.Environment
	if env == "" {
		env = defaultEnv
	}
	tc := txn.Trace()
	lcp, inp, cls, fcp, ttfb := txn.WebVitals()
	start, _ := sentryprotocol.ParseFlexibleTimestamp(txn.StartTimestamp)
	end, ok := sentryprotocol.ParseFlexibleTimestamp(txn.Timestamp)
	if !ok {
		end = start
	}
	durationMS := 0.0
	if d := end.Sub(start).Seconds() * 1000; d > 0 {
		durationMS = d
	}
	name := txn.Name
	if name == "" {
		name = "<unlabeled transaction>"
	}
	eventID := txn.EventID
	if eventID == "" {
		var err error
		if eventID, err = strutil.NewID(); err != nil {
			return err
		}
	}
	s1 := sentryprotocol.Clamp
	env, name = s1(env, sentryprotocol.MaxEnvironment), s1(name, sentryprotocol.MaxName)
	eventID = s1(eventID, sentryprotocol.MaxEventID)
	tc.TraceID, tc.SpanID = s1(tc.TraceID, sentryprotocol.MaxTraceID), s1(tc.SpanID, sentryprotocol.MaxSpanID)
	tc.Status = s1(tc.Status, sentryprotocol.MaxStatus)
	tc.Op = s1(tc.Op, sentryprotocol.MaxSpanOp)
	release := s1(txn.Release, sentryprotocol.MaxRelease)

	spans := make([]sentryprotocol.Span, 0, len(txn.Spans))
	for _, sp := range txn.Spans {
		if sentryprotocol.IsStale(sp.StartTimestamp) || sentryprotocol.IsStale(sp.Timestamp) {
			continue
		}
		spans = append(spans, sp)
	}
	if len(spans) > MaxSpans {
		spans = spans[:MaxSpans]
	}

	if s.db.IsPostgres() {
		var id int64
		err := s.db.QueryRow(`INSERT INTO transactions
			(event_id, project_id, name, trace_id, span_id, status, platform, release, environment, op,
			 start_timestamp, timestamp, duration_ms, span_count, lcp_ms, inp_ms, cls, fcp_ms, ttfb_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (event_id) DO NOTHING
			RETURNING id`,
			eventID, projectID, name, tc.TraceID, tc.SpanID, tc.Status, txn.Platform,
			release, env, tc.Op,
			start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano),
			durationMS, len(spans), nullFloat(lcp), nullFloat(inp), nullFloat(cls), nullFloat(fcp), nullFloat(ttfb)).Scan(&id)
		if err != nil {
			// DO NOTHING yields no row on conflict: already stored.
			if strings.Contains(err.Error(), "no rows") {
				return nil
			}
			return err
		}
		if err := s.insertSpans(id, projectID, tc.TraceID, name, spans); err != nil {
			return err
		}
		s.notify(txn, projectID, defaultEnv)
		return nil
	}
	res, err := s.db.Exec(`INSERT INTO transactions
		(event_id, project_id, name, trace_id, span_id, status, platform, release, environment, op,
		 start_timestamp, timestamp, duration_ms, span_count, lcp_ms, inp_ms, cls, fcp_ms, ttfb_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (event_id) DO NOTHING`,
		eventID, projectID, name, tc.TraceID, tc.SpanID, tc.Status, txn.Platform,
		release, env, tc.Op,
		start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano),
		durationMS, len(spans), nullFloat(lcp), nullFloat(inp), nullFloat(cls), nullFloat(fcp), nullFloat(ttfb))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil // duplicate delivery
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := s.insertSpans(id, projectID, tc.TraceID, name, spans); err != nil {
		return err
	}
	s.notify(txn, projectID, defaultEnv)
	return nil
}

func (s *Store) insertSpans(txnID, projectID int64, traceID, endpoint string, spans []sentryprotocol.Span) error {
	if len(spans) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO spans
		(transaction_id, project_id, trace_id, span_id, parent_span_id, op,
		 description, description_id, status, start_timestamp, timestamp, duration_ms, query_hash)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()

	type queryRollup struct {
		hash, shape, start string
		duration           float64
	}
	rollups := []queryRollup{}

	// One batch is one transaction, so track uses per description here: a
	// value seen only once stays inline instead of leaving a shared row.
	type descRef struct {
		id      int64
		text    string
		created bool
		uses    int
	}
	refs := map[string]*descRef{}
	for _, sp := range spans {
		start, end := sp.StartEnd()
		clamp := sentryprotocol.Clamp
		desc := clamp(sp.Description, sentryprotocol.MaxSpanDescription)
		if len(desc) > maxDescriptionLen {
			desc = desc[:maxDescriptionLen] + "…"
		}
		queryHash := ""
		if IsDatabaseOp(sp.Op) {
			shape, hash := NormalizeQueryShape(desc)
			queryHash = hash
			rollups = append(rollups, queryRollup{hash, shape, start.UTC().Format(time.RFC3339Nano), sp.DurationMS()})
		}
		var descID any // NULL keeps the text inline
		if len(desc) >= inlineDescriptionMax {
			ref := refs[desc]
			if ref == nil {
				id, created, err := s.descriptionID(tx, projectID, desc)
				if err != nil {
					tx.Rollback()
					return err
				}
				ref = &descRef{id: id, text: desc, created: created}
				refs[desc] = ref
			}
			ref.uses++
			descID = ref.id
			desc = ""
		}
		if _, err := stmt.Exec(txnID, projectID, clamp(strutil.FirstNonEmpty(sp.TraceID, traceID), sentryprotocol.MaxTraceID),
			clamp(sp.SpanID, sentryprotocol.MaxSpanID), clamp(sp.ParentSpanID, sentryprotocol.MaxSpanID),
			clamp(sp.Op, sentryprotocol.MaxSpanOp), desc, descID, clamp(sp.Status, sentryprotocol.MaxStatus),
			start.UTC().Format(time.RFC3339Nano), end.UTC().Format(time.RFC3339Nano),
			sp.DurationMS(), queryHash); err != nil {
			tx.Rollback()
			return err
		}
	}
	// A newly created row used by a single span is not worth keeping: its
	// only reference is that span, so move the text back inline and drop
	// the row. Rows reused here or created by earlier batches stay shared.
	for _, ref := range refs {
		if ref.created && ref.uses == 1 {
			if _, err := tx.Exec(`UPDATE spans SET description = ?, description_id = NULL WHERE description_id = ?`,
				ref.text, ref.id); err != nil {
				tx.Rollback()
				return err
			}
			if _, err := tx.Exec(`DELETE FROM span_descriptions WHERE id = ?`, ref.id); err != nil {
				tx.Rollback()
				return err
			}
		}
	}
	for _, r := range rollups {
		if err := recordQuerySpan(tx, projectID, r.hash, r.shape, clampQueryEndpoint(endpoint), r.start, r.duration); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// descriptionID returns the shared row for text, creating it if absent. The
// boolean reports whether this batch created the row.
func (s *Store) descriptionID(tx *database.Tx, projectID int64, text string) (int64, bool, error) {
	res, err := tx.Exec(`INSERT INTO span_descriptions (project_id, description) VALUES (?, ?)
		ON CONFLICT (project_id, description) DO NOTHING`, projectID, text)
	if err != nil {
		return 0, false, err
	}
	created, _ := res.RowsAffected()
	var id int64
	if err := tx.QueryRow(`SELECT id FROM span_descriptions WHERE project_id = ? AND description = ?`,
		projectID, text).Scan(&id); err != nil {
		return 0, false, err
	}
	return id, created == 1, nil
}

// rowScanner is implemented by both *sql.Rows and *sql.Row, so list and
// single-row reads share one mapping instead of repeating the column order.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanTransaction(row rowScanner) (Transaction, error) {
	var t Transaction
	var start, end string
	if err := row.Scan(&t.ID, &t.ProjectID, &t.EventID, &t.Name, &t.TraceID,
		&t.SpanID, &t.Status, &t.Platform, &t.Release, &t.Environment,
		&start, &end, &t.DurationMS, &t.SpanCount, &t.Op); err != nil {
		return Transaction{}, err
	}
	t.Start, _ = time.Parse(time.RFC3339Nano, start)
	t.End, _ = time.Parse(time.RFC3339Nano, end)
	return t, nil
}

const transactionColumns = `id, project_id, event_id, name, trace_id, span_id,
	status, platform, release, environment, start_timestamp, timestamp, duration_ms, span_count, op`

// Append adds spans that finished after their segment root was stored (a
// late LCP web vital, for example). The transaction's end and duration grow
// to cover them so its place in the trace stays consistent with the
// waterfall. Spans are matched by the deterministic segment event id; a
// transaction that no longer exists is simply ignored.
func (s *Store) Append(projectID int64, eventID string, end time.Time, spans []sentryprotocol.Span) error {
	if len(spans) == 0 {
		return nil
	}
	var txnID int64
	var traceID, name, startStr, oldEndStr string
	err := s.db.QueryRow(`SELECT id, trace_id, name, start_timestamp, timestamp FROM transactions
		WHERE project_id = ? AND event_id = ?`, projectID, eventID).
		Scan(&txnID, &traceID, &name, &startStr, &oldEndStr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	start, _ := time.Parse(time.RFC3339Nano, startStr)
	oldEnd, _ := time.Parse(time.RFC3339Nano, oldEndStr)
	if end.After(oldEnd) {
		oldEnd = end
	}
	durationMS := 0.0
	if d := oldEnd.Sub(start).Seconds() * 1000; d > 0 {
		durationMS = d
	}
	if _, err := s.db.Exec(`UPDATE transactions SET timestamp = ?, duration_ms = ?, span_count = span_count + ?
		WHERE id = ?`, oldEnd.UTC().Format(time.RFC3339Nano), durationMS, len(spans), txnID); err != nil {
		return err
	}
	return s.insertSpans(txnID, projectID, traceID, name, spans)
}

// TransactionFilter narrows a transaction listing. Name and Query match
// by case-insensitive substring; Query also matches the trace id, so a
// pasted trace id from an issue or log finds its transaction. Release
// and Environments match exactly. Status is "", "ok" or "failed" (the
// same failure definition as the performance rollups: a non-empty
// status other than ok/unknown). MinDurationMS of 0 does not filter.
// Sort is "", "newest", "oldest", "longest", "shortest" or "spans";
// anything else is newest. Empty fields do not filter.
type TransactionFilter struct {
	Name          string
	Query         string
	Release       string
	Environments  []string
	Status        string
	MinDurationMS float64
	Sort          string
}

// transactionOrder maps a filter sort keyword to an ORDER BY clause
// (without the leading ORDER BY). Unknown values keep the historical
// newest-first order.
func transactionOrder(sort string) string {
	switch strings.ToLower(strings.TrimSpace(sort)) {
	case "oldest":
		return "timestamp ASC, id ASC"
	case "longest":
		return "duration_ms DESC, timestamp DESC, id DESC"
	case "shortest":
		return "duration_ms ASC, timestamp DESC, id DESC"
	case "spans":
		return "span_count DESC, timestamp DESC, id DESC"
	default:
		return "timestamp DESC, id DESC"
	}
}

// likeContains builds a case-insensitive "contains" LIKE pattern with
// the user's wildcards escaped, for use with ESCAPE '\'.
func likeContains(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.ToLower(s)) + "%"
}

// Recent lists the newest transactions of a project, reading no further
// back than since. The time bound keeps list queries fast on large tables;
// detail lookups (ByID, Trace) deliberately have no such bound.
func (s *Store) Recent(projectID int64, limit int, since time.Time) ([]Transaction, error) {
	txns, _, err := s.ListTransactions(projectID, limit, 0, since, TransactionFilter{})
	return txns, err
}

// ListTransactions lists one page of a project's newest transactions
// matching filter. The match count stops at ListCountCap so a large table
// never needs a full COUNT(*); Capped tells the caller Total is a lower
// bound. Filters apply before paging and counting, so a filtered page
// never needs client-side post-filtering.
func (s *Store) ListTransactions(projectID int64, limit, offset int, since time.Time, filter TransactionFilter) ([]Transaction, Count, error) {
	where := "WHERE project_id = ? AND timestamp >= ?"
	args := []any{projectID, since.UTC().Format(time.RFC3339Nano)}
	if filter.Name != "" {
		where += ` AND LOWER(name) LIKE ? ESCAPE '\'`
		args = append(args, likeContains(filter.Name))
	}
	if filter.Query != "" {
		pattern := likeContains(filter.Query)
		where += ` AND (LOWER(name) LIKE ? ESCAPE '\' OR LOWER(trace_id) LIKE ? ESCAPE '\')`
		args = append(args, pattern, pattern)
	}
	if filter.Release != "" {
		where += " AND release = ?"
		args = append(args, filter.Release)
	}
	if len(filter.Environments) > 0 {
		placeholders := make([]string, len(filter.Environments))
		for i, env := range filter.Environments {
			placeholders[i] = "?"
			args = append(args, env)
		}
		where += " AND environment IN (" + strings.Join(placeholders, ",") + ")"
	}
	switch strings.ToLower(strings.TrimSpace(filter.Status)) {
	case "ok":
		where += " AND LOWER(COALESCE(status, '')) = 'ok'"
	case "failed":
		where += " AND COALESCE(status, '') <> '' AND LOWER(status) NOT IN ('ok', 'unknown')"
	}
	if filter.MinDurationMS > 0 {
		where += " AND duration_ms >= ?"
		args = append(args, filter.MinDurationMS)
	}
	count, err := s.cappedCount(`SELECT 1 FROM transactions `+where, args...)
	if err != nil {
		return nil, Count{}, err
	}
	rows, err := s.db.Query(`SELECT `+transactionColumns+` FROM transactions `+where+`
		ORDER BY `+transactionOrder(filter.Sort)+` LIMIT ? OFFSET ?`,
		append(args, listLimit(limit), offset)...)
	if err != nil {
		return nil, Count{}, err
	}
	defer rows.Close()
	out := []Transaction{}
	for rows.Next() {
		t, err := scanTransaction(rows)
		if err != nil {
			return nil, Count{}, err
		}
		out = append(out, t)
	}
	return out, count, rows.Err()
}

// ByID fetches one transaction regardless of age. A direct link to a
// transaction must keep working after it falls outside list windows.
func (s *Store) ByID(projectID, id int64) (Transaction, error) {
	return scanTransaction(s.db.QueryRow(`SELECT `+transactionColumns+`
		FROM transactions WHERE project_id = ? AND id = ?`, projectID, id))
}

// Spans lists spans of a project, bounded to the same trailing window as
// Recent. A trace_id filter overrides the window: a trace is read whole,
// even when it is older than the list period.
func (s *Store) Spans(projectID int64, traceID string, since time.Time, limit int) ([]Span, error) {
	spans, _, err := s.ListSpans(projectID, traceID, since, limit, 0)
	return spans, err
}

// ListSpans lists one page of spans with a count capped at ListCountCap. As
// in Spans, a trace_id filter reads that trace in full regardless of age,
// so a link to an old trace still shows its whole waterfall.
func (s *Store) ListSpans(projectID int64, traceID string, since time.Time, limit, offset int) ([]Span, Count, error) {
	where := "WHERE project_id = ?"
	args := []any{projectID}
	if traceID != "" {
		where += " AND trace_id = ?"
		args = append(args, traceID)
	} else {
		where += " AND timestamp >= ?"
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	count, err := s.cappedCount(`SELECT 1 FROM spans `+where, args...)
	if err != nil {
		return nil, Count{}, err
	}
	query := `SELECT id, transaction_id, trace_id, span_id, parent_span_id,
		op, description, status, start_timestamp, timestamp, duration_ms
		FROM spans ` + where + ` ORDER BY start_timestamp, id`
	if traceID == "" {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, listLimit(limit), offset)
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, Count{}, err
	}
	defer rows.Close()
	out := []Span{}
	for rows.Next() {
		var sp Span
		var start, end string
		if err := rows.Scan(&sp.ID, &sp.TransactionID, &sp.TraceID, &sp.SpanID,
			&sp.ParentSpanID, &sp.Op, &sp.Description, &sp.Status,
			&start, &end, &sp.DurationMS); err != nil {
			return nil, Count{}, err
		}
		sp.Start, _ = time.Parse(time.RFC3339Nano, start)
		sp.End, _ = time.Parse(time.RFC3339Nano, end)
		out = append(out, sp)
	}
	return out, count, rows.Err()
}

// Trace returns every stored transaction and span for one trace id within
// a project (a trace can span several transactions across services).
func (s *Store) Trace(projectID int64, traceID string) ([]Transaction, []Span, error) {
	txRows, err := s.db.Query(`SELECT `+transactionColumns+`
		FROM transactions WHERE project_id = ? AND trace_id = ? ORDER BY timestamp`,
		projectID, traceID)
	if err != nil {
		return nil, nil, err
	}
	txns := []Transaction{}
	for txRows.Next() {
		t, err := scanTransaction(txRows)
		if err != nil {
			txRows.Close()
			return nil, nil, err
		}
		txns = append(txns, t)
	}
	txRows.Close()
	if err := txRows.Err(); err != nil {
		return nil, nil, err
	}

	// Shared descriptions live in span_descriptions; inline ones stay in
	// spans.description. COALESCE keeps the API/MCP shape unchanged.
	spanRows, err := s.db.Query(`SELECT s.id, s.transaction_id, s.trace_id, s.span_id, s.parent_span_id,
		s.op, COALESCE(d.description, s.description), s.status, s.start_timestamp, s.timestamp, s.duration_ms
		FROM spans s LEFT JOIN span_descriptions d ON d.id = s.description_id
		WHERE s.project_id = ? AND s.trace_id = ? ORDER BY s.start_timestamp`,
		projectID, traceID)
	if err != nil {
		return nil, nil, err
	}
	defer spanRows.Close()
	spans := []Span{}
	for spanRows.Next() {
		var sp Span
		var start, end string
		if err := spanRows.Scan(&sp.ID, &sp.TransactionID, &sp.TraceID, &sp.SpanID,
			&sp.ParentSpanID, &sp.Op, &sp.Description, &sp.Status,
			&start, &end, &sp.DurationMS); err != nil {
			return nil, nil, err
		}
		sp.Start, _ = time.Parse(time.RFC3339Nano, start)
		sp.End, _ = time.Parse(time.RFC3339Nano, end)
		spans = append(spans, sp)
	}
	return txns, spans, spanRows.Err()
}

// SweepBefore deletes transactions older than cutoff (spans cascade via
// FK), returning the transaction count removed. Descriptions no span
// references any more are dropped with them.
func (s *Store) SweepBefore(projectID int64, cutoff time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM transactions WHERE project_id = ? AND timestamp < ?`,
		projectID, cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	if _, err := s.db.Exec(`DELETE FROM span_descriptions WHERE project_id = ?
		AND NOT EXISTS (SELECT 1 FROM spans WHERE spans.description_id = span_descriptions.id)`,
		projectID); err != nil {
		return 0, err
	}
	if err := s.sweepQueryRollups(projectID, cutoff); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Latency caps bound the work of a percentile computation so one
// slow project cannot exhaust memory: overall percentiles sample the
// most recent rows, per-name breakdowns cover the busiest names with a
// smaller per-name cap. Results are percentiles of the stored (SDK-
// sampled) transactions, not of all requests.
const (
	LatencyMaxOverall = 10000
	LatencyMaxPerName = 2000
	LatencyMaxNames   = 10
)

// LatencyByName is the percentile rollup for one transaction name.
type LatencyByName struct {
	Name  string
	Count int64
	P50   float64
	P95   float64
}

// LatencySummary is the overall percentile rollup for a project window.
type LatencySummary struct {
	Count     int64
	P50       float64
	P75       float64
	P95       float64
	P99       float64
	Sampled   bool // true when Count exceeded LatencyMaxOverall
	ByName    []LatencyByName
	NameTrunc bool // true when more names exist than LatencyMaxNames
}

// percentileNearestRank returns the q-th percentile (q in [0,1]) of
// sorted ascending values via the nearest-rank method. Empty input
// yields 0.
func percentileNearestRank(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if q <= 0 {
		return sorted[0]
	}
	if q >= 1 {
		return sorted[len(sorted)-1]
	}
	// ceil(q*n) - 1, 0-indexed.
	rank := int(q * float64(len(sorted)))
	if float64(rank) < q*float64(len(sorted)) {
		rank++
	}
	idx := rank - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// Latency computes overall + per-name duration percentiles for one
// project's transactions at or after since. It runs the same SQL on
// SQLite and Postgres and does the ranking in Go.
func (s *Store) Latency(projectID int64, since time.Time, filter TxnFilter) (LatencySummary, error) {
	var out LatencySummary
	sinceStr := since.UTC().Format(time.RFC3339Nano)
	clause, clauseArgs := filter.where()
	baseArgs := append([]any{projectID, sinceStr}, clauseArgs...)
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM transactions WHERE project_id = ? AND timestamp >= ?`+clause,
		baseArgs...).Scan(&out.Count); err != nil {
		return out, err
	}
	if out.Count == 0 {
		return out, nil
	}
	out.Sampled = out.Count > LatencyMaxOverall

	overall, err := s.sortedDurations(LatencyMaxOverall, `SELECT duration_ms FROM transactions
		WHERE project_id = ? AND timestamp >= ?`+clause+` ORDER BY timestamp DESC, id DESC`, baseArgs...)
	if err != nil {
		return out, err
	}
	out.P50 = percentileNearestRank(overall, 0.50)
	out.P75 = percentileNearestRank(overall, 0.75)
	out.P95 = percentileNearestRank(overall, 0.95)
	out.P99 = percentileNearestRank(overall, 0.99)

	names, err := s.topNames(projectID, sinceStr, LatencyMaxNames+1, filter)
	if err != nil {
		return out, err
	}
	if len(names) > LatencyMaxNames {
		out.NameTrunc = true
		names = names[:LatencyMaxNames]
	}
	for _, n := range names {
		durations, err := s.sortedDurations(LatencyMaxPerName, `SELECT duration_ms FROM transactions
			WHERE project_id = ? AND timestamp >= ?`+clause+` AND name = ? ORDER BY timestamp DESC, id DESC`, append(baseArgs, n.Name)...)
		if err != nil {
			return out, err
		}
		if len(durations) == 0 {
			continue
		}
		out.ByName = append(out.ByName, LatencyByName{
			Name:  n.Name,
			Count: n.Count,
			P50:   percentileNearestRank(durations, 0.50),
			P95:   percentileNearestRank(durations, 0.95),
		})
	}
	return out, nil
}

type nameCount struct {
	Name  string
	Count int64
}

func (s *Store) topNames(projectID int64, sinceStr string, limit int, filter TxnFilter) ([]nameCount, error) {
	clause, clauseArgs := filter.where()
	rows, err := s.db.Query(`SELECT name, COUNT(*) FROM transactions
		WHERE project_id = ? AND timestamp >= ?`+clause+` GROUP BY name ORDER BY COUNT(*) DESC LIMIT ?`,
		append([]any{projectID, sinceStr}, append(clauseArgs, limit)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []nameCount
	for rows.Next() {
		var n nameCount
		if err := rows.Scan(&n.Name, &n.Count); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// sortedDurations reads at most limit durations (callers order by
// timestamp DESC so the sample is the most recent rows, never the
// smallest durations) and returns them sorted ascending for ranking.
func (s *Store) sortedDurations(limit int, query string, args ...any) ([]float64, error) {
	rows, err := s.db.Query(query+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []float64
	for rows.Next() {
		var d float64
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Float64s(out)
	return out, nil
}
