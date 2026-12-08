package sentryprotocol

import (
	"encoding/json"
	"testing"
	"time"
)

// Shape sent by @sentry/browser 11.x with traceLifecycle:"stream": the
// envelope carries a v2 span container, not a transaction item. Attributes
// are typed objects and the segment root is flagged with is_segment.
const streamedSpanContainer = `{
  "version": 2,
  "ingest_settings": {"infer_ip": "auto", "infer_user_agent": "auto"},
  "items": [
    {
      "name": "GET /api/users",
      "span_id": "a1b2c3d4e5f60718",
      "trace_id": "1e57b752bc6e4544bbaa246cd1d05dee",
      "parent_span_id": "9f8e7d6c5b4a3928",
      "start_timestamp": 1719398400.0,
      "end_timestamp": 1719398400.25,
      "is_segment": true,
      "status": "ok",
      "attributes": {
        "sentry.trace_lifecycle": {"value": "stream", "type": "string"},
        "sentry.segment.name": {"value": "GET /api/users", "type": "string"},
        "sentry.segment.id": {"value": "a1b2c3d4e5f60718", "type": "string"},
        "sentry.sdk.name": {"value": "sentry.javascript.browser", "type": "string"},
        "sentry.sdk.version": {"value": "11.4.0", "type": "string"},
        "sentry.op": {"value": "http.server", "type": "string"},
        "sentry.origin": {"value": "auto.http.browser", "type": "string"},
        "sentry.release": {"value": "web@2.1.0", "type": "string"},
        "sentry.environment": {"value": "production", "type": "string"},
        "sentry.status.message": {"value": "ok", "type": "string"},
        "http.response.status_code": {"value": 200, "type": "integer"}
      }
    },
    {
      "name": "SELECT users",
      "span_id": "b1b2c3d4e5f60719",
      "trace_id": "1e57b752bc6e4544bbaa246cd1d05dee",
      "parent_span_id": "a1b2c3d4e5f60718",
      "start_timestamp": 1719398400.01,
      "end_timestamp": 1719398400.09,
      "status": "ok",
      "attributes": {
        "sentry.op": {"value": "db.query", "type": "string"},
        "sentry.segment.id": {"value": "a1b2c3d4e5f60718", "type": "string"},
        "sentry.sdk.name": {"value": "sentry.javascript.browser", "type": "string"}
      }
    }
  ]
}`

func TestParseSpanContainer(t *testing.T) {
	container, err := ParseSpanContainer([]byte(streamedSpanContainer))
	if err != nil {
		t.Fatal(err)
	}
	if container.Version != 2 || len(container.Items) != 2 {
		t.Fatalf("container = version %d, %d items", container.Version, len(container.Items))
	}
	root := &container.Items[0]
	if !root.IsSegment || root.SegmentID() != "a1b2c3d4e5f60718" {
		t.Fatalf("root = is_segment %v, segment %q", root.IsSegment, root.SegmentID())
	}
	if root.TransactionName() != "GET /api/users" || root.Op() != "http.server" {
		t.Fatalf("name/op = %q/%q", root.TransactionName(), root.Op())
	}
	if root.Platform() != "javascript" || SDKLanguage("sentry.python.django") != "python" || SDKLanguage("weird") != "" {
		t.Fatalf("platform = %q", root.Platform())
	}
	if root.Attribute("sentry.release") != "web@2.1.0" || root.Attribute("http.response.status_code") != "200" {
		t.Fatalf("attributes = release %q, status code %q", root.Attribute("sentry.release"), root.Attribute("http.response.status_code"))
	}
	if root.Attribute("missing") != "" {
		t.Fatalf("missing attribute = %q", root.Attribute("missing"))
	}
	if got := root.NormalizedStatus(); got != "ok" {
		t.Fatalf("status = %q, want ok", got)
	}
	start, end := root.StartEnd()
	if !start.Equal(time.Unix(1719398400, 0).UTC()) || end.Sub(start).Milliseconds() != 250 {
		t.Fatalf("start/end = %v/%v", start, end)
	}

	child := container.Items[1]
	if child.IsSegment || child.SegmentID() != root.SpanID {
		t.Fatalf("child = is_segment %v, segment %q", child.IsSegment, child.SegmentID())
	}
	span := child.AsSpan()
	if span.SpanID != "b1b2c3d4e5f60719" || span.ParentSpanID != root.SpanID || span.Op != "db.query" || span.Description != "SELECT users" {
		t.Fatalf("span = %+v", span)
	}
	if d := span.DurationMS(); d < 79.9 || d > 80.1 {
		t.Fatalf("duration = %v", d)
	}
}

func TestParseSpanContainerSkipsMalformedEntries(t *testing.T) {
	payload := `{"version":2,"items":[
		{"name":"root","span_id":"aaaaaaaaaaaaaaaa","trace_id":"t","start_timestamp":1719398400,
			"end_timestamp":1719398400.25,"is_segment":true,"status":"ok"},
		{"name":"bad id","span_id":123,"trace_id":"t"},
		null,
		{"name":"child","span_id":"bbbbbbbbbbbbbbbb","trace_id":"t","parent_span_id":"aaaaaaaaaaaaaaaa",
			"start_timestamp":1719398400.01,"end_timestamp":1719398400.09},
		{"name":"bad attributes","span_id":"cccccccccccccccc","attributes":[]}
	]}`
	container, err := ParseSpanContainer([]byte(payload))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(container.Items) != 2 || container.Skipped != 3 {
		t.Fatalf("items = %d, skipped = %d: %+v", len(container.Items), container.Skipped, container.Items)
	}
	if container.Version != 2 || !container.Items[0].IsSegment || container.Items[0].Name != "root" {
		t.Fatalf("root = %+v (version %d)", container.Items[0], container.Version)
	}
	if container.Items[1].SpanID != "bbbbbbbbbbbbbbbb" || container.Items[1].ParentSpanID != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("child = %+v", container.Items[1])
	}
	// A structurally invalid container still fails as a whole.
	if _, err := ParseSpanContainer([]byte(`{"items":{"not":"a list"}}`)); err == nil {
		t.Fatal("non-array items should fail the container")
	}
}

func TestStreamedSpanStatusFromAttribute(t *testing.T) {
	root := StreamedSpan{
		Status: "ok", // the flag can lag behind a status set during load
		Attributes: map[string]json.RawMessage{
			"sentry.status.message": json.RawMessage(`{"value":"internal_error","type":"string"}`),
		},
	}
	if got := root.NormalizedStatus(); got != "error" {
		t.Fatalf("status = %q, want error", got)
	}
	root.Attributes["sentry.status.message"] = json.RawMessage(`{"value":"ok","type":"string"}`)
	if got := root.NormalizedStatus(); got != "ok" {
		t.Fatalf("status = %q, want ok", got)
	}
	// Bare scalar attributes also occur with older or hand-rolled senders.
	root.Attributes = map[string]json.RawMessage{
		"sentry.status.message": json.RawMessage(`"cancelled"`),
		"sentry.sdk.name":       json.RawMessage(`"sentry.javascript.nextjs"`),
	}
	if got := root.NormalizedStatus(); got != "error" || root.Platform() != "javascript" {
		t.Fatalf("bare attributes = %q/%q", got, root.Platform())
	}
	delete(root.Attributes, "sentry.status.message")
	root.Status = "error"
	if got := root.NormalizedStatus(); got != "error" {
		t.Fatalf("flag fallback = %q, want error", got)
	}
}
