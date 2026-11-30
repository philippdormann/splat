package traces

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

const streamedTraceID = "1e57b752bc6e4544bbaa246cd1d05dee"
const streamedRootID = "a1b2c3d4e5f60718"

// streamSpan builds one v2 streamed span in the shape @sentry/browser 11.x
// sends: typed attributes, an explicit is_segment flag and end_timestamp.
func streamSpan(name, spanID, parent, segmentID string, isSegment bool, start, end float64, extra string) string {
	attrs := []string{
		fmt.Sprintf(`"sentry.segment.id": {"value": %q, "type": "string"}`, segmentID),
		`"sentry.sdk.name": {"value": "sentry.javascript.browser", "type": "string"}`,
		`"sentry.sdk.version": {"value": "11.4.0", "type": "string"}`,
	}
	if isSegment {
		attrs = append(attrs,
			fmt.Sprintf(`"sentry.segment.name": {"value": %q, "type": "string"}`, name),
			`"sentry.op": {"value": "http.server", "type": "string"}`,
			`"sentry.release": {"value": "web@2.1.0", "type": "string"}`,
			`"sentry.environment": {"value": "production", "type": "string"}`,
			`"sentry.status.message": {"value": "ok", "type": "string"}`,
		)
	} else if extra != "" {
		attrs = append(attrs, extra)
	}
	return fmt.Sprintf(`{
		"name": %q, "span_id": %q, "trace_id": %q, "parent_span_id": %q,
		"start_timestamp": %v, "end_timestamp": %v, "is_segment": %v, "status": "ok",
		"attributes": {%s}
	}`, name, spanID, streamedTraceID, parent, start, end, isSegment, strings.Join(attrs, ","))
}

func streamContainer(spans ...string) []sentryprotocol.StreamedSpan {
	payload := `{"version":2,"items":[` + strings.Join(spans, ",") + `]}`
	container, err := sentryprotocol.ParseSpanContainer([]byte(payload))
	if err != nil {
		panic(err)
	}
	return container.Items
}

func newStreamStore(t *testing.T) *Store {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "stream.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

var uuidv8Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestStreamedSegmentAssemblesTransaction(t *testing.T) {
	s := newStreamStore(t)

	// Children arrive first, before the segment root is finished.
	children := streamContainer(
		streamSpan("SELECT users", "b1b2c3d4e5f60719", streamedRootID, streamedRootID, false, 1719398400.01, 1719398400.09, `"sentry.op": {"value": "db.query", "type": "string"}`),
		streamSpan("GET /assets/app.js", "c1b2c3d4e5f60720", streamedRootID, streamedRootID, false, 1719398400.1, 1719398400.18, `"sentry.op": {"value": "resource", "type": "string"}`),
	)
	if n, err := s.IngestSpans(1, "production", children); err != nil || n != 0 {
		t.Fatalf("children before root = %d, %v", n, err)
	}
	if recent, err := s.Recent(1, 10, time.Time{}); err != nil || len(recent) != 0 {
		t.Fatalf("transactions before root = %v, %v", recent, err)
	}

	root := streamContainer(streamSpan("GET /api/users", streamedRootID, "", streamedRootID, true, 1719398400.0, 1719398400.25, ""))
	if n, err := s.IngestSpans(1, "production", root); err != nil || n != 2 {
		t.Fatalf("root = %d spans, %v", n, err)
	}

	recent, err := s.Recent(1, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("recent = %v, %v", recent, err)
	}
	txn := recent[0]
	wantID := syntheticEventID(1, streamedTraceID, streamedRootID)
	if txn.EventID != wantID || !uuidv8Pattern.MatchString(txn.EventID) {
		t.Fatalf("event id = %q, want UUIDv8 %q", txn.EventID, wantID)
	}
	if txn.Name != "GET /api/users" || txn.Status != "ok" || txn.Platform != "javascript" {
		t.Fatalf("txn = %+v", txn)
	}
	if txn.Release != "web@2.1.0" || txn.Environment != "production" || txn.SpanCount != 2 {
		t.Fatalf("txn metadata = %+v", txn)
	}
	if d := txn.DurationMS; d < 249.9 || d > 250.1 {
		t.Fatalf("duration = %v", d)
	}

	txns, spans, err := s.Trace(1, streamedTraceID)
	if err != nil || len(txns) != 1 || len(spans) != 2 {
		t.Fatalf("trace = %d/%d, %v", len(txns), len(spans), err)
	}
	if spans[0].SpanID != "b1b2c3d4e5f60719" || spans[0].ParentSpanID != streamedRootID || spans[0].Op != "db.query" {
		t.Fatalf("span = %+v", spans[0])
	}

	// Retrying the same root and children must not duplicate anything.
	if _, err := s.IngestSpans(1, "production", append(root, children...)); err != nil {
		t.Fatal(err)
	}
	_, spans, err = s.Trace(1, streamedTraceID)
	if err != nil || len(spans) != 2 {
		t.Fatalf("duplicate delivery = %d spans, %v", len(spans), err)
	}
}

func TestLateStreamedSpanJoinsSegment(t *testing.T) {
	s := newStreamStore(t)
	root := streamContainer(streamSpan("GET /api/users", streamedRootID, "", streamedRootID, true, 1719398400.0, 1719398400.25, ""))
	child := streamSpan("fetch /api/items", "b1b2c3d4e5f60719", streamedRootID, streamedRootID, false, 1719398400.05, 1719398400.12, `"sentry.op": {"value": "http.client", "type": "string"}`)
	if n, err := s.IngestSpans(1, "production", append(root, streamContainer(child)...)); err != nil || n != 1 {
		t.Fatalf("first batch = %d, %v", n, err)
	}

	// LCP is reported well after the navigation segment root finished.
	lcp := streamContainer(streamSpan("LCP", "d1b2c3d4e5f60721", streamedRootID, streamedRootID, false, 1719398400.3, 1719398400.9, `"sentry.op": {"value": "ui.event", "type": "string"}`))
	if n, err := s.IngestSpans(1, "production", lcp); err != nil || n != 1 {
		t.Fatalf("late span = %d, %v", n, err)
	}

	recent, err := s.Recent(1, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("recent = %v, %v", recent, err)
	}
	if recent[0].SpanCount != 2 || recent[0].DurationMS < 899.9 || recent[0].DurationMS > 900.1 {
		t.Fatalf("extended txn = %+v", recent[0])
	}
	if got := recent[0].End.Sub(time.Unix(1719398400, 0).UTC()); got < 899*time.Millisecond {
		t.Fatalf("end = %v after start", got)
	}
	_, spans, err := s.Trace(1, streamedTraceID)
	if err != nil || len(spans) != 2 || spans[1].SpanID != "d1b2c3d4e5f60721" {
		t.Fatalf("late spans = %+v, %v", spans, err)
	}
}

func TestStreamedRootStatusFromAttribute(t *testing.T) {
	s := newStreamStore(t)
	const segmentID = "e1b2c3d4e5f60722"
	rootJSON := strings.Replace(
		streamSpan("GET /broken", segmentID, "", segmentID, true, 1719398400.0, 1719398400.25, ""),
		`"sentry.status.message": {"value": "ok", "type": "string"}`,
		`"sentry.status.message": {"value": "internal_error", "type": "string"}`, 1)
	child := streamSpan("db", "f1b2c3d4e5f60723", segmentID, segmentID, false, 1719398400.05, 1719398400.1,
		`"sentry.op": {"value": "db.query", "type": "string"}`)
	container, err := sentryprotocol.ParseSpanContainer([]byte(`{"version":2,"items":[` + rootJSON + `,` + child + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IngestSpans(1, "production", container.Items); err != nil {
		t.Fatal(err)
	}
	recent, err := s.Recent(1, 10, time.Time{})
	if err != nil || len(recent) != 1 || recent[0].Status != "error" {
		t.Fatalf("recent = %v, %v", recent, err)
	}
}

func TestSyntheticEventIDIsUUIDv8(t *testing.T) {
	id := syntheticEventID(1, streamedTraceID, streamedRootID)
	if !uuidv8Pattern.MatchString(id) {
		t.Fatalf("id = %q is not an RFC 9562 UUIDv8", id)
	}
	if id != syntheticEventID(1, streamedTraceID, streamedRootID) {
		t.Fatal("event id is not stable for the same segment")
	}
	if id == syntheticEventID(1, streamedTraceID, "f1b2c3d4e5f60722") || id == syntheticEventID(2, streamedTraceID, streamedRootID) {
		t.Fatal("different segments must get different event ids")
	}
	// A truncated SHA-256 has no version/variant bits and no dashes.
	if len(id) != 36 {
		t.Fatalf("id length = %d", len(id))
	}
}
