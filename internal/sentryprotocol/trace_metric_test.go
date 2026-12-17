package sentryprotocol

import (
	"strings"
	"testing"
)

const testTraceID = "5b8efff798038103d269b633813fc60c"

func metricContainer(items ...string) []byte {
	return []byte(`{"version":2,"items":[` + strings.Join(items, ",") + `]}`)
}

func TestParseTraceMetricBatchValidTypes(t *testing.T) {
	body := metricContainer(
		`{"timestamp":1746456149.019,"trace_id":"`+testTraceID+`","span_id":"B0E6F15B45C36B12","name":"api.requests","value":1,"type":"counter","attributes":{"endpoint":{"value":"/api/users","type":"string"},"status_code":{"value":201,"type":"integer"}}}`,
		`{"timestamp":"2026-01-02T03:04:05Z","trace_id":"`+testTraceID+`","name":"db.pool.active","value":42,"unit":"ms","type":"gauge","attributes":{"pool":{"value":"main","type":"string"}}}`,
		`{"timestamp":1746456149.02,"trace_id":"`+testTraceID+`","name":"page.load_time","value":245.7,"unit":"millisecond","type":"distribution"}`,
	)
	batch, err := ParseTraceMetricBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Skipped != 0 || len(batch.Items) != 3 {
		t.Fatalf("items=%d skipped=%d, want 3/0", len(batch.Items), batch.Skipped)
	}
	c := batch.Items[0]
	if c.Type != "counter" || c.Name != "api.requests" || c.Value == nil || *c.Value != 1 {
		t.Errorf("counter = %+v", c)
	}
	if c.SpanID != "b0e6f15b45c36b12" {
		t.Errorf("span id not lowercased: %q", c.SpanID)
	}
	ts, ok := ParseFlexibleTimestamp(c.Timestamp)
	if !ok || ts.Unix() != 1746456149 {
		t.Errorf("timestamp = %v ok=%v", ts, ok)
	}
	flat := string(c.Attributes)
	if !strings.Contains(flat, `"endpoint":"/api/users"`) || !strings.Contains(flat, `"status_code":201`) {
		t.Errorf("attributes not flattened: %s", flat)
	}
	g := batch.Items[1]
	if g.Unit != "millisecond" {
		t.Errorf("gauge unit ms should canonicalize, got %q", g.Unit)
	}
	if d := batch.Items[2]; d.Unit != "millisecond" || d.Type != "distribution" {
		t.Errorf("distribution = %+v", d)
	}
}

func TestParseTraceMetricBatchSkipsBadEntries(t *testing.T) {
	body := metricContainer(
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","name":"ok.metric","value":1,"type":"counter"}`,
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","name":"bad.value","value":"one","type":"counter"}`,
		`null`,
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","name":"bad.type","value":1,"type":"set"}`,
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","value":1,"type":"counter"}`,
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","name":"missing.value","type":"counter"}`,
		`{"timestamp":1746456149,"trace_id":"not-a-trace","name":"bad.trace","value":1,"type":"counter"}`,
		`{"timestamp":1746456149,"trace_id":"`+testTraceID+`","name":"still.ok","value":2.5,"type":"gauge"}`,
	)
	batch, err := ParseTraceMetricBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Items) != 2 {
		t.Fatalf("items = %d, want 2 usable entries", len(batch.Items))
	}
	if batch.Skipped != 6 {
		t.Errorf("skipped = %d, want 6", batch.Skipped)
	}
	if batch.Items[0].Name != "ok.metric" || batch.Items[1].Name != "still.ok" {
		t.Errorf("kept entries = %q, %q", batch.Items[0].Name, batch.Items[1].Name)
	}
}

func TestParseTraceMetricBatchSingleForm(t *testing.T) {
	body := []byte(`{"timestamp":1746456149,"trace_id":"` + testTraceID + `","name":"single.metric","value":7,"type":"gauge","unit":"byte"}`)
	batch, err := ParseTraceMetricBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Items) != 1 || batch.Items[0].Name != "single.metric" {
		t.Fatalf("single form = %+v", batch.Items)
	}
}

func TestParseTraceMetricBatchNormalization(t *testing.T) {
	body := metricContainer(
		`{"timestamp":1746456149,"trace_id":"5B8EFFF7-9803-8103-D269-B633813FC60C","name":"orders  created!!now","value":1,"type":"Counter","unit":"furlong","attributes":{"keep":{"value":"yes","type":"string"},"drop":{"value":1,"type":"string"},"bare":"scalar","sentry.client_sample_rate":{"value":0.5,"type":"double"}}}`,
		`{"timestamp":1746456149,"trace_id":"00000000-0000-0000-0000-000000000000","span_id":"0000000000000000","name":"nil.trace","value":1,"type":"counter"}`,
	)
	batch, err := ParseTraceMetricBatch(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Items) != 2 {
		t.Fatalf("items = %d skipped=%d", len(batch.Items), batch.Skipped)
	}
	m := batch.Items[0]
	if m.Name != "orders_created_now" {
		t.Errorf("name = %q", m.Name)
	}
	if m.Type != "counter" {
		t.Errorf("type = %q", m.Type)
	}
	if m.Unit != "" {
		t.Errorf("unknown unit should drop, got %q", m.Unit)
	}
	if m.TraceID != testTraceID {
		t.Errorf("trace id = %q", m.TraceID)
	}
	flat := string(m.Attributes)
	if !strings.Contains(flat, `"keep":"yes"`) || strings.Contains(flat, `"drop"`) || !strings.Contains(flat, `"bare":"scalar"`) {
		t.Errorf("flat attrs = %s", flat)
	}
	if got := m.Weight(); got != 2 {
		t.Errorf("weight = %v, want 2", got)
	}
	nilTrace := batch.Items[1]
	if len(nilTrace.TraceID) != 32 || strings.Trim(nilTrace.TraceID, "0") == "" {
		t.Errorf("nil trace should be replaced randomly, got %q", nilTrace.TraceID)
	}
	if nilTrace.SpanID != "" {
		t.Errorf("zero span id should drop, got %q", nilTrace.SpanID)
	}
	if got := nilTrace.Weight(); got != 1 {
		t.Errorf("default weight = %v", got)
	}
}

func TestParseTraceMetricBatchWholeInvalid(t *testing.T) {
	if _, err := ParseTraceMetricBatch([]byte(`{"items":`)); err == nil {
		t.Error("truncated container should error")
	}
	if _, err := ParseTraceMetricBatch([]byte(`42`)); err == nil {
		t.Error("scalar payload should error")
	}
	// An empty items list is a structurally valid, empty batch.
	batch, err := ParseTraceMetricBatch(metricContainer())
	if err != nil || len(batch.Items) != 0 || batch.Skipped != 0 {
		t.Errorf("empty batch = %+v err=%v", batch, err)
	}
}

func TestTraceMetricEnvelopeSizeLimitKept(t *testing.T) {
	total, perItem := itemSizeLimit(ItemHeader{Type: "trace_metric", ContentType: "application/vnd.sentry.items.trace-metric+json"})
	if total != 12*miB || perItem != miB {
		t.Errorf("limits = %d/%d", total, perItem)
	}
}
