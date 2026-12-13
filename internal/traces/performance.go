package traces

import (
	"database/sql"
	"strings"
	"time"
)

// PerformanceBucket is one time bucket of transaction throughput.
type PerformanceBucket struct {
	Bucket   string `json:"bucket"`
	Count    int64  `json:"count"`
	Failures int64  `json:"failures"`
}

// PerformanceByName is the throughput/failure rollup for one transaction name.
type PerformanceByName struct {
	Name        string  `json:"name"`
	Count       int64   `json:"count"`
	Failures    int64   `json:"failures"`
	FailureRate float64 `json:"failureRate"`
}

// PerformanceSummary aggregates transaction throughput and failure rate over a
// window. Percentiles live on the separate Latency endpoint; this one is about
// volume and reliability.
type PerformanceSummary struct {
	Count       int64               `json:"count"`
	Failures    int64               `json:"failures"`
	FailureRate float64             `json:"failureRate"`
	ByName      []PerformanceByName `json:"byName"`
	Timeseries  []PerformanceBucket `json:"timeseries"`
}

// TxnFilter narrows transaction rollups to a subset of environments
// and/or one transaction kind. Empty means no narrowing. Kind "web"
// keeps server-handled requests (root op http.server); "jobs" keeps
// background work (root op queue.*). Transactions stored before the
// root op was persisted have an empty op and match neither kind.
type TxnFilter struct {
	Environments []string
	Kind         string
}

// where returns an AND-clause fragment (possibly empty) plus its args,
// for appending to a transactions query that already filters by project
// and time.
func (f TxnFilter) where() (string, []any) {
	clause := ""
	var args []any
	if len(f.Environments) > 0 {
		placeholders := make([]string, len(f.Environments))
		for i, env := range f.Environments {
			placeholders[i] = "?"
			args = append(args, env)
		}
		clause += " AND environment IN (" + strings.Join(placeholders, ",") + ")"
	}
	switch f.Kind {
	case "web":
		clause += " AND op = 'http.server'"
	case "jobs":
		clause += " AND op LIKE 'queue.%'"
	}
	return clause, args
}

// OrderParam normalizes a sort-direction keyword; anything but "asc"
// is descending (the historical default).
func OrderParam(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "asc") {
		return "asc"
	}
	return "desc"
}

// failureCase is the SQL fragment counting a transaction as a failure.
const failureCase = `CASE WHEN COALESCE(status,'') <> '' AND LOWER(status) NOT IN ('ok','unknown') THEN 1 ELSE 0 END`

func bucketFormatFor(span time.Duration) string {
	switch {
	case span <= 2*time.Hour:
		return "%Y-%m-%d %H:%M"
	case span <= 2*24*time.Hour:
		return "%Y-%m-%d %H:00"
	default:
		return "%Y-%m-%d"
	}
}

func pgBucketFormatFor(span time.Duration) string {
	switch {
	case span <= 2*time.Hour:
		return "YYYY-MM-DD HH24:MI"
	case span <= 2*24*time.Hour:
		return "YYYY-MM-DD HH24:00"
	default:
		return "YYYY-MM-DD"
	}
}

// PerformanceBetween computes the same rollups over the half-open window
// [from, to). The API uses it for the current and the preceding window so
// both comparisons share one implementation and one indexed read path.
func (s *Store) PerformanceBetween(projectID int64, from, to time.Time, filter TxnFilter) (PerformanceSummary, error) {
	var out PerformanceSummary
	fromStr := from.UTC().Format(time.RFC3339Nano)
	toStr := to.UTC().Format(time.RFC3339Nano)
	window := to.Sub(from)
	clause, clauseArgs := filter.where()
	baseArgs := append([]any{projectID, fromStr, toStr}, clauseArgs...)

	// Overall counts.
	var failures sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(`+failureCase+`),0) FROM transactions WHERE project_id = ? AND timestamp >= ? AND timestamp < ?`+clause,
		baseArgs...).Scan(&out.Count, &failures); err != nil {
		return out, err
	}
	out.Failures = failures.Int64
	if out.Count > 0 {
		out.FailureRate = float64(out.Failures) / float64(out.Count)
	}

	// Per-name. Capped: transaction names can be high-cardinality (IDs in
	// routes), and the dashboard renders only the top few - an unbounded
	// GROUP BY would serialize thousands of rows twice per page load.
	rows, err := s.db.Query(`SELECT name, COUNT(*), COALESCE(SUM(`+failureCase+`),0) FROM transactions
		WHERE project_id = ? AND timestamp >= ? AND timestamp < ?`+clause+` GROUP BY name ORDER BY COUNT(*) DESC LIMIT 50`, baseArgs...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var n PerformanceByName
		var f sql.NullInt64
		if err := rows.Scan(&n.Name, &n.Count, &f); err != nil {
			return out, err
		}
		n.Failures = f.Int64
		if n.Count > 0 {
			n.FailureRate = float64(n.Failures) / float64(n.Count)
		}
		out.ByName = append(out.ByName, n)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}

	// Timeseries.
	if s.db.IsPostgres() {
		format := pgBucketFormatFor(window)
		r2, err := s.db.Query(`SELECT to_char((timestamp::timestamptz AT TIME ZONE 'UTC'), ?) AS bucket,
			COUNT(*) AS c, COALESCE(SUM(`+failureCase+`),0) AS f
			FROM transactions WHERE project_id = ? AND timestamp >= ? AND timestamp < ?`+clause+`
			GROUP BY bucket ORDER BY bucket`, append([]any{format}, baseArgs...)...)
		if err != nil {
			return out, err
		}
		defer r2.Close()
		for r2.Next() {
			var b PerformanceBucket
			var f sql.NullInt64
			if err := r2.Scan(&b.Bucket, &b.Count, &f); err != nil {
				return out, err
			}
			b.Failures = f.Int64
			out.Timeseries = append(out.Timeseries, b)
		}
		if err := r2.Err(); err != nil {
			return out, err
		}
	} else {
		format := bucketFormatFor(window)
		r2, err := s.db.Query(`SELECT strftime(?, timestamp) AS bucket,
			COUNT(*) AS c, COALESCE(SUM(`+failureCase+`),0) AS f
			FROM transactions WHERE project_id = ? AND timestamp >= ? AND timestamp < ?`+clause+`
			GROUP BY bucket ORDER BY bucket`, append([]any{format}, baseArgs...)...)
		if err != nil {
			return out, err
		}
		defer r2.Close()
		for r2.Next() {
			var b PerformanceBucket
			var f sql.NullInt64
			if err := r2.Scan(&b.Bucket, &b.Count, &f); err != nil {
				return out, err
			}
			b.Failures = f.Int64
			out.Timeseries = append(out.Timeseries, b)
		}
		if err := r2.Err(); err != nil {
			return out, err
		}
	}
	if out.ByName == nil {
		out.ByName = []PerformanceByName{}
	}
	if out.Timeseries == nil {
		out.Timeseries = []PerformanceBucket{}
	}
	return out, nil
}

// NPlusOneEntry is one detected repeated-query pattern within a transaction.
type NPlusOneEntry struct {
	TransactionID   int64  `json:"transactionId"`
	TransactionName string `json:"transactionName"`
	TraceID         string `json:"traceId"`
	Op              string `json:"op"`
	Description     string `json:"description"`
	Count           int64  `json:"count"`
}

// NPlusOne scans recent transactions of a project and returns those where the
// same span (op + description) repeats at least 3 times - the classic N+1
// query smell. Results are capped at limit.
func (s *Store) NPlusOne(projectID int64, since time.Time, limit int) ([]NPlusOneEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	sinceStr := since.UTC().Format(time.RFC3339Nano)

	// Aggregate spans per transaction.
	query := `SELECT s.transaction_id, s.op, COALESCE(d.description, s.description) AS desc, COUNT(*) AS c
		FROM spans s LEFT JOIN span_descriptions d ON d.id = s.description_id
		WHERE s.project_id = ? AND s.timestamp >= ?
		GROUP BY s.transaction_id, s.op, desc
		HAVING COUNT(*) >= 3
		ORDER BY c DESC LIMIT ?`
	rows, err := s.db.Query(query, projectID, sinceStr, 1000)
	if err != nil {
		return nil, err
	}
	type agg struct {
		txnID int64
		op    string
		desc  string
		count int64
	}
	var aggs []agg
	for rows.Next() {
		var a agg
		if err := rows.Scan(&a.txnID, &a.op, &a.desc, &a.count); err != nil {
			rows.Close()
			return nil, err
		}
		aggs = append(aggs, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(aggs) == 0 {
		return []NPlusOneEntry{}, nil
	}

	// Fetch transaction details for the affected transactions.
	ids := make([]any, 0, len(aggs))
	seen := map[int64]bool{}
	for _, a := range aggs {
		if !seen[a.txnID] {
			seen[a.txnID] = true
			ids = append(ids, a.txnID)
		}
	}
	// Build a lookup of transaction id -> (name, trace_id), in chunks so
	// a long aggregate never becomes one giant IN list.
	details := map[int64]struct{ name, traceID string }{}
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		placeholders := make([]string, len(chunk))
		for i := range chunk {
			placeholders[i] = "?"
		}
		q := `SELECT id, name, trace_id FROM transactions WHERE project_id = ? AND id IN (` + strings.Join(placeholders, ",") + `)`
		args := append([]any{projectID}, chunk...)
		drows, err := s.db.Query(q, args...)
		if err != nil {
			return nil, err
		}
		for drows.Next() {
			var id int64
			var name, traceID string
			if err := drows.Scan(&id, &name, &traceID); err != nil {
				drows.Close()
				return nil, err
			}
			details[id] = struct{ name, traceID string }{name, traceID}
		}
		err = drows.Err()
		drows.Close()
		if err != nil {
			return nil, err
		}
	}

	out := []NPlusOneEntry{}
	for _, a := range aggs {
		d := details[a.txnID]
		out = append(out, NPlusOneEntry{
			TransactionID:   a.txnID,
			TransactionName: d.name,
			TraceID:         d.traceID,
			Op:              a.op,
			Description:     a.desc,
			Count:           a.count,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
