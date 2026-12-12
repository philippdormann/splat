package traces

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

// ErrQueryNotFound is returned when a fingerprint has no rollup rows in the
// requested window (or is not a fingerprint at all).
var ErrQueryNotFound = errors.New("query not found")

const (
	// A daily bucket keeps rollups small: even a busy project has at most a
	// few hundred fingerprints per day, so ranking a 90-day window reads
	// thousands of rollup rows instead of millions of spans.
	queryBackfillBatch = 500
	queryBackfillMax   = 100_000

	queryMaxEndpoints    = 20
	querySlowCallLimit   = 25
	EndpointTimeMaxTxns  = 500
	EndpointTimeMaxSpans = 20_000
)

// QueryStat is one normalized statement ranked across a window.
type QueryStat struct {
	Hash      string  `json:"hash"`
	Shape     string  `json:"shape"`
	Runs      int64   `json:"runs"`
	TotalMS   float64 `json:"totalMs"`
	AvgMS     float64 `json:"avgMs"`
	SlowestMS float64 `json:"slowestMs"`
	LastSeen  string  `json:"lastSeen"`
}

// QueryTrendPoint is one day of a statement's throughput and time.
type QueryTrendPoint struct {
	Bucket    string  `json:"bucket"`
	Runs      int64   `json:"runs"`
	TotalMS   float64 `json:"totalMs"`
	SlowestMS float64 `json:"slowestMs"`
}

// QueryEndpointStat is one endpoint (transaction name) running a statement.
type QueryEndpointStat struct {
	Endpoint string  `json:"endpoint"`
	Runs     int64   `json:"runs"`
	TotalMS  float64 `json:"totalMs"`
	AvgMS    float64 `json:"avgMs"`
}

// SlowQueryCall is one concrete execution, linked back to its trace.
type SlowQueryCall struct {
	TraceID       string  `json:"traceId"`
	TransactionID int64   `json:"transactionId"`
	Endpoint      string  `json:"endpoint"`
	Description   string  `json:"description"`
	Start         string  `json:"start"`
	DurationMS    float64 `json:"durationMs"`
}

// QueryDetail is everything the Queries tab shows after opening a statement.
type QueryDetail struct {
	Hash         string              `json:"hash"`
	Shape        string              `json:"shape"`
	Runs         int64               `json:"runs"`
	TotalMS      float64             `json:"totalMs"`
	AvgMS        float64             `json:"avgMs"`
	SlowestMS    float64             `json:"slowestMs"`
	Trend        []QueryTrendPoint   `json:"trend"`
	Endpoints    []QueryEndpointStat `json:"endpoints"`
	SlowestCalls []SlowQueryCall     `json:"slowestCalls"`
}

// EndpointTime is an additive time breakdown of one endpoint: database
// spans, outgoing HTTP calls, and everything else in the transaction.
type EndpointTime struct {
	Name      string  `json:"name"`
	Count     int64   `json:"count"`
	TotalMS   float64 `json:"totalMs"`
	DBMS      float64 `json:"dbMs"`
	HTTPMS    float64 `json:"httpMs"`
	AppMS     float64 `json:"appMs"`
	AvgMS     float64 `json:"avgMs"`
	AvgDBMS   float64 `json:"avgDbMs"`
	AvgHTTPMS float64 `json:"avgHttpMs"`
	AvgAppMS  float64 `json:"avgAppMs"`
}

// recordQuerySpan maintains the three rollups for one DB span. Called from
// the same transaction that inserts the span, so a stored span always has
// matching stats and a backfilled span is never counted twice.
func recordQuerySpan(tx *database.Tx, projectID int64, hash, shape, endpoint, timestamp string, durationMS float64) error {
	if hash == "" {
		return nil
	}
	bucket := timestamp
	if t, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
		bucket = t.UTC().Format("2006-01-02")
	}
	if endpoint == "" {
		endpoint = "<unlabeled transaction>"
	}
	if _, err := tx.Exec(`INSERT INTO query_shapes (project_id, hash, shape) VALUES (?, ?, ?)
		ON CONFLICT (project_id, hash) DO NOTHING`, projectID, hash, shape); err != nil {
		return err
	}
	maxExpr := "MAX(query_stats.slowest_ms, ?)"
	if tx.IsPostgres() {
		maxExpr = "GREATEST(query_stats.slowest_ms, ?)"
	}
	if _, err := tx.Exec(`INSERT INTO query_stats (project_id, hash, bucket, runs, total_ms, slowest_ms)
		VALUES (?, ?, ?, 1, ?, ?)
		ON CONFLICT (project_id, hash, bucket) DO UPDATE SET
			runs = query_stats.runs + 1,
			total_ms = query_stats.total_ms + ?,
			slowest_ms = `+maxExpr,
		projectID, hash, bucket, durationMS, durationMS, durationMS, durationMS,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO query_endpoints (project_id, hash, bucket, endpoint, runs, total_ms)
		VALUES (?, ?, ?, ?, 1, ?)
		ON CONFLICT (project_id, hash, bucket, endpoint) DO UPDATE SET
			runs = query_endpoints.runs + 1,
			total_ms = query_endpoints.total_ms + ?`,
		projectID, hash, bucket, endpoint, durationMS, durationMS,
	); err != nil {
		return err
	}
	return nil
}

// BackfillQueryHashes fingerprints DB spans stored by older releases. It is
// idempotent (a span with a hash is skipped) and bounded per startup, so an
// upgrade never blocks on a large history. Returns the number of spans sealed.
func (s *Store) BackfillQueryHashes(ctx context.Context) (int64, error) {
	var total int64
	for total < queryBackfillMax {
		rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, op, description, start_timestamp, duration_ms
			FROM spans WHERE query_hash = '' AND
			(op = 'db' OR op LIKE 'db.%' OR op LIKE 'database%' OR op = 'sql' OR op LIKE 'sql.%')
			LIMIT ?`, queryBackfillBatch)
		if err != nil {
			return total, err
		}
		type pending struct {
			id        int64
			projectID int64
			desc      string
			start     string
			duration  float64
		}
		var batch []pending
		for rows.Next() {
			var p pending
			var op string
			if err := rows.Scan(&p.id, &p.projectID, &op, &p.desc, &p.start, &p.duration); err != nil {
				rows.Close()
				return total, err
			}
			batch = append(batch, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return total, err
		}
		if len(batch) == 0 {
			break
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return total, err
		}
		for _, p := range batch {
			shape, hash := NormalizeQueryShape(p.desc)
			if _, err := tx.ExecContext(ctx, `UPDATE spans SET query_hash = ? WHERE id = ?`, hash, p.id); err != nil {
				tx.Rollback()
				return total, err
			}
			if err := recordQuerySpan(tx, p.projectID, hash, shape, "", p.start, p.duration); err != nil {
				tx.Rollback()
				return total, err
			}
		}
		if err := tx.Commit(); err != nil {
			return total, err
		}
		total += int64(len(batch))
	}
	return total, nil
}

// Queries ranks normalized statements in a window. sortBy is one of
// total/runs/avg/slowest; unknown values fall back to total time.
// direction is asc/desc (see OrderParam); anything else is desc.
func (s *Store) Queries(projectID int64, since time.Time, sortBy, direction string, limit, offset int) ([]QueryStat, Count, error) {
	orders := map[string]string{
		"total":   "SUM(st.total_ms)",
		"runs":    "SUM(st.runs)",
		"avg":     "SUM(st.total_ms) / NULLIF(SUM(st.runs), 0)",
		"slowest": "MAX(st.slowest_ms)",
	}
	order, ok := orders[sortBy]
	if !ok {
		order = orders["total"]
	}
	dir := "DESC"
	if OrderParam(direction) == "asc" {
		dir = "ASC"
	}
	bucket := since.UTC().Format("2006-01-02")
	count, err := s.cappedCount(`SELECT 1 FROM query_stats WHERE project_id = ? AND bucket >= ? GROUP BY hash`, projectID, bucket)
	if err != nil {
		return nil, Count{}, err
	}
	rows, err := s.db.Query(`SELECT st.hash, COALESCE(sh.shape, st.hash), SUM(st.runs),
		SUM(st.total_ms), MAX(st.slowest_ms), MAX(st.bucket)
		FROM query_stats st
		LEFT JOIN query_shapes sh ON sh.project_id = st.project_id AND sh.hash = st.hash
		WHERE st.project_id = ? AND st.bucket >= ?
		GROUP BY st.hash, sh.shape
		ORDER BY `+order+` `+dir+`, st.hash
		LIMIT ? OFFSET ?`, projectID, bucket, listLimit(limit), offset)
	if err != nil {
		return nil, Count{}, err
	}
	defer rows.Close()
	out := []QueryStat{}
	for rows.Next() {
		var q QueryStat
		var runs sql.NullInt64
		var total, slowest sql.NullFloat64
		if err := rows.Scan(&q.Hash, &q.Shape, &runs, &total, &slowest, &q.LastSeen); err != nil {
			return nil, Count{}, err
		}
		q.Runs = runs.Int64
		q.TotalMS, q.SlowestMS = total.Float64, slowest.Float64
		if q.Runs > 0 {
			q.AvgMS = q.TotalMS / float64(q.Runs)
		}
		out = append(out, q)
	}
	return out, count, rows.Err()
}

// QueryDetail reads one fingerprint's window rollups plus a bounded set of
// concrete slow calls. The detail queries all start from an indexed hash.
func (s *Store) QueryDetail(projectID int64, hash string, since time.Time) (QueryDetail, error) {
	var out QueryDetail
	if !validQueryHash(hash) {
		return out, ErrQueryNotFound
	}
	bucket := since.UTC().Format("2006-01-02")
	var runs sql.NullInt64
	var total, slowest sql.NullFloat64
	err := s.db.QueryRow(`SELECT COALESCE(sh.shape, st.hash), SUM(st.runs), SUM(st.total_ms), MAX(st.slowest_ms)
		FROM query_stats st
		LEFT JOIN query_shapes sh ON sh.project_id = st.project_id AND sh.hash = st.hash
		WHERE st.project_id = ? AND st.hash = ? AND st.bucket >= ?
		GROUP BY st.hash, sh.shape`, projectID, hash, bucket).
		Scan(&out.Shape, &runs, &total, &slowest)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrQueryNotFound
	}
	if err != nil {
		return out, err
	}
	out.Hash = hash
	out.Runs = runs.Int64
	out.TotalMS, out.SlowestMS = total.Float64, slowest.Float64
	if out.Runs > 0 {
		out.AvgMS = out.TotalMS / float64(out.Runs)
	}
	out.Trend = []QueryTrendPoint{}
	out.Endpoints = []QueryEndpointStat{}
	out.SlowestCalls = []SlowQueryCall{}

	trendRows, err := s.db.Query(`SELECT bucket, SUM(runs), SUM(total_ms), MAX(slowest_ms)
		FROM query_stats WHERE project_id = ? AND hash = ? AND bucket >= ?
		GROUP BY bucket ORDER BY bucket`, projectID, hash, bucket)
	if err != nil {
		return out, err
	}
	for trendRows.Next() {
		var p QueryTrendPoint
		var runs sql.NullInt64
		var total, slowest sql.NullFloat64
		if err := trendRows.Scan(&p.Bucket, &runs, &total, &slowest); err != nil {
			trendRows.Close()
			return out, err
		}
		p.Runs = runs.Int64
		p.TotalMS, p.SlowestMS = total.Float64, slowest.Float64
		out.Trend = append(out.Trend, p)
	}
	trendRows.Close()
	if err := trendRows.Err(); err != nil {
		return out, err
	}

	endpointRows, err := s.db.Query(`SELECT endpoint, SUM(runs), SUM(total_ms)
		FROM query_endpoints WHERE project_id = ? AND hash = ? AND bucket >= ?
		GROUP BY endpoint ORDER BY SUM(total_ms) DESC LIMIT ?`,
		projectID, hash, bucket, queryMaxEndpoints)
	if err != nil {
		return out, err
	}
	for endpointRows.Next() {
		var e QueryEndpointStat
		var runs sql.NullInt64
		var total sql.NullFloat64
		if err := endpointRows.Scan(&e.Endpoint, &runs, &total); err != nil {
			endpointRows.Close()
			return out, err
		}
		e.Runs = runs.Int64
		e.TotalMS = total.Float64
		if e.Runs > 0 {
			e.AvgMS = e.TotalMS / float64(e.Runs)
		}
		out.Endpoints = append(out.Endpoints, e)
	}
	endpointRows.Close()
	if err := endpointRows.Err(); err != nil {
		return out, err
	}

	callRows, err := s.db.Query(`SELECT s.trace_id, s.transaction_id, COALESCE(t.name, ''),
		COALESCE(d.description, s.description), s.start_timestamp, s.duration_ms
		FROM spans s
		LEFT JOIN transactions t ON t.id = s.transaction_id
		LEFT JOIN span_descriptions d ON d.id = s.description_id
		WHERE s.project_id = ? AND s.query_hash = ? AND s.timestamp >= ?
		ORDER BY s.duration_ms DESC LIMIT ?`,
		projectID, hash, since.UTC().Format(time.RFC3339Nano), querySlowCallLimit)
	if err != nil {
		return out, err
	}
	defer callRows.Close()
	for callRows.Next() {
		var c SlowQueryCall
		if err := callRows.Scan(&c.TraceID, &c.TransactionID, &c.Endpoint, &c.Description, &c.Start, &c.DurationMS); err != nil {
			return out, err
		}
		out.SlowestCalls = append(out.SlowestCalls, c)
	}
	return out, callRows.Err()
}

type timeInterval struct{ start, end time.Time }

func (a timeInterval) overlaps(b timeInterval) bool {
	return a.start.Before(b.end) && b.start.Before(a.end)
}

// mergeIntervals returns disjoint intervals sorted by start, so overlapping
// spans are counted once.
func mergeIntervals(in []timeInterval) []timeInterval {
	if len(in) == 0 {
		return nil
	}
	sort.Slice(in, func(i, j int) bool {
		if in[i].start.Equal(in[j].start) {
			return in[i].end.Before(in[j].end)
		}
		return in[i].start.Before(in[j].start)
	})
	out := make([]timeInterval, 0, len(in))
	cur := in[0]
	for _, next := range in[1:] {
		if next.start.Before(cur.end) || next.start.Equal(cur.end) {
			if next.end.After(cur.end) {
				cur.end = next.end
			}
			continue
		}
		out = append(out, cur)
		cur = next
	}
	return append(out, cur)
}

func intervalsMS(in []timeInterval) float64 {
	total := 0.0
	for _, iv := range in {
		if d := iv.end.Sub(iv.start).Seconds() * 1000; d > 0 {
			total += d
		}
	}
	return total
}

// subtractIntervals removes covered ranges from base. Covered must be
// disjoint and sorted, which mergeIntervals guarantees.
func subtractIntervals(base, covered []timeInterval) []timeInterval {
	out := make([]timeInterval, 0, len(base))
	for _, iv := range base {
		parts := []timeInterval{iv}
		for _, cut := range covered {
			next := make([]timeInterval, 0, len(parts)+1)
			for _, part := range parts {
				if !part.overlaps(cut) {
					next = append(next, part)
					continue
				}
				if part.start.Before(cut.start) {
					next = append(next, timeInterval{part.start, cut.start})
				}
				if cut.end.Before(part.end) {
					next = append(next, timeInterval{cut.end, part.end})
				}
			}
			parts = next
		}
		out = append(out, parts...)
	}
	return out
}

// EndpointTimes breaks recent transactions down into DB, outgoing HTTP and
// app time. It reads a bounded set of recent transactions and their spans via
// indexes; overlapping spans are merged before summing so no millisecond is
// counted twice. Sampled is true when more transactions existed than were read.
func (s *Store) EndpointTimes(projectID int64, since time.Time, limit int, filter TxnFilter, ascending bool) ([]EndpointTime, bool, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	sinceStr := since.UTC().Format(time.RFC3339Nano)
	clause, clauseArgs := filter.where()
	baseArgs := append([]any{projectID, sinceStr}, clauseArgs...)
	rows, err := s.db.Query(`SELECT `+transactionColumns+` FROM transactions
		WHERE project_id = ? AND timestamp >= ?`+clause+` ORDER BY timestamp DESC, id DESC LIMIT ?`,
		append(baseArgs, EndpointTimeMaxTxns)...)
	if err != nil {
		return nil, false, err
	}
	txns := []Transaction{}
	for rows.Next() {
		t, err := scanTransaction(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		txns = append(txns, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	var available int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM transactions
		WHERE project_id = ? AND timestamp >= ?`+clause+` LIMIT ?)`,
		append(baseArgs, EndpointTimeMaxTxns+1)...).Scan(&available); err != nil {
		return nil, false, err
	}
	sampled := available > EndpointTimeMaxTxns
	if len(txns) == 0 {
		return []EndpointTime{}, sampled, nil
	}
	ids := make([]any, 0, len(txns))
	for _, t := range txns {
		ids = append(ids, t.ID)
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	args = append(args, EndpointTimeMaxSpans)
	spanRows, err := s.db.Query(`SELECT transaction_id, op, start_timestamp, duration_ms
		FROM spans WHERE transaction_id IN (`+strings.Join(placeholders, ",")+`)
		ORDER BY transaction_id, start_timestamp LIMIT ?`, args...)
	if err != nil {
		return nil, false, err
	}
	type spanTime struct {
		txnID    int64
		interval timeInterval
		isDB     bool
		isHTTP   bool
	}
	spans := make([]spanTime, 0, len(txns))
	for spanRows.Next() {
		var txnID int64
		var op, startStr string
		var duration float64
		if err := spanRows.Scan(&txnID, &op, &startStr, &duration); err != nil {
			spanRows.Close()
			return nil, false, err
		}
		start, err := time.Parse(time.RFC3339Nano, startStr)
		if err != nil || duration <= 0 {
			continue
		}
		spans = append(spans, spanTime{
			txnID:    txnID,
			interval: timeInterval{start, start.Add(time.Duration(duration * float64(time.Millisecond)))},
			isDB:     IsDatabaseOp(op), isHTTP: IsOutgoingHTTPOp(op),
		})
	}
	spanRows.Close()
	if err := spanRows.Err(); err != nil {
		return nil, false, err
	}
	grouped := make(map[int64][]spanTime, len(txns))
	for _, sp := range spans {
		grouped[sp.txnID] = append(grouped[sp.txnID], sp)
	}

	byEndpoint := make(map[string]*EndpointTime, len(txns))
	for _, t := range txns {
		e := byEndpoint[t.Name]
		if e == nil {
			name := t.Name
			if name == "" {
				name = "<unlabeled transaction>"
			}
			e = &EndpointTime{Name: name}
			byEndpoint[t.Name] = e
		}
		e.Count++
		e.TotalMS += t.DurationMS
		var db, http []timeInterval
		for _, sp := range grouped[t.ID] {
			if sp.isDB {
				db = append(db, sp.interval)
			} else if sp.isHTTP {
				http = append(http, sp.interval)
			}
		}
		dbMerged := mergeIntervals(db)
		dbMS := intervalsMS(dbMerged)
		httpMS := intervalsMS(mergeIntervals(subtractIntervals(http, dbMerged)))
		// Other spans (cache, rendering, ...) are app code: only the union
		// of DB and outgoing HTTP is subtracted, so the three parts add up
		// to the transaction duration.
		busyMS := intervalsMS(mergeIntervals(append(append([]timeInterval{}, db...), http...)))
		appMS := t.DurationMS - busyMS
		if appMS < 0 {
			appMS = 0
		}
		e.DBMS += dbMS
		e.HTTPMS += httpMS
		e.AppMS += appMS
	}

	out := make([]EndpointTime, 0, len(byEndpoint))
	for _, e := range byEndpoint {
		if e.Count > 0 {
			e.AvgMS = e.TotalMS / float64(e.Count)
			e.AvgDBMS = e.DBMS / float64(e.Count)
			e.AvgHTTPMS = e.HTTPMS / float64(e.Count)
			e.AvgAppMS = e.AppMS / float64(e.Count)
		}
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AvgMS == out[j].AvgMS {
			return out[i].Name < out[j].Name
		}
		if ascending {
			return out[i].AvgMS < out[j].AvgMS
		}
		return out[i].AvgMS > out[j].AvgMS
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, sampled, nil
}

// SweepQueryRollups drops rollups whose buckets age out with the spans they
// summarize. Retention sweeps call it with the same cutoff they delete
// transactions at, so the rollups never outlive the traces they summarize.
func (s *Store) SweepQueryRollups(projectID int64, cutoff time.Time) error {
	return s.sweepQueryRollups(projectID, cutoff)
}

// sweepQueryRollups drops rollups whose buckets age out with the spans they
// summarize. Called from the retention sweep after transactions are deleted.
func (s *Store) sweepQueryRollups(projectID int64, cutoff time.Time) error {
	bucket := cutoff.UTC().Format("2006-01-02")
	if _, err := s.db.Exec(`DELETE FROM query_stats WHERE project_id = ? AND bucket < ?`, projectID, bucket); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM query_endpoints WHERE project_id = ? AND bucket < ?`, projectID, bucket); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM query_shapes WHERE project_id = ? AND NOT EXISTS
		(SELECT 1 FROM query_stats WHERE query_stats.project_id = query_shapes.project_id AND query_stats.hash = query_shapes.hash)`, projectID); err != nil {
		return err
	}
	return nil
}

// QuerySortParam keeps the sort keyword to a small, known set before it is
// interpolated into ORDER BY.
func QuerySortParam(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "runs", "avg", "slowest":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "total"
	}
}

// clampQueryEndpoint bounds an endpoint label stored in rollups.
func clampQueryEndpoint(name string) string {
	if name == "" {
		return "<unlabeled transaction>"
	}
	if len(name) > maxDescriptionLen {
		return name[:maxDescriptionLen] + "…"
	}
	return name
}
