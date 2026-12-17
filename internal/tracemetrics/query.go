package tracmetrics

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

// Identity names one metric: name + type + unit together, as Sentry
// keeps them (the same name sent in two units is two metrics). AnyUnit
// matches every unit; otherwise Unit matches exactly ("" = the samples
// sent without a unit).
type Identity struct {
	Name    string
	Type    string
	Unit    string
	AnyUnit bool
}

func (id Identity) validate() error {
	if strings.TrimSpace(id.Name) == "" {
		return errors.New("metric name is required")
	}
	if !sentryprotocol.ValidMetricType(id.Type) {
		return fmt.Errorf("unknown metric type %q", id.Type)
	}
	return nil
}

// Query selects samples of one metric inside a window.
type Query struct {
	Identity
	Since        time.Time
	Until        time.Time
	Environments []string
	// Attributes is a log-style attribute filter expression over the
	// flattened attributes_json (key:value, key>=num, key:lo..hi, ...).
	Attributes string
	// GroupBy splits results by this attribute's value; samples without
	// it form their own (null) group.
	GroupBy string
}

func (q Query) window() (time.Time, time.Time) {
	until := q.Until
	if until.IsZero() {
		until = time.Now().UTC()
	}
	since := q.Since
	if since.IsZero() {
		since = until.Add(-24 * time.Hour)
	}
	return since, until
}

// PeriodDuration parses a metrics period preset. The longest window
// any read serves is 90 days.
func PeriodDuration(period string) (time.Duration, bool) {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "1h":
		return time.Hour, true
	case "6h":
		return 6 * time.Hour, true
	case "12h":
		return 12 * time.Hour, true
	case "24h", "1d":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	case "14d":
		return 14 * 24 * time.Hour, true
	case "30d":
		return 30 * 24 * time.Hour, true
	case "90d":
		return 90 * 24 * time.Hour, true
	}
	return 0, false
}

var bucketSteps = []time.Duration{
	time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute,
	time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

// BucketIntervalFor picks a chart bucket width keeping the series to
// roughly 96 points or fewer.
func BucketIntervalFor(window time.Duration) time.Duration {
	if window <= 0 {
		return time.Hour
	}
	want := window / 96
	for _, step := range bucketSteps {
		if step >= want {
			return step
		}
	}
	return 24 * time.Hour
}

var ErrInvalidAggregate = errors.New("invalid aggregate")

func percentileAggregates() map[string]float64 {
	return map[string]float64{"p50": 0.50, "p75": 0.75, "p90": 0.90, "p95": 0.95, "p99": 0.99}
}

// ValidAggregates lists the aggregates a metric type offers, in the
// order a picker would show them (default first).
func ValidAggregates(typ string) []string {
	switch typ {
	case "counter":
		return []string{"sum", "per_second", "per_minute"}
	case "gauge":
		return []string{"avg", "last", "min", "max", "sum", "count", "per_second", "per_minute"}
	case "distribution":
		return []string{"p95", "p50", "p75", "p90", "p99", "avg", "sum", "min", "max", "count", "per_second", "per_minute"}
	}
	return nil
}

func aggregateAllowed(typ, agg string) bool {
	for _, a := range ValidAggregates(typ) {
		if a == agg {
			return true
		}
	}
	return false
}

// NormalizeAggregates validates and de-duplicates a requested aggregate
// list for a metric type.
func NormalizeAggregates(typ string, raw []string) ([]string, error) {
	if !sentryprotocol.ValidMetricType(typ) {
		return nil, fmt.Errorf("unknown metric type %q", typ)
	}
	out := []string{}
	seen := map[string]bool{}
	for _, r := range raw {
		agg := strings.ToLower(strings.TrimSpace(r))
		if agg == "average" {
			agg = "avg"
		}
		if agg == "" {
			continue
		}
		if !aggregateAllowed(typ, agg) {
			return nil, fmt.Errorf("%w: %q is not an aggregate of a %s", ErrInvalidAggregate, r, typ)
		}
		if !seen[agg] {
			seen[agg] = true
			out = append(out, agg)
		}
	}
	if len(out) == 0 {
		out = []string{ValidAggregates(typ)[0]}
	}
	return out, nil
}

func wantsPercentile(aggs []string) bool {
	pcts := percentileAggregates()
	for _, a := range aggs {
		if _, ok := pcts[a]; ok {
			return true
		}
	}
	return false
}

// --- aggregation engine ---

type partialAgg struct {
	has       bool
	samples   int64
	countW    float64
	sumW      float64
	min, max  float64
	lastValue float64
	lastAt    time.Time
	values    []float64
}

func (p *partialAgg) add(v, w float64, ts time.Time) {
	if !p.has {
		p.has = true
		p.min, p.max = v, v
		p.lastValue, p.lastAt = v, ts
	}
	p.samples++
	p.countW += w
	p.sumW += v * w
	if v < p.min {
		p.min = v
	}
	if v > p.max {
		p.max = v
	}
	if !ts.Before(p.lastAt) {
		p.lastAt, p.lastValue = ts, v
	}
	p.values = append(p.values, v)
}

func (p *partialAgg) mergeRollup(samples int64, weightSum, valueSum, minV, maxV, lastV float64, lastAt time.Time) {
	if !p.has {
		p.has = true
		p.min, p.max = minV, maxV
		p.lastValue, p.lastAt = lastV, lastAt
	}
	p.samples += samples
	p.countW += weightSum
	p.sumW += valueSum
	if minV < p.min {
		p.min = minV
	}
	if maxV > p.max {
		p.max = maxV
	}
	if !lastAt.Before(p.lastAt) {
		p.lastAt, p.lastValue = lastAt, lastV
	}
}

// value folds the partial into one aggregate. Empty buckets read 0 for
// sum/count/rates and nil (a chart gap) for everything else.
func (p *partialAgg) value(agg string, typ string, intervalSeconds float64) *float64 {
	if p == nil || !p.has {
		switch agg {
		case "sum", "count", "per_second", "per_minute":
			zero := 0.0
			return &zero
		}
		return nil
	}
	var v float64
	switch agg {
	case "sum":
		v = p.sumW
	case "count":
		v = p.countW
	case "avg":
		if p.countW == 0 {
			return nil
		}
		v = p.sumW / p.countW
	case "min":
		v = p.min
	case "max":
		v = p.max
	case "last":
		v = p.lastValue
	case "per_second", "per_minute":
		if intervalSeconds <= 0 {
			return nil
		}
		base := p.countW
		if typ == "counter" {
			base = p.sumW
		}
		v = base / intervalSeconds
		if agg == "per_minute" {
			v = base / (intervalSeconds / 60)
		}
	default:
		if q, ok := percentileAggregates()[agg]; ok {
			if len(p.values) == 0 {
				return nil
			}
			v = percentile(p.values, q)
			return &v
		}
		return nil
	}
	return &v
}

// percentile returns the interpolated q-quantile of values (q in [0,1]).
func percentile(values []float64, q float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := q * float64(len(sorted)-1)
	lo := int(pos)
	hi := lo + 1
	if hi >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

type groupKey struct {
	idx    int
	group  string
	hasGrp bool
}

// where builds the shared sample WHERE clause for a query.
func (s *Store) where(projectID int64, q Query, since, until time.Time) (string, []any, error) {
	where := "WHERE project_id = ? AND name = ? AND metric_type = ? AND timestamp >= ? AND timestamp < ?"
	args := []any{projectID, q.Name, q.Type, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)}
	if !q.AnyUnit {
		where += " AND unit = ?"
		args = append(args, q.Unit)
	}
	if len(q.Environments) > 0 {
		ph := make([]string, len(q.Environments))
		for i, e := range q.Environments {
			ph[i] = "?"
			args = append(args, e)
		}
		where += " AND environment IN (" + strings.Join(ph, ",") + ")"
	}
	if strings.TrimSpace(q.Attributes) != "" {
		frags, attrArgs, err := logs.AttrConditions(q.Attributes, s.db.IsPostgres())
		if err != nil {
			return "", nil, err
		}
		for _, f := range frags {
			where += " AND " + f
		}
		args = append(args, attrArgs...)
	}
	return where, args, nil
}

func groupValue(attrs, key string) *string {
	if strings.TrimSpace(attrs) == "" {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(attrs), &m); err != nil {
		return nil
	}
	raw, ok := m[key]
	if !ok {
		return nil
	}
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil
	}
	if s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err == nil {
			return &str
		}
		return nil
	}
	return &s
}

type rawRow struct {
	ts    time.Time
	v, w  float64
	group *string
}

// fetchSampleRows loads the (capped) sample rows of a query in
// timestamp order.
func (s *Store) fetchSampleRows(projectID int64, q Query, since, until time.Time, extraWhere string, extraArgs []any) ([]rawRow, bool, error) {
	where, args, err := s.where(projectID, q, since, until)
	if err != nil {
		return nil, false, err
	}
	if extraWhere != "" {
		where += extraWhere
		args = append(args, extraArgs...)
	}
	cols := "timestamp, value, weight"
	if q.GroupBy != "" {
		cols += ", attributes_json"
	}
	rows, err := s.db.Query(`SELECT `+cols+` FROM trace_metrics `+where+
		` ORDER BY timestamp ASC, id ASC LIMIT ?`, append(args, MaxScanSamples+1)...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []rawRow{}
	for rows.Next() {
		var r rawRow
		var ts string
		if q.GroupBy != "" {
			var attrs string
			if err := rows.Scan(&ts, &r.v, &r.w, &attrs); err != nil {
				return nil, false, err
			}
			r.group = groupValue(attrs, q.GroupBy)
		} else if err := rows.Scan(&ts, &r.v, &r.w); err != nil {
			return nil, false, err
		}
		r.ts = parseStoredTime(ts)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return out, len(out) > MaxScanSamples, nil
}

func bucketIndex(ts, since time.Time, interval time.Duration) int {
	if interval <= 0 {
		return 0
	}
	d := ts.Sub(since)
	if d < 0 {
		return 0
	}
	return int(d / interval)
}

// computePartials folds a query into per-(bucket, group) partials.
// Ungrouped, unfiltered, non-percentile reads at hourly-or-coarser
// resolution merge the hourly rollups for the fully covered hours and
// read samples only for the partial edge hours; everything else scans
// the metric's samples in the window.
func (s *Store) computePartials(projectID int64, q Query, aggs []string, interval time.Duration) (map[groupKey]*partialAgg, bool, error) {
	since, until := q.window()
	partials := map[groupKey]*partialAgg{}
	addRow := func(r rawRow) {
		key := groupKey{idx: bucketIndex(r.ts, since, interval)}
		if r.group != nil {
			key.group, key.hasGrp = *r.group, true
		}
		p := partials[key]
		if p == nil {
			p = &partialAgg{}
			partials[key] = p
		}
		p.add(r.v, r.w, r.ts)
	}

	eligible := q.GroupBy == "" && strings.TrimSpace(q.Attributes) == "" &&
		!wantsPercentile(aggs) && interval >= time.Hour && interval%time.Hour == 0
	if !eligible {
		rows, sampled, err := s.fetchSampleRows(projectID, q, since, until, "", nil)
		if err != nil {
			return nil, false, err
		}
		if sampled {
			rows = rows[:MaxScanSamples]
		}
		for _, r := range rows {
			addRow(r)
		}
		return partials, sampled, nil
	}

	fullStart := ceilHour(since)
	fullEnd := until.Truncate(time.Hour)
	sampled := false
	if fullEnd.After(fullStart) {
		// Rollups for the fully covered hours.
		where := "WHERE project_id = ? AND name = ? AND metric_type = ? AND bucket >= ? AND bucket < ?"
		args := []any{projectID, q.Name, q.Type, formatBucket(fullStart), formatBucket(fullEnd)}
		if !q.AnyUnit {
			where += " AND unit = ?"
			args = append(args, q.Unit)
		}
		if len(q.Environments) > 0 {
			ph := make([]string, len(q.Environments))
			for i, e := range q.Environments {
				ph[i] = "?"
				args = append(args, e)
			}
			where += " AND environment IN (" + strings.Join(ph, ",") + ")"
		}
		rows, err := s.db.Query(`SELECT bucket, samples, weight_sum, value_sum, min_value, max_value, last_value, last_at
			FROM trace_metric_rollups `+where, args...)
		if err != nil {
			return nil, false, err
		}
		for rows.Next() {
			var bucket, lastAt string
			var samples int64
			var ws, vs, mn, mx, lv float64
			if err := rows.Scan(&bucket, &samples, &ws, &vs, &mn, &mx, &lv, &lastAt); err != nil {
				rows.Close()
				return nil, false, err
			}
			bt := parseStoredTime(bucket)
			key := groupKey{idx: bucketIndex(bt, since, interval)}
			p := partials[key]
			if p == nil {
				p = &partialAgg{}
				partials[key] = p
			}
			p.mergeRollup(samples, ws, vs, mn, mx, lv, parseStoredTime(lastAt))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, false, err
		}
		// Partial edge hours from samples.
		edges := []struct{ from, to time.Time }{}
		if fullStart.After(since) {
			edges = append(edges, struct{ from, to time.Time }{since, fullStart})
		}
		if fullEnd.Before(until) {
			edges = append(edges, struct{ from, to time.Time }{fullEnd, until})
		}
		for _, e := range edges {
			qq := q
			rows2, smp, err := s.fetchSampleRows(projectID, qq, e.from, e.to, "", nil)
			if err != nil {
				return nil, false, err
			}
			if smp {
				sampled = true
				rows2 = rows2[:MaxScanSamples]
			}
			for _, r := range rows2 {
				addRow(r)
			}
		}
		return partials, sampled, nil
	}

	// Window narrower than one full hour: samples only.
	rows, smp, err := s.fetchSampleRows(projectID, q, since, until, "", nil)
	if err != nil {
		return nil, false, err
	}
	if smp {
		sampled = true
		rows = rows[:MaxScanSamples]
	}
	for _, r := range rows {
		addRow(r)
	}
	return partials, sampled, nil
}

func ceilHour(t time.Time) time.Time {
	tr := t.Truncate(time.Hour)
	if tr.Before(t) {
		return tr.Add(time.Hour)
	}
	return tr
}

// groupOrder ranks groups by sample count (descending), the null group
// labelled "" internally. It returns at most limit groups in that
// order, plus whether more existed.
func groupOrder(partials map[groupKey]*partialAgg, limit int) ([]groupKey, bool) {
	counts := map[groupKey]int64{}
	for k, p := range partials {
		gk := groupKey{group: k.group, hasGrp: k.hasGrp}
		counts[gk] += p.samples
	}
	keys := make([]groupKey, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		if keys[i].hasGrp != keys[j].hasGrp {
			return keys[i].hasGrp
		}
		return keys[i].group < keys[j].group
	})
	truncated := len(keys) > limit
	if truncated {
		keys = keys[:limit]
	}
	return keys, truncated
}

func groupPtr(k groupKey) *string {
	if !k.hasGrp {
		return nil
	}
	g := k.group
	return &g
}

// --- timeseries ---

type Point struct {
	Bucket time.Time `json:"bucket"`
	Value  *float64  `json:"value"`
}

type Series struct {
	Aggregate string  `json:"aggregate"`
	Group     *string `json:"group"`
	Points    []Point `json:"points"`
}

type TimeseriesResult struct {
	IntervalSeconds int64       `json:"intervalSeconds"`
	Buckets         []time.Time `json:"buckets"`
	Series          []Series    `json:"series"`
	Sampled         bool        `json:"sampled"`
	GroupTruncated  bool        `json:"groupTruncated"`
}

// Timeseries folds one metric into per-bucket series, one per
// (aggregate, group). Buckets with no samples read 0 for
// sum/count/rates and null for the rest.
func (s *Store) Timeseries(projectID int64, q Query, aggregates []string) (TimeseriesResult, error) {
	if err := q.Identity.validate(); err != nil {
		return TimeseriesResult{}, err
	}
	aggs, err := NormalizeAggregates(q.Type, aggregates)
	if err != nil {
		return TimeseriesResult{}, err
	}
	since, until := q.window()
	interval := BucketIntervalFor(until.Sub(since))
	nBuckets := int((until.Sub(since) + interval - 1) / interval)
	if nBuckets < 1 {
		nBuckets = 1
	}
	partials, sampled, err := s.computePartials(projectID, q, aggs, interval)
	if err != nil {
		return TimeseriesResult{}, err
	}

	buckets := make([]time.Time, nBuckets)
	for i := range buckets {
		buckets[i] = since.Add(time.Duration(i) * interval)
	}
	var groups []groupKey
	groupTruncated := false
	if q.GroupBy != "" {
		groups, groupTruncated = groupOrder(partials, 5)
	} else {
		groups = []groupKey{{}}
	}
	out := TimeseriesResult{
		IntervalSeconds: int64(interval.Seconds()),
		Buckets:         buckets,
		Sampled:         sampled,
		GroupTruncated:  groupTruncated,
	}
	for _, agg := range aggs {
		for _, g := range groups {
			points := make([]Point, nBuckets)
			for i := range buckets {
				key := groupKey{idx: i, group: g.group, hasGrp: g.hasGrp}
				points[i] = Point{Bucket: buckets[i], Value: partials[key].value(agg, q.Type, interval.Seconds())}
			}
			out.Series = append(out.Series, Series{Aggregate: agg, Group: groupPtr(g), Points: points})
		}
	}
	return out, nil
}

// --- whole-window aggregates ---

type AggregateRow struct {
	Group  *string             `json:"group"`
	Values map[string]*float64 `json:"values"`
}

type AggregatesResult struct {
	Rows    []AggregateRow `json:"rows"`
	Sampled bool           `json:"sampled"`
}

// Aggregates folds one metric over the whole window, one row per group
// (the ungrouped row when no group_by is set).
func (s *Store) Aggregates(projectID int64, q Query, aggregates []string) (AggregatesResult, error) {
	if err := q.Identity.validate(); err != nil {
		return AggregatesResult{}, err
	}
	aggs, err := NormalizeAggregates(q.Type, aggregates)
	if err != nil {
		return AggregatesResult{}, err
	}
	since, until := q.window()
	interval := until.Sub(since)
	partials, sampled, err := s.computePartials(projectID, q, aggs, interval)
	if err != nil {
		return AggregatesResult{}, err
	}
	var groups []groupKey
	if q.GroupBy != "" {
		groups, _ = groupOrder(partials, 20)
	} else {
		groups = []groupKey{{}}
	}
	out := AggregatesResult{Rows: []AggregateRow{}, Sampled: sampled}
	for _, g := range groups {
		row := AggregateRow{Group: groupPtr(g), Values: map[string]*float64{}}
		p := partials[groupKey{idx: 0, group: g.group, hasGrp: g.hasGrp}]
		for _, agg := range aggs {
			row.Values[agg] = p.value(agg, q.Type, interval.Seconds())
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}

// --- metric list ---

type Summary struct {
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Unit      string    `json:"unit"`
	Count     int64     `json:"count"`
	LastSeen  time.Time `json:"lastSeen"`
	LastValue *float64  `json:"lastValue"`
	Sparkline []int64   `json:"sparkline"`
}

// bucketIndexExpr returns a SQL expression for the bucket index of a
// timestamp column in [since, ...) over intervalSeconds buckets, plus
// its bound args (since, seconds).
func bucketIndexExpr(column string, isPg bool, since time.Time, intervalSeconds int64) (string, []any) {
	if isPg {
		return "CAST(FLOOR((EXTRACT(EPOCH FROM " + column + "::timestamptz) - EXTRACT(EPOCH FROM ?::timestamptz)) / ?) AS BIGINT)",
			[]any{since.UTC().Format(time.RFC3339Nano), float64(intervalSeconds)}
	}
	return "CAST((julianday(" + column + ") - julianday(?)) / ? AS INTEGER)",
		[]any{since.UTC().Format(time.RFC3339Nano), float64(intervalSeconds) / 86400.0}
}

// bucketArgs interleaves a bucket expression's args around the WHERE
// args for the SELECT expr ... WHERE ... GROUP BY expr query shape.
func bucketArgs(exprArgs, whereArgs []any) []any {
	out := append([]any{}, exprArgs...)
	out = append(out, whereArgs...)
	return append(out, exprArgs...)
}

// bucketUpperBound is the exclusive rollup-bucket upper bound for a
// window ending at until: the partial hour containing until counts
// (its samples are all <= until when until is "now"), while an
// hour-aligned until excludes the hour starting at it.
func bucketUpperBound(until time.Time) string {
	tr := until.Truncate(time.Hour)
	if tr.Equal(until) {
		return formatBucket(until)
	}
	return formatBucket(tr.Add(time.Hour))
}

func envFilter(envs []string) (string, []any) {
	if len(envs) == 0 {
		return "", nil
	}
	ph := make([]string, len(envs))
	args := make([]any, len(envs))
	for i, e := range envs {
		ph[i] = "?"
		args[i] = e
	}
	return " AND environment IN (" + strings.Join(ph, ",") + ")", args
}

// List returns every metric of a project seen in the window with its
// sample count, last value and a 24-bucket activity sparkline (from
// the hourly rollups).
func (s *Store) List(projectID int64, since, until time.Time, envs []string) ([]Summary, error) {
	envClause, envArgs := envFilter(envs)
	rows, err := s.db.Query(`SELECT name, metric_type, unit, COUNT(*), MAX(timestamp)
		FROM trace_metrics WHERE project_id = ? AND timestamp >= ? AND timestamp < ?`+envClause+`
		GROUP BY name, metric_type, unit ORDER BY COUNT(*) DESC, name ASC, metric_type ASC, unit ASC LIMIT 200`,
		append([]any{projectID, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)}, envArgs...)...)
	if err != nil {
		return nil, err
	}
	out := []Summary{}
	type ident struct{ name, typ, unit string }
	lastSeenByKey := map[ident]time.Time{}
	for rows.Next() {
		var m Summary
		var last string
		if err := rows.Scan(&m.Name, &m.Type, &m.Unit, &m.Count, &last); err != nil {
			rows.Close()
			return nil, err
		}
		m.LastSeen = parseStoredTime(last)
		m.Sparkline = make([]int64, 24)
		out = append(out, m)
		lastSeenByKey[ident{m.Name, m.Type, m.Unit}] = m.LastSeen
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = lastSeenByKey

	// Last value per metric (the group's newest sample) and sparklines
	// from the rollups.
	sparkSince := since.Truncate(time.Hour)
	sparkInterval := until.Sub(sparkSince) / 24
	if sparkInterval < time.Hour {
		sparkInterval = time.Hour
	}
	expr, exprArgs := bucketIndexExpr("bucket", s.db.IsPostgres(), sparkSince, int64(sparkInterval.Seconds()))
	sparkRows, err := s.db.Query(`SELECT name, metric_type, unit, `+expr+`, SUM(samples)
		FROM trace_metric_rollups WHERE project_id = ? AND bucket >= ? AND bucket < ?`+envClause+`
		GROUP BY name, metric_type, unit, `+expr,
		bucketArgs(exprArgs, append(append([]any{projectID, formatBucket(since), bucketUpperBound(until)}, envArgs...), nil...))...)
	if err != nil {
		return nil, err
	}
	sparks := map[ident][]int64{}
	for sparkRows.Next() {
		var name, typ, unit string
		var idx, n int64
		if err := sparkRows.Scan(&name, &typ, &unit, &idx, &n); err != nil {
			sparkRows.Close()
			return nil, err
		}
		key := ident{name, typ, unit}
		line, ok := sparks[key]
		if !ok {
			line = make([]int64, 24)
			sparks[key] = line
		}
		// Rebucket hourly idx onto the 24 sparkline buckets when the
		// interval had to be at least an hour.
		if sparkInterval == time.Hour && until.Sub(since) > 24*time.Hour {
			// idx is in hours; fold into 24 buckets over the window.
			b := int((idx * int64(time.Hour)) / int64(until.Sub(since)/24))
			if b < 0 {
				b = 0
			}
			if b > 23 {
				b = 23
			}
			line[b] += n
		} else if idx >= 0 && idx < 24 {
			line[idx] += n
		}
	}
	sparkRows.Close()
	if err := sparkRows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		if line, ok := sparks[ident{out[i].Name, out[i].Type, out[i].Unit}]; ok {
			out[i].Sparkline = line
		}
		var v float64
		var ts string
		where := "WHERE project_id = ? AND name = ? AND metric_type = ? AND unit = ? AND timestamp >= ? AND timestamp < ?"
		args := []any{projectID, out[i].Name, out[i].Type, out[i].Unit, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)}
		if len(envs) > 0 {
			ph := make([]string, len(envs))
			for j, e := range envs {
				ph[j] = "?"
				args = append(args, e)
			}
			where += " AND environment IN (" + strings.Join(ph, ",") + ")"
		}
		err := s.db.QueryRow(`SELECT value, timestamp FROM trace_metrics `+where+` ORDER BY timestamp DESC, id DESC LIMIT 1`, args...).Scan(&v, &ts)
		if err == nil {
			vv := v
			out[i].LastValue = &vv
		}
	}
	return out, nil
}

// --- overview ---

type WindowStats struct {
	Metrics          int64      `json:"metrics"`
	Samples          int64      `json:"samples"`
	SamplesPerMinute float64    `json:"samplesPerMinute"`
	LastSeen         *time.Time `json:"lastSeen"`
}

type VolumePoint struct {
	Bucket       time.Time `json:"bucket"`
	Counter      int64     `json:"counter"`
	Gauge        int64     `json:"gauge"`
	Distribution int64     `json:"distribution"`
}

type Trend struct {
	Name   string  `json:"name"`
	Type   string  `json:"type"`
	Unit   string  `json:"unit"`
	Counts []int64 `json:"counts"`
}

type Overview struct {
	IntervalSeconds int64         `json:"intervalSeconds"`
	Current         WindowStats   `json:"current"`
	Previous        WindowStats   `json:"previous"`
	Series          []VolumePoint `json:"series"`
	Trends          []Trend       `json:"trends"`
	TrendsTruncated bool          `json:"trendsTruncated"`
}

func overviewInterval(window time.Duration) time.Duration {
	for _, step := range []time.Duration{time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour} {
		if window/48 <= step {
			return step
		}
	}
	return 24 * time.Hour
}

func (s *Store) windowStats(projectID int64, since, until time.Time, envs []string) (WindowStats, error) {
	var st WindowStats
	envClause, envArgs := envFilter(envs)
	args := append([]any{projectID, formatBucket(since), bucketUpperBound(until)}, envArgs...)
	var last sql.NullString
	row := s.db.QueryRow(`SELECT COALESCE(SUM(samples),0), MAX(last_at) FROM trace_metric_rollups
		WHERE project_id = ? AND bucket >= ? AND bucket < ?`+envClause, args...)
	if err := row.Scan(&st.Samples, &last); err != nil {
		return st, err
	}
	if last.Valid {
		t := parseStoredTime(last.String)
		st.LastSeen = &t
	}
	var metrics int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM trace_metric_rollups
		WHERE project_id = ? AND bucket >= ? AND bucket < ?`+envClause+` GROUP BY name, metric_type, unit)`,
		args...).Scan(&metrics); err != nil {
		return st, err
	}
	st.Metrics = metrics
	if mins := until.Sub(since).Minutes(); mins > 0 {
		st.SamplesPerMinute = float64(st.Samples) / mins
	}
	return st, nil
}

// Overview aggregates the window against the one before it, from the
// hourly rollups only.
func (s *Store) Overview(projectID int64, since, until time.Time, envs []string) (Overview, error) {
	var ov Overview
	// Align to the rollup hour grid so bucket labels are the hours
	// their counts came from.
	since = since.Truncate(time.Hour)
	window := until.Sub(since)
	interval := overviewInterval(window)
	nBuckets := int((window + interval - 1) / interval)
	if nBuckets < 1 {
		nBuckets = 1
	}
	ov.IntervalSeconds = int64(interval.Seconds())

	cur, err := s.windowStats(projectID, since, until, envs)
	if err != nil {
		return ov, err
	}
	ov.Current = cur
	prev, err := s.windowStats(projectID, since.Add(-window), since, envs)
	if err != nil {
		return ov, err
	}
	ov.Previous = prev

	envClause, envArgs := envFilter(envs)
	expr, exprArgs := bucketIndexExpr("bucket", s.db.IsPostgres(), since, int64(interval.Seconds()))
	ov.Series = make([]VolumePoint, nBuckets)
	for i := range ov.Series {
		ov.Series[i].Bucket = since.Add(time.Duration(i) * interval)
	}
	rows, err := s.db.Query(`SELECT `+expr+`, metric_type, SUM(samples) FROM trace_metric_rollups
		WHERE project_id = ? AND bucket >= ? AND bucket < ?`+envClause+` GROUP BY `+expr+`, metric_type`,
		bucketArgs(exprArgs, append(append([]any{projectID, formatBucket(since), bucketUpperBound(until)}, envArgs...), nil...))...)
	if err != nil {
		return ov, err
	}
	for rows.Next() {
		var idx int64
		var typ string
		var n int64
		if err := rows.Scan(&idx, &typ, &n); err != nil {
			rows.Close()
			return ov, err
		}
		if idx < 0 || idx >= int64(nBuckets) {
			continue
		}
		switch typ {
		case "counter":
			ov.Series[idx].Counter = n
		case "gauge":
			ov.Series[idx].Gauge = n
		case "distribution":
			ov.Series[idx].Distribution = n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ov, err
	}

	// Per-metric trends, busiest first, capped at 50.
	trows, err := s.db.Query(`SELECT name, metric_type, unit, `+expr+`, SUM(samples) FROM trace_metric_rollups
		WHERE project_id = ? AND bucket >= ? AND bucket < ?`+envClause+` GROUP BY name, metric_type, unit, `+expr,
		bucketArgs(exprArgs, append(append([]any{projectID, formatBucket(since), bucketUpperBound(until)}, envArgs...), nil...))...)
	if err != nil {
		return ov, err
	}
	type tkey struct{ name, typ, unit string }
	trends := map[tkey][]int64{}
	totals := map[tkey]int64{}
	for trows.Next() {
		var name, typ, unit string
		var idx, n int64
		if err := trows.Scan(&name, &typ, &unit, &idx, &n); err != nil {
			trows.Close()
			return ov, err
		}
		key := tkey{name, typ, unit}
		line, ok := trends[key]
		if !ok {
			line = make([]int64, nBuckets)
			trends[key] = line
		}
		if idx >= 0 && idx < int64(nBuckets) {
			line[idx] += n
		}
		totals[key] += n
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return ov, err
	}
	keys := make([]tkey, 0, len(trends))
	for k := range trends {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if totals[keys[i]] != totals[keys[j]] {
			return totals[keys[i]] > totals[keys[j]]
		}
		return keys[i].name < keys[j].name
	})
	if len(keys) > 50 {
		ov.TrendsTruncated = true
		keys = keys[:50]
	}
	for _, k := range keys {
		ov.Trends = append(ov.Trends, Trend{Name: k.name, Type: k.typ, Unit: k.unit, Counts: trends[k]})
	}
	if ov.Trends == nil {
		ov.Trends = []Trend{}
	}
	return ov, nil
}

// --- samples list ---

// CappedCount mirrors the traces list totals: exact up to the cap.
type CappedCount struct {
	Total  int64 `json:"total_count"`
	Capped bool  `json:"total_capped"`
}

const listCountCap = 1000

func sampleSortOrder(sortParam string) string {
	switch strings.TrimSpace(sortParam) {
	case "timestamp":
		return "timestamp ASC, id ASC"
	case "-value":
		return "value DESC, timestamp DESC, id DESC"
	case "value":
		return "value ASC, timestamp DESC, id DESC"
	default:
		return "timestamp DESC, id DESC"
	}
}

// Samples lists one metric's samples with capped totals.
func (s *Store) Samples(projectID int64, q Query, sortParam string, limit, offset int) ([]Sample, CappedCount, error) {
	if err := q.Identity.validate(); err != nil {
		return nil, CappedCount{}, err
	}
	since, until := q.window()
	where, args, err := s.where(projectID, q, since, until)
	if err != nil {
		return nil, CappedCount{}, err
	}
	var total int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM trace_metrics `+where+` LIMIT 1001)`, args...).Scan(&total); err != nil {
		return nil, CappedCount{}, err
	}
	count := CappedCount{Total: total, Capped: total > listCountCap}
	if count.Capped {
		count.Total = listCountCap
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.Query(`SELECT `+sampleColumns+` FROM trace_metrics `+where+
		` ORDER BY `+sampleSortOrder(sortParam)+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, CappedCount{}, err
	}
	defer rows.Close()
	out := []Sample{}
	for rows.Next() {
		smp, err := scanSample(rows)
		if err != nil {
			return nil, CappedCount{}, err
		}
		out = append(out, smp)
	}
	return out, count, rows.Err()
}

// --- attribute keys ---

type AttrInfo struct {
	Key   string `json:"key"`
	Count int64  `json:"count"`
}

// Attributes lists the attribute keys of the metric's newest samples
// in the window (with counts) and the environments it was sent in.
func (s *Store) Attributes(projectID int64, id Identity, since, until time.Time) ([]AttrInfo, []string, error) {
	if err := id.validate(); err != nil {
		return nil, nil, err
	}
	where := "WHERE project_id = ? AND name = ? AND metric_type = ? AND timestamp >= ? AND timestamp < ?"
	args := []any{projectID, id.Name, id.Type, since.UTC().Format(time.RFC3339Nano), until.UTC().Format(time.RFC3339Nano)}
	if !id.AnyUnit {
		where += " AND unit = ?"
		args = append(args, id.Unit)
	}
	rows, err := s.db.Query(`SELECT attributes_json FROM trace_metrics `+where+` ORDER BY timestamp DESC, id DESC LIMIT 1000`, args...)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int64{}
	for rows.Next() {
		var attrs string
		if err := rows.Scan(&attrs); err != nil {
			rows.Close()
			return nil, nil, err
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(attrs), &m); err == nil {
			for k := range m {
				counts[k]++
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	out := []AttrInfo{}
	for k, n := range counts {
		out = append(out, AttrInfo{Key: k, Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})

	envRows, err := s.db.Query(`SELECT DISTINCT environment FROM trace_metrics `+where+` ORDER BY environment`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer envRows.Close()
	envs := []string{}
	for envRows.Next() {
		var e string
		if err := envRows.Scan(&e); err != nil {
			return nil, nil, err
		}
		envs = append(envs, e)
	}
	return out, envs, envRows.Err()
}
