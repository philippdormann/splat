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
	"github.com/philippdormann/splat/internal/tracemetrics"
)

// --- application metrics (project-scoped reads) & metric monitors ---

// metricProject resolves project access for a metrics route. Reads use
// the same scoping as logs/traces: anyone who can read the project may
// read its metrics; everyone else gets 404.
func (s *Server) metricProject(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if s.TraceMetrics == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "metrics not configured")
		return 0, false
	}
	return id, true
}

// metricPeriod resolves the ?period= preset (default 24h, longest 90d).
func metricPeriod(r *http.Request) (string, time.Time, time.Time) {
	raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("period")))
	dur, ok := tracmetrics.PeriodDuration(raw)
	period := raw
	if !ok {
		dur = 24 * time.Hour
		period = "24h"
	}
	now := time.Now().UTC()
	return period, now.Add(-dur), now
}

// metricIdentity reads name/type/unit selectors from the query. The
// metric is identified by name+type+unit: unit present (even empty)
// matches that exact unit; any_unit=true (or no unit at all) matches
// every unit.
func metricIdentity(q url.Values) tracmetrics.Identity {
	anyUnit := q.Get("any_unit") == "true" || q.Get("anyUnit") == "true" || !q.Has("unit")
	return tracmetrics.Identity{
		Name:    strings.TrimSpace(q.Get("name")),
		Type:    strings.ToLower(strings.TrimSpace(q.Get("type"))),
		Unit:    q.Get("unit"),
		AnyUnit: anyUnit,
	}
}

func metricAggregates(q url.Values) []string {
	out := []string{}
	for _, raw := range append(q["aggregate"], q["aggregates"]...) {
		for _, part := range strings.Split(raw, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func metricQuery(r *http.Request) tracmetrics.Query {
	q := r.URL.Query()
	_, since, until := metricPeriod(r)
	return tracmetrics.Query{
		Identity:     metricIdentity(q),
		Since:        since,
		Until:        until,
		Environments: queryValues(q, true, "environment", "env"),
		Attributes:   strings.Join(queryValues(q, false, attrFilterNames...), " "),
		GroupBy:      strings.TrimSpace(q.Get("group_by")),
	}
}

// metricWriteError maps store errors to HTTP statuses: validation and
// malformed attribute filters are 400, everything else is logged 500.
func (s *Server) metricWriteError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, logs.ErrInvalidFilter) || errors.Is(err, tracmetrics.ErrInvalidAggregate) {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	if errors.Is(err, tracmetrics.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	// Validation errors from identity/aggregate checks carry plain
	// messages; the store only returns them for bad client input.
	msg := err.Error()
	if strings.Contains(msg, "required") || strings.Contains(msg, "unknown metric") || strings.Contains(msg, "not an aggregate") {
		writeAPIError(w, http.StatusBadRequest, msg)
		return
	}
	s.Logger.Error("project metrics", "error", err, "path", r.URL.Path)
	writeAPIError(w, http.StatusInternalServerError, "internal error")
}

func sampleJSON(smp tracmetrics.Sample) map[string]any {
	var attrs any
	if smp.Attributes == "" || json.Unmarshal([]byte(smp.Attributes), &attrs) != nil {
		attrs = map[string]any{}
	}
	return map[string]any{
		"id":          smp.ID,
		"projectId":   smp.ProjectID,
		"name":        smp.Name,
		"type":        smp.Type,
		"unit":        smp.Unit,
		"value":       smp.Value,
		"weight":      smp.Weight,
		"traceId":     smp.TraceID,
		"spanId":      smp.SpanID,
		"environment": smp.Environment,
		"release":     smp.Release,
		"attributes":  attrs,
		"timestamp":   smp.Timestamp.UTC().Format(time.RFC3339Nano),
	}
}

// apiProjectMetricsList lists one project's metrics in the window.
func (s *Server) apiProjectMetricsList(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	period, since, until := metricPeriod(r)
	envs := queryValues(r.URL.Query(), true, "environment", "env")
	list, err := s.TraceMetrics.List(id, since, until, envs)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"period": period, "items": list})
}

// apiProjectMetricsOverview serves the window-against-previous figures
// and per-metric trends.
func (s *Server) apiProjectMetricsOverview(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	period, since, until := metricPeriod(r)
	envs := queryValues(r.URL.Query(), true, "environment", "env")
	ov, err := s.TraceMetrics.Overview(id, since, until, envs)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	out := map[string]any{
		"period":          period,
		"intervalSeconds": ov.IntervalSeconds,
		"current":         ov.Current,
		"previous":        ov.Previous,
		"series":          ov.Series,
		"trends":          ov.Trends,
		"trendsTruncated": ov.TrendsTruncated,
		"environments":    envs,
	}
	writeJSON(w, http.StatusOK, out)
}

// apiProjectMetricsTimeseries serves one metric's bucketed aggregates.
func (s *Server) apiProjectMetricsTimeseries(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	q := metricQuery(r)
	ts, err := s.TraceMetrics.Timeseries(id, q, metricAggregates(r.URL.Query()))
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	period, _, _ := metricPeriod(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"period":          period,
		"name":            q.Name,
		"type":            q.Type,
		"unit":            q.Unit,
		"anyUnit":         q.AnyUnit,
		"intervalSeconds": ts.IntervalSeconds,
		"buckets":         ts.Buckets,
		"series":          ts.Series,
		"sampled":         ts.Sampled,
		"groupTruncated":  ts.GroupTruncated,
	})
}

// apiProjectMetricsAggregates serves one metric's whole-window aggregates.
func (s *Server) apiProjectMetricsAggregates(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	q := metricQuery(r)
	agg, err := s.TraceMetrics.Aggregates(id, q, metricAggregates(r.URL.Query()))
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, agg)
}

// apiProjectMetricsSamples lists one metric's samples with capped totals.
func (s *Server) apiProjectMetricsSamples(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	q := metricQuery(r)
	limit, offset := listPage(r)
	items, count, err := s.TraceMetrics.Samples(id, q, strings.TrimSpace(r.URL.Query().Get("sort")), limit, offset)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, smp := range items {
		out = append(out, sampleJSON(smp))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": out, "total_count": count.Total, "total_capped": count.Capped,
	})
}

// apiProjectMetricsAttributes lists a metric's attribute keys and environments.
func (s *Server) apiProjectMetricsAttributes(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	qv := r.URL.Query()
	_, since, until := metricPeriod(r)
	attrs, envs, err := s.TraceMetrics.Attributes(id, metricIdentity(qv), since, until)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attributes": attrs, "environments": envs})
}

// apiProjectMetricSample opens one sample with what else its trace holds.
func (s *Server) apiProjectMetricSample(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	sampleID, err := strconv.ParseInt(r.PathValue("sampleId"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	smp, err := s.TraceMetrics.SampleByID(id, sampleID)
	if err != nil {
		if errors.Is(err, tracmetrics.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		s.metricWriteError(w, r, err)
		return
	}
	trace := map[string]any{
		"traceId": smp.TraceID,
		"errors":  []any{},
		"logs":    []any{},
		"spans":   []any{},
		"metrics": []any{},
	}
	if smp.TraceID != "" {
		if errs, total, err := s.Events.ListByTrace(id, smp.TraceID, 50); err == nil {
			list := make([]map[string]any, 0, len(errs))
			for _, e := range errs {
				list = append(list, map[string]any{
					"eventId": e.EventID, "issueId": e.IssueID, "title": e.Title,
					"level": e.Level, "environment": e.Environment,
					"timestamp": e.Timestamp.UTC().Format(time.RFC3339Nano),
				})
			}
			trace["errors"] = list
			trace["errorCount"] = total
			trace["errorCountCapped"] = total > 1000
		}
		if s.Logs != nil {
			if entries, err := s.Logs.List(id, logs.Filter{TraceID: smp.TraceID, Limit: 200}); err == nil {
				list := make([]map[string]any, 0, len(entries))
				for _, e := range entries {
					list = append(list, logJSON(e))
				}
				trace["logs"] = list
				trace["logCount"] = len(list)
			}
		}
		if s.Traces != nil {
			if txns, spans, err := s.Traces.Trace(id, smp.TraceID); err == nil {
				txnList := make([]map[string]any, 0, len(txns))
				for _, t := range txns {
					txnList = append(txnList, traceTxnJSON(t))
				}
				spanList := make([]map[string]any, 0, len(spans))
				for _, sp := range spans {
					spanList = append(spanList, traceSpanJSON(sp))
				}
				trace["transactions"] = txnList
				trace["spans"] = spanList
				trace["spanCount"] = len(spans)
			}
		}
		if others, err := s.TraceMetrics.SamplesByTrace(id, smp.TraceID, 50); err == nil {
			list := make([]map[string]any, 0, len(others))
			for _, o := range others {
				list = append(list, sampleJSON(o))
			}
			trace["metrics"] = list
		}
		if n, err := s.TraceMetrics.CountByTrace(id, smp.TraceID); err == nil {
			trace["metricCount"] = n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sample": sampleJSON(smp), "trace": trace})
}

// --- metric monitors ---
//
// Reads follow the project scope like other project data. Create,
// update and delete are instance-admin only, the same bar as alert
// rules (requireInstance at the route).

func (s *Server) apiProjectMetricMonitorsList(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	list, err := s.TraceMetrics.ListMonitors(id)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) apiProjectMetricMonitorsCreate(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	var in tracmetrics.MonitorInput
	if !decodeJSON(r, &in) {
		writeAPIError(w, http.StatusBadRequest, "invalid monitor")
		return
	}
	m, err := s.TraceMetrics.CreateMonitor(r.Context(), id, in)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func metricMonitorID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("monitorId"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

func (s *Server) apiProjectMetricMonitorGet(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	monitorID, ok := metricMonitorID(w, r)
	if !ok {
		return
	}
	m, err := s.TraceMetrics.GetMonitor(id, monitorID)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) apiProjectMetricMonitorUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	monitorID, ok := metricMonitorID(w, r)
	if !ok {
		return
	}
	var in tracmetrics.MonitorInput
	if !decodeJSON(r, &in) {
		writeAPIError(w, http.StatusBadRequest, "invalid monitor")
		return
	}
	m, err := s.TraceMetrics.UpdateMonitor(r.Context(), id, monitorID, in)
	if err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) apiProjectMetricMonitorDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.metricProject(w, r)
	if !ok {
		return
	}
	monitorID, ok := metricMonitorID(w, r)
	if !ok {
		return
	}
	if err := s.TraceMetrics.DeleteMonitor(r.Context(), id, monitorID); err != nil {
		s.metricWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
