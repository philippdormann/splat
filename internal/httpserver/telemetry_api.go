package httpserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/traces"
)

// --- logs & traces (project-scoped reads) ---

func logJSON(e logs.Entry) map[string]any {
	var attrs any
	if e.Attributes == "" || json.Unmarshal([]byte(e.Attributes), &attrs) != nil {
		attrs = map[string]any{}
	}
	return map[string]any{
		"id": e.ID, "timestamp": e.Timestamp.UTC().Format(time.RFC3339Nano),
		"level": e.Level, "message": e.Message,
		"traceId": e.TraceID, "spanId": e.SpanID,
		"release": e.Release, "environment": e.Environment,
		"attributes": attrs,
	}
}

func (s *Server) apiProjectLogs(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Logs == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "logs not configured")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	entries, err := s.Logs.List(id, logs.Filter{
		Levels:       queryValues(q, true, "level"),
		Environments: queryValues(q, true, "environment", "env"),
		TraceIDs:     queryValues(q, true, "trace", "trace_id"),
		Queries:      queryValues(q, false, "q"),
		Attributes:   strings.Join(queryValues(q, false, attrFilterNames...), " "),
		Limit:        limit,
		Offset:       offset,
	})
	if err != nil {
		if errors.Is(err, logs.ErrInvalidFilter) {
			writeAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		s.Logger.Error("project logs", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, logJSON(e))
	}
	writeJSON(w, http.StatusOK, out)
}

// attrFilterNames are the parameter names accepted for an attribute filter
// expression. Aliases stay accepted so older links and saved views still work.
var attrFilterNames = []string{
	"attributes", "attribute", "attrs", "attr", "filter",
	"attributes_filter", "attribute_filter", "attrs_filter", "attr_filter",
	"attributes_filters", "attribute_filters", "attrs_filters", "attr_filters",
	"attributes_query", "attribute_query", "attrs_query", "attr_query",
	"attributes_expression", "attribute_expression", "attrs_expression", "attr_expression",
	"attributesFilter", "attributeFilter", "attrsFilter", "attrFilter",
}

// queryValues collects every value of the named parameters. Repeated
// parameters always mean additional values; splitCommas also expands
// comma-separated ones. Attribute expressions keep their commas because
// key:a,b is part of their syntax.
func queryValues(q url.Values, splitCommas bool, names ...string) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, name := range names {
		for _, value := range q[name] {
			if splitCommas {
				for _, part := range strings.Split(value, ",") {
					add(part)
				}
			} else {
				add(value)
			}
		}
	}
	return out
}

func traceTxnJSON(t traces.Transaction) map[string]any {
	return map[string]any{
		"id": t.ID, "eventId": t.EventID, "name": t.Name,
		"traceId": t.TraceID, "spanId": t.SpanID, "status": t.Status,
		"platform": t.Platform, "release": t.Release, "environment": t.Environment,
		"start":      t.Start.UTC().Format(time.RFC3339Nano),
		"end":        t.End.UTC().Format(time.RFC3339Nano),
		"durationMs": t.DurationMS, "spanCount": t.SpanCount,
	}
}

func traceSpanJSON(sp traces.Span) map[string]any {
	return map[string]any{
		"id": sp.ID, "traceId": sp.TraceID, "spanId": sp.SpanID,
		"parentSpanId": sp.ParentSpanID, "op": sp.Op, "description": sp.Description,
		"status":     sp.Status,
		"start":      sp.Start.UTC().Format(time.RFC3339Nano),
		"end":        sp.End.UTC().Format(time.RFC3339Nano),
		"durationMs": sp.DurationMS,
	}
}

// performancePeriod bounds performance list reads. 90d is the default and
// the ceiling: "all" and unrecognised values collapse to it, so an old
// link/saved view can never trigger an unbounded scan. Detail lookups (a
// transaction by id, a whole trace by trace id) intentionally ignore it.
func performancePeriod(r *http.Request) (string, time.Time) {
	period := r.URL.Query().Get("period")
	days := 90
	switch period {
	case "1d":
		days = 1
	case "7d":
		days = 7
	case "30d":
		days = 30
	default:
		period = "90d"
	}
	return period, time.Now().Add(-time.Duration(days) * 24 * time.Hour)
}

// perfFilter reads the shared Performance narrowing parameters:
// ?environment= accepts a comma-separated list (repeatable) and
// ?kind=web|jobs narrows to server-handled requests or background
// jobs by root operation. Unknown kinds are ignored (no narrowing).
func perfFilter(r *http.Request) traces.TxnFilter {
	var envs []string
	seen := map[string]bool{}
	for _, raw := range r.URL.Query()["environment"] {
		for _, env := range strings.Split(raw, ",") {
			env = strings.TrimSpace(env)
			if env == "" || seen[env] {
				continue
			}
			seen[env] = true
			envs = append(envs, env)
		}
	}
	kind := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("kind")))
	if kind != "web" && kind != "jobs" {
		kind = ""
	}
	return traces.TxnFilter{Environments: envs, Kind: kind}
}

// perfOrder reads the shared ?order=asc|desc sort direction.
func perfOrder(r *http.Request) string {
	return traces.OrderParam(r.URL.Query().Get("order"))
}

// listPage reads the shared pagination query parameters. Non-numeric or
// negative values fall back to the store's defaults.
func listPage(r *http.Request) (limit, offset int) {
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func (s *Server) apiProjectTraces(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	_, since := performancePeriod(r)
	limit, offset := listPage(r)
	q := r.URL.Query()
	// Invalid or negative durations are ignored rather than failing the
	// whole list: the store treats 0 as "no floor".
	minDuration, _ := strconv.ParseFloat(strings.TrimSpace(q.Get("min_duration_ms")), 64)
	if minDuration < 0 {
		minDuration = 0
	}
	search := strings.TrimSpace(q.Get("q"))
	if search == "" {
		search = strings.TrimSpace(q.Get("query"))
	}
	txns, count, err := s.Traces.ListTransactions(id, limit, offset, since, traces.TransactionFilter{
		Name:          strings.TrimSpace(q.Get("name")),
		Query:         search,
		Release:       strings.TrimSpace(q.Get("release")),
		Environments:  queryValues(q, true, "environment", "env"),
		Status:        strings.ToLower(strings.TrimSpace(q.Get("status"))),
		MinDurationMS: minDuration,
		Sort:          strings.ToLower(strings.TrimSpace(q.Get("sort"))),
	})
	if err != nil {
		s.Logger.Error("project traces", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(txns))
	for _, t := range txns {
		out = append(out, traceTxnJSON(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": out, "total_count": count.Total, "total_capped": count.Capped,
	})
}

// apiProjectSpans lists spans in the trailing performance window. A
// trace_id filter reads that trace in full, regardless of age, so opening
// an old trace from a list or a link still shows its whole waterfall.
// total_count stops at traces.ListCountCap and total_capped marks it as a
// lower bound; clients page until a short page arrives.
func (s *Server) apiProjectSpans(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	_, since := performancePeriod(r)
	limit, offset := listPage(r)
	spans, count, err := s.Traces.ListSpans(id,
		strings.TrimSpace(r.URL.Query().Get("trace_id")), since, limit, offset)
	if err != nil {
		s.Logger.Error("project spans", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(spans))
	for _, sp := range spans {
		out = append(out, traceSpanJSON(sp))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": out, "total_count": count.Total, "total_capped": count.Capped,
	})
}

// apiProjectTransaction serves one transaction by id with no age limit.
func (s *Server) apiProjectTransaction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	txnID, err := strconv.ParseInt(r.PathValue("txnId"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	txn, err := s.Traces.ByID(id, txnID)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, traceTxnJSON(txn))
}

// apiProjectLatency serves percentile rollups of stored transaction
// durations for the overview Latency card: overall p50/p75/p95/p99 plus
// per-name p50/p95. These are percentiles of the SDK-sampled
// transactions Splat stored, not of all requests - hence the count and
// sampled flag so the UI can qualify small samples.
func (s *Server) apiProjectLatency(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := overviewPeriod(r)
	filter := perfFilter(r)
	sum, err := s.Traces.Latency(id, since, filter)
	if err != nil {
		s.Logger.Error("project latency", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	byName := make([]map[string]any, 0, len(sum.ByName))
	for _, n := range sum.ByName {
		byName = append(byName, map[string]any{
			"name": n.Name, "count": n.Count, "p50": n.P50, "p95": n.P95,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period": period, "count": sum.Count,
		"p50": sum.P50, "p75": sum.P75, "p95": sum.P95, "p99": sum.P99,
		"sampled": sum.Sampled, "byName": byName, "nameTruncated": sum.NameTrunc,
		"environments": filter.Environments, "kind": filter.Kind,
	})
}

// apiProjectPerformance serves throughput and failure-rate rollups of stored
// transactions for the overview Performance card.
func (s *Server) apiProjectPerformance(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := overviewPeriod(r)
	filter := perfFilter(r)
	now := time.Now()
	sum, err := s.Traces.PerformanceBetween(id, since, now, filter)
	if err != nil {
		s.Logger.Error("project performance", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The preceding window has the same length, so a rise in volume or
	// failures is never an artifact of comparing different period lengths.
	prevWindow := now.Sub(since)
	prev, err := s.Traces.PerformanceBetween(id, since.Add(-prevWindow), since, filter)
	if err != nil {
		s.Logger.Error("project performance previous window", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	byName := make([]map[string]any, 0, len(sum.ByName))
	for _, n := range sum.ByName {
		byName = append(byName, map[string]any{
			"name": n.Name, "count": n.Count, "failures": n.Failures, "failureRate": n.FailureRate,
		})
	}
	ts := make([]map[string]any, 0, len(sum.Timeseries))
	for _, b := range sum.Timeseries {
		ts = append(ts, map[string]any{"bucket": b.Bucket, "count": b.Count, "failures": b.Failures})
	}
	// Slowest queries by total time lead the overview. Rollups carry no
	// environment/kind dimension, so this strip is project-wide even
	// when the transaction figures above are narrowed.
	slowest := []map[string]any{}
	if qrows, _, qerr := s.Traces.Queries(id, since, "total", "desc", 5, 0); qerr != nil {
		s.Logger.Error("project performance slowest queries", "error", qerr)
	} else {
		for _, q := range qrows {
			slowest = append(slowest, map[string]any{
				"hash": q.Hash, "shape": q.Shape, "runs": q.Runs,
				"totalMs": q.TotalMS, "avgMs": q.AvgMS, "slowestMs": q.SlowestMS,
				"lastSeen": q.LastSeen,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period": period, "count": sum.Count, "failures": sum.Failures,
		"failureRate": sum.FailureRate, "byName": byName, "timeseries": ts,
		"slowestQueries": slowest,
		"environments":   filter.Environments, "kind": filter.Kind,
		"previous": map[string]any{
			"count": prev.Count, "failures": prev.Failures, "failureRate": prev.FailureRate,
		},
	})
}

// apiProjectQueries ranks normalized database statements in the performance
// window. Rollups are read instead of spans, so the cost does not grow with
// the number of stored spans.
func (s *Server) apiProjectQueries(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := performancePeriod(r)
	sortBy := traces.QuerySortParam(r.URL.Query().Get("sort"))
	order := perfOrder(r)
	limit, offset := listPage(r)
	rows, count, err := s.Traces.Queries(id, since, sortBy, order, limit, offset)
	if err != nil {
		s.Logger.Error("project queries", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, q := range rows {
		out = append(out, map[string]any{
			"hash": q.Hash, "shape": q.Shape, "runs": q.Runs,
			"totalMs": q.TotalMS, "avgMs": q.AvgMS, "slowestMs": q.SlowestMS,
			"lastSeen": q.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period": period, "sort": sortBy, "order": order, "items": out,
		"total_count": count.Total, "total_capped": count.Capped,
	})
}

// apiProjectQueryDetail opens one fingerprint: its daily trend, the endpoints
// running it and its slowest executions, all bounded by the window.
func (s *Server) apiProjectQueryDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	_, since := performancePeriod(r)
	detail, err := s.Traces.QueryDetail(id, strings.ToLower(strings.TrimSpace(r.PathValue("hash"))), since)
	if errors.Is(err, traces.ErrQueryNotFound) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		s.Logger.Error("project query detail", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// apiProjectEndpointTimes serves an additive DB / outgoing HTTP / app time
// breakdown for the busiest endpoints. Only a bounded set of recent
// transactions is read, and overlapping spans are counted once.
func (s *Server) apiProjectEndpointTimes(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := overviewPeriod(r)
	order := perfOrder(r)
	rows, sampled, err := s.Traces.EndpointTimes(id, since, 10, perfFilter(r), order == "asc")
	if err != nil {
		s.Logger.Error("project endpoint times", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period": period, "items": rows, "sampled": sampled, "order": order,
	})
}

// apiProjectNPlusOne lists detected N+1 query patterns in recent transactions.
func (s *Server) apiProjectNPlusOne(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := overviewPeriod(r)
	entries, err := s.Traces.NPlusOne(id, since, 50)
	if err != nil {
		s.Logger.Error("project n+1", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"transactionId": e.TransactionID, "transactionName": e.TransactionName,
			"traceId": e.TraceID, "op": e.Op, "description": e.Description, "count": e.Count,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"period": period, "items": out})
}

// apiProjectWebVitals serves p75 of each Core Web Vital from stored
// transactions that reported them.
func (s *Server) apiProjectWebVitals(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	period, since := overviewPeriod(r)
	sum, err := s.Traces.WebVitals(id, since)
	if err != nil {
		s.Logger.Error("project web vitals", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"period": period, "count": sum.Count,
		"lcpP75": sum.LCP, "inpP75": sum.INP, "clsP75": sum.CLS,
		"fcpP75": sum.FCP, "ttfbP75": sum.TTFB,
	})
}

func (s *Server) apiProjectTraceDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Traces == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "traces not configured")
		return
	}
	traceID := strings.TrimSpace(r.PathValue("traceId"))
	if traceID == "" {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	txns, spans, err := s.Traces.Trace(id, traceID)
	if err != nil {
		s.Logger.Error("project trace detail", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if len(txns) == 0 {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	txnJSON := make([]map[string]any, 0, len(txns))
	for _, t := range txns {
		txnJSON = append(txnJSON, traceTxnJSON(t))
	}
	spanJSON := make([]map[string]any, 0, len(spans))
	for _, sp := range spans {
		spanJSON = append(spanJSON, traceSpanJSON(sp))
	}
	// Logs sharing the trace id ride along: one call renders the trace's
	// spans and the log lines the SDK emitted inside them.
	logList := []map[string]any{}
	if s.Logs != nil {
		if entries, err := s.Logs.List(id, logs.Filter{TraceID: traceID, Limit: 200}); err == nil {
			for _, e := range entries {
				logList = append(logList, logJSON(e))
			}
		}
	}
	// Metrics recorded inside this trace ride along too, so a trace
	// shows its counters/gauges/distributions next to spans and logs.
	metricList := []map[string]any{}
	if s.TraceMetrics != nil {
		if samples, err := s.TraceMetrics.SamplesByTrace(id, traceID, 200); err == nil {
			for _, smp := range samples {
				metricList = append(metricList, sampleJSON(smp))
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"traceId": traceID, "transactions": txnJSON, "spans": spanJSON, "logs": logList, "metrics": metricList,
		// summary duplicates the span walk server-side (db counts by
		// op+description, the >=3 repeated subset, per-procedure splits)
		// so MCP callers need not count ~120 raw spans themselves.
		"summary": traceSpanSummary(txns, spans),
	})
}
