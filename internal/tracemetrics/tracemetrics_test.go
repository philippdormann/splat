package tracmetrics

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

func newTestStore(t *testing.T) (*Store, *database.DB, *projects.Project) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("Demo", "demo", "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return NewStore(db), db, p
}

func sample(name, typ string, value float64, ts time.Time, attrs map[string]any) sentryprotocol.TraceMetric {
	var raw json.RawMessage
	if attrs != nil {
		raw, _ = json.Marshal(attrs)
	}
	return sentryprotocol.TraceMetric{
		Timestamp:  json.RawMessage(`"` + ts.Format(time.RFC3339Nano) + `"`),
		TraceID:    "5b8efff798038103d269b633813fc60c",
		Name:       name,
		Type:       typ,
		Value:      &value,
		Attributes: raw,
	}
}

var insertSeq int

func insert(t *testing.T, s *Store, projectID int64, items ...sentryprotocol.TraceMetric) {
	t.Helper()
	insertSeq++
	stored, dropped, err := s.InsertBatch(projectID, "production", &sentryprotocol.TraceMetricBatch{Items: items}, "test"+strconv.Itoa(insertSeq))
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	if dropped != 0 || stored != len(items) {
		t.Fatalf("stored=%d dropped=%d, want %d/0", stored, dropped, len(items))
	}
}

func TestInsertAndAggregatesPerType(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	base := now.Add(-30 * time.Minute)

	// Counter: values 1,2,3 at 10-minute marks.
	insert(t, s, p.ID,
		sample("orders.created", "counter", 1, base, nil),
		sample("orders.created", "counter", 2, base.Add(10*time.Minute), nil),
		sample("orders.created", "counter", 3, base.Add(20*time.Minute), nil),
	)
	// Gauge: 10, 20, 30.
	insert(t, s, p.ID,
		sample("queue.depth", "gauge", 10, base, nil),
		sample("queue.depth", "gauge", 20, base.Add(10*time.Minute), nil),
		sample("queue.depth", "gauge", 30, base.Add(20*time.Minute), nil),
	)
	// Distribution: 10,20,30,40.
	insert(t, s, p.ID,
		sample("checkout.duration", "distribution", 10, base, nil),
		sample("checkout.duration", "distribution", 20, base.Add(5*time.Minute), nil),
		sample("checkout.duration", "distribution", 30, base.Add(10*time.Minute), nil),
		sample("checkout.duration", "distribution", 40, base.Add(15*time.Minute), nil),
	)

	window := Query{
		Identity: Identity{Name: "orders.created", Type: "counter"},
		Since:    base.Add(-time.Hour), Until: now,
	}
	agg, err := s.Aggregates(p.ID, window, []string{"sum", "per_minute"})
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Rows) != 1 {
		t.Fatalf("rows = %d", len(agg.Rows))
	}
	vals := agg.Rows[0].Values
	if *vals["sum"] != 6 {
		t.Errorf("counter sum = %v, want 6", *vals["sum"])
	}
	// sum 6 over a 90-minute window = 6/5400 per second.
	if got := *vals["per_minute"]; got < 0.0666 || got > 0.0667 {
		t.Errorf("per_minute = %v, want ~0.0667", got)
	}

	window.Identity = Identity{Name: "queue.depth", Type: "gauge"}
	agg, err = s.Aggregates(p.ID, window, []string{"avg", "min", "max", "last"})
	if err != nil {
		t.Fatal(err)
	}
	vals = agg.Rows[0].Values
	if *vals["avg"] != 20 || *vals["min"] != 10 || *vals["max"] != 30 || *vals["last"] != 30 {
		t.Errorf("gauge = avg %v min %v max %v last %v, want 20/10/30/30", *vals["avg"], *vals["min"], *vals["max"], *vals["last"])
	}

	window.Identity = Identity{Name: "checkout.duration", Type: "distribution"}
	agg, err = s.Aggregates(p.ID, window, []string{"p50", "p95", "avg", "sum", "count", "min", "max"})
	if err != nil {
		t.Fatal(err)
	}
	vals = agg.Rows[0].Values
	if *vals["p50"] != 25 {
		t.Errorf("p50 = %v, want 25 (interpolated)", *vals["p50"])
	}
	if *vals["p95"] != 38.5 {
		t.Errorf("p95 = %v, want 38.5 (interpolated)", *vals["p95"])
	}
	if *vals["avg"] != 25 || *vals["sum"] != 100 || *vals["count"] != 4 {
		t.Errorf("distribution avg/sum/count = %v/%v/%v", *vals["avg"], *vals["sum"], *vals["count"])
	}
}

func TestAggregatesRejectWrongType(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC()
	if _, err := s.Aggregates(p.ID, Query{Identity: Identity{Name: "x", Type: "counter"}, Since: now.Add(-time.Hour), Until: now}, []string{"avg"}); err == nil {
		t.Error("counter avg should be rejected")
	}
	if _, err := s.Aggregates(p.ID, Query{Identity: Identity{Name: "x", Type: "gauge"}, Since: now.Add(-time.Hour), Until: now}, []string{"p95"}); err == nil {
		t.Error("gauge percentile should be rejected")
	}
	if _, err := s.Aggregates(p.ID, Query{Identity: Identity{Name: "x", Type: "bogus"}, Since: now.Add(-time.Hour), Until: now}, []string{"sum"}); err == nil {
		t.Error("bogus type should be rejected")
	}
}

func TestAttributeGroupingAndFiltering(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	base := now.Add(-30 * time.Minute)
	insert(t, s, p.ID,
		sample("checkout.duration", "distribution", 100, base, map[string]any{"carrier": "dhl", "status": 200}),
		sample("checkout.duration", "distribution", 300, base.Add(time.Minute), map[string]any{"carrier": "dhl", "status": 500}),
		sample("checkout.duration", "distribution", 50, base.Add(2*time.Minute), map[string]any{"carrier": "ups", "status": 200}),
		sample("checkout.duration", "distribution", 70, base.Add(3*time.Minute), map[string]any{"status": 200}),
	)
	q := Query{
		Identity: Identity{Name: "checkout.duration", Type: "distribution"},
		Since:    base.Add(-time.Hour), Until: now,
		GroupBy: "carrier",
	}
	agg, err := s.Aggregates(p.ID, q, []string{"count", "sum"})
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Rows) != 3 {
		t.Fatalf("grouped rows = %d, want 3 (dhl, ups, none): %+v", len(agg.Rows), agg.Rows)
	}
	byGroup := map[string]AggregateRow{}
	for _, r := range agg.Rows {
		key := ""
		if r.Group != nil {
			key = *r.Group
		}
		byGroup[key] = r
	}
	if *byGroup["dhl"].Values["sum"] != 400 || *byGroup["ups"].Values["sum"] != 50 || *byGroup[""].Values["sum"] != 70 {
		t.Errorf("group sums = dhl %v ups %v none %v", byGroup["dhl"].Values["sum"], byGroup["ups"].Values["sum"], byGroup[""].Values["sum"])
	}

	// Log-attribute filter syntax: equality + numeric comparison.
	q.GroupBy = ""
	q.Attributes = "carrier:dhl status>=400"
	agg, err = s.Aggregates(p.ID, q, []string{"count", "sum"})
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Rows) != 1 || *agg.Rows[0].Values["sum"] != 300 {
		t.Errorf("filtered = %+v, want one row sum 300", agg.Rows)
	}
	q.Attributes = "carrier:[dhl, ups]"
	agg, err = s.Aggregates(p.ID, q, []string{"count"})
	if err != nil {
		t.Fatal(err)
	}
	if *agg.Rows[0].Values["count"] != 3 {
		t.Errorf("in-list count = %v, want 3", *agg.Rows[0].Values["count"])
	}
	// Malformed filter is an error, not a silent empty result.
	q.Attributes = "carrier"
	if _, err := s.Aggregates(p.ID, q, []string{"count"}); err == nil {
		t.Error("malformed attribute filter should error")
	}
}

func TestTimeseriesBucketsAndGaps(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	base := now.Add(-2 * time.Hour)
	insert(t, s, p.ID,
		sample("queue.depth", "gauge", 5, base.Add(5*time.Minute), nil),
		sample("queue.depth", "gauge", 15, base.Add(65*time.Minute), nil),
	)
	ts, err := s.Timeseries(p.ID, Query{
		Identity: Identity{Name: "queue.depth", Type: "gauge"},
		Since:    base, Until: base.Add(2 * time.Hour),
	}, []string{"avg", "sum"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts.Series) != 2 {
		t.Fatalf("series = %d, want 2 (avg, sum)", len(ts.Series))
	}
	nonNil := func(sr Series) []float64 {
		out := []float64{}
		for _, pt := range sr.Points {
			if pt.Value != nil {
				out = append(out, *pt.Value)
			}
		}
		return out
	}
	if got := nonNil(ts.Series[0]); len(got) != 2 || got[0] != 5 || got[1] != 15 {
		t.Errorf("avg series values = %v, want [5 15]", got)
	}

	// An empty bucket reads 0 for sum but is a gap (nil) for avg.
	ts2, err := s.Timeseries(p.ID, Query{
		Identity: Identity{Name: "queue.depth", Type: "gauge"},
		Since:    base.Add(-time.Hour), Until: base.Add(2 * time.Hour),
	}, []string{"avg", "sum"})
	if err != nil {
		t.Fatal(err)
	}
	avg2, sum2 := ts2.Series[0], ts2.Series[1]
	if avg2.Points[0].Value != nil {
		t.Errorf("empty avg bucket = %v, want nil gap", *avg2.Points[0].Value)
	}
	if *sum2.Points[0].Value != 0 {
		t.Errorf("empty sum bucket = %v, want 0", *sum2.Points[0].Value)
	}
	for _, pt := range sum2.Points {
		if pt.Value != nil && *pt.Value == 15 {
			goto foundSum
		}
	}
	t.Error("sum series missing the 15 sample")
foundSum:
}

func TestListAndOverview(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	insert(t, s, p.ID,
		sample("orders.created", "counter", 1, now.Add(-10*time.Minute), map[string]any{"sentry.environment": "production"}),
		sample("orders.created", "counter", 1, now.Add(-5*time.Minute), map[string]any{"sentry.environment": "production"}),
		sample("queue.depth", "gauge", 9, now.Add(-time.Minute), map[string]any{"sentry.environment": "staging"}),
	)
	since, until := now.Add(-24*time.Hour), now.Add(time.Hour)
	list, err := s.List(p.ID, since, until, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %d metrics, want 2", len(list))
	}
	byName := map[string]Summary{}
	for _, m := range list {
		byName[m.Name] = m
	}
	if byName["orders.created"].Count != 2 || byName["queue.depth"].Count != 1 {
		t.Errorf("counts = %+v", list)
	}
	if byName["queue.depth"].LastValue == nil || *byName["queue.depth"].LastValue != 9 {
		t.Errorf("gauge last value = %v, want 9", byName["queue.depth"].LastValue)
	}
	if len(byName["orders.created"].Sparkline) == 0 {
		t.Error("sparkline missing")
	}

	ov, err := s.Overview(p.ID, since, until, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ov.Current.Metrics != 2 || ov.Current.Samples != 3 {
		t.Errorf("overview current = %+v, want 2 metrics/3 samples", ov.Current)
	}
	if len(ov.Series) == 0 || len(ov.Trends) != 2 {
		t.Errorf("overview series=%d trends=%d", len(ov.Series), len(ov.Trends))
	}
	total := int64(0)
	for _, pt := range ov.Series {
		total += pt.Counter + pt.Gauge + pt.Distribution
	}
	if total != 3 {
		t.Errorf("volume total = %d, want 3", total)
	}
}

func TestSamplesListAndByTrace(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	insert(t, s, p.ID,
		sample("a.metric", "gauge", 1, now.Add(-3*time.Minute), nil),
		sample("a.metric", "gauge", 9, now.Add(-2*time.Minute), nil),
		sample("a.metric", "gauge", 5, now.Add(-time.Minute), nil),
	)
	q := Query{Identity: Identity{Name: "a.metric", Type: "gauge"}, Since: now.Add(-time.Hour), Until: now}
	items, count, err := s.Samples(p.ID, q, "-value", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Value != 9 || items[1].Value != 5 {
		t.Fatalf("sorted by -value = %+v", items)
	}
	if count.Total != 3 || count.Capped {
		t.Errorf("count = %+v, want 3 uncapped", count)
	}
	one, err := s.SampleByID(p.ID, items[0].ID)
	if err != nil || one.Value != 9 {
		t.Errorf("by id = %+v err=%v", one, err)
	}
	if _, err := s.SampleByID(p.ID, 99999); err != ErrNotFound {
		t.Errorf("missing sample err = %v, want ErrNotFound", err)
	}
	byTrace, err := s.SamplesByTrace(p.ID, items[0].TraceID, 10)
	if err != nil || len(byTrace) != 3 {
		t.Errorf("by trace = %d err=%v, want 3", len(byTrace), err)
	}
}

func TestRetentionSweepRemovesSamplesAndRollups(t *testing.T) {
	s, db, p := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Hour)
	old := now.Add(-100 * 24 * time.Hour)
	// InsertBatch drops samples older than 90 days, so seed the old row
	// directly to prove the sweep (not ingestion) removes aged data.
	if _, err := db.Exec(`INSERT INTO trace_metrics (project_id, name, metric_type, value, timestamp, received_at)
		VALUES (?, 'old.metric', 'counter', 1, ?, ?)`, p.ID, old.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO trace_metric_rollups (project_id, name, metric_type, bucket, samples, weight_sum, value_sum, min_value, max_value, last_at)
		VALUES (?, 'old.metric', 'counter', ?, 1, 1, 1, 1, 1, ?)`, p.ID, old.Format("2006-01-02T15:04:05Z"), old.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	insert(t, s, p.ID, sample("new.metric", "counter", 1, now.Add(-time.Minute), nil))

	removed, err := s.SweepBefore(p.ID, now.Add(-90*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Errorf("removed = %d, want 1 sample", removed)
	}
	var rollups int64
	if err := db.QueryRow(`SELECT COUNT(*) FROM trace_metric_rollups WHERE project_id = ?`, p.ID).Scan(&rollups); err != nil {
		t.Fatal(err)
	}
	// Only the fresh metric's rollup survives.
	if rollups != 1 {
		t.Errorf("rollups left = %d, want 1", rollups)
	}
	list, err := s.List(p.ID, now.Add(-200*24*time.Hour), now.Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "new.metric" {
		t.Errorf("after sweep list = %+v", list)
	}
}

func TestInsertBatchDedupeAndWeight(t *testing.T) {
	s, _, p := newTestStore(t)
	now := time.Now().UTC()
	// Through the protocol parser so the sample-rate weight is computed.
	ts := now.Add(-time.Minute).Unix()
	payload := []byte(`{"version":2,"items":[{"timestamp":` + strconv.FormatInt(ts, 10) + `,"trace_id":"5b8efff798038103d269b633813fc60c","name":"weighted.metric","value":2,"type":"counter","attributes":{"sentry.client_sample_rate":{"value":0.5,"type":"double"},"sentry.environment":{"value":"production","type":"string"}}} ]}`)
	batch, err := sentryprotocol.ParseTraceMetricBatch(payload)
	if err != nil {
		t.Fatal(err)
	}
	stored, dropped, err := s.InsertBatch(p.ID, "production", batch, "dedupe1")
	if err != nil || stored != 1 || dropped != 0 {
		t.Fatalf("stored=%d dropped=%d err=%v", stored, dropped, err)
	}
	// Same dedupe prefix: a retry stores nothing new.
	stored, _, err = s.InsertBatch(p.ID, "production", batch, "dedupe1")
	if err != nil || stored != 0 {
		t.Fatalf("retry stored=%d err=%v, want 0", stored, err)
	}
	agg, err := s.Aggregates(p.ID, Query{
		Identity: Identity{Name: "weighted.metric", Type: "counter"},
		Since:    now.Add(-time.Hour), Until: now.Add(time.Minute),
	}, []string{"sum"})
	if err != nil {
		t.Fatal(err)
	}
	if *agg.Rows[0].Values["sum"] != 4 {
		t.Errorf("weighted sum = %v, want 4", *agg.Rows[0].Values["sum"])
	}
	items, _, err := s.Samples(p.ID, Query{Identity: Identity{Name: "weighted.metric", Type: "counter"}, Since: now.Add(-time.Hour), Until: now.Add(time.Minute)}, "", 10, 0)
	if err != nil || len(items) != 1 || items[0].Environment != "production" {
		t.Errorf("samples = %+v err=%v", items, err)
	}
}
