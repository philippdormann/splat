package sentryprotocol

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEventParsedTimestampHandlesBothShapes(t *testing.T) {
	epoch := Event{Timestamp: json.RawMessage(`1700000000.123456`)}
	got := epoch.ParsedTimestamp()
	want := time.Unix(1700000000, 123456*1000).UTC()
	if diff := got.Sub(want); diff < -time.Microsecond || diff > time.Microsecond {
		// float64 can't represent fractional seconds exactly, so compare
		// within a microsecond rather than asserting bit-for-bit equality.
		t.Fatalf("epoch float: got %v, want %v (diff %v)", got, want, diff)
	}

	iso := Event{Timestamp: json.RawMessage(`"2026-01-15T10:30:00Z"`)}
	got = iso.ParsedTimestamp()
	want = time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("iso8601: got %v, want %v", got, want)
	}

	// Missing entirely - falls back to "now" rather than the zero time,
	// since an event is persisted regardless and needs *some* timestamp.
	missing := Event{}
	if time.Since(missing.ParsedTimestamp()) > time.Minute {
		t.Fatalf("expected a fallback to roughly now, got %v", missing.ParsedTimestamp())
	}
}

// Regression test: Breadcrumb.Timestamp used to be displayed via a plain
// strings.TrimSuffix(string(raw), `"`), which only strips the trailing
// quote of a JSON string and leaves a stray leading one (and does nothing
// at all for the epoch-float shape). ParsedTimestamp fixes this by sharing
// Event's real parser instead of string-munging the raw JSON.
func TestBreadcrumbParsedTimestampHandlesBothShapesAndMissing(t *testing.T) {
	b := Breadcrumb{Timestamp: json.RawMessage(`"2026-01-15T10:30:00Z"`)}
	got, ok := b.ParsedTimestamp()
	if !ok {
		t.Fatal("expected ok=true for a valid ISO8601 timestamp")
	}
	if want := time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	epoch := Breadcrumb{Timestamp: json.RawMessage(`1700000000`)}
	if got, ok := epoch.ParsedTimestamp(); !ok || !got.Equal(time.Unix(1700000000, 0).UTC()) {
		t.Fatalf("epoch shape: got %v, ok=%v", got, ok)
	}

	missing := Breadcrumb{}
	if _, ok := missing.ParsedTimestamp(); ok {
		t.Fatal("expected ok=false for a missing timestamp - must not fabricate one")
	}
}

func TestParseEventPayloadSkipsBadAndStaleBreadcrumbs(t *testing.T) {
	raw := `{"message":"oops","breadcrumbs":{"values":[
		{"timestamp":1719398400,"message":"keep"},
		{"timestamp":-5,"message":"from before 1970"},
		{"message":123,"category":"wrong type"}
	]}}`
	ev, err := ParseEventPayload([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Breadcrumbs == nil || len(ev.Breadcrumbs.Values) != 1 || ev.Breadcrumbs.Values[0].Message != "keep" {
		t.Fatalf("breadcrumbs = %+v", ev.Breadcrumbs)
	}

	// The bare-array form is accepted by older SDKs too.
	bare := `{"breadcrumbs":[{"timestamp":1719398400,"message":"keep"},{"timestamp":-5}]}`
	ev, err = ParseEventPayload([]byte(bare))
	if err != nil {
		t.Fatalf("parse bare: %v", err)
	}
	if len(ev.Breadcrumbs.Values) != 1 {
		t.Fatalf("bare breadcrumbs = %+v", ev.Breadcrumbs)
	}
}

func TestParseEventPayloadAcceptsSentryGoBareExceptionArray(t *testing.T) {
	// sentry-go marshals `exception` as []Exception, not {"values": [...]}.
	raw := `{"level":"error","exception":[{"type":"errors.errorString","value":"boom","stacktrace":{"frames":[{"filename":"main.go","function":"main","lineno":12,"in_app":true}]}}]}`
	ev, err := ParseEventPayload([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Exception == nil || len(ev.Exception.Values) != 1 {
		t.Fatalf("exception values = %+v", ev.Exception)
	}
	v := ev.Exception.Values[0]
	if v.Type != "errors.errorString" || v.Value != "boom" {
		t.Fatalf("exception = %+v", v)
	}
	if v.Stacktrace == nil || len(v.Stacktrace.Frames) != 1 || v.Stacktrace.Frames[0].Function != "main" {
		t.Fatalf("stacktrace = %+v", v.Stacktrace)
	}
}

func TestParseEventPayloadHandlesNullFields(t *testing.T) {
	raw := `{
		"message": null,
		"level": null,
		"exception": null,
		"breadcrumbs": null,
		"tags": null,
		"user": null,
		"sdk": null,
		"request": null,
		"extra": null,
		"contexts": null,
		"exception": {"values": [null, {"type": null, "value": null, "stacktrace": null}]},
		"breadcrumbs": {"values": [null, {"timestamp": null, "type": null, "category": null, "level": null, "message": null, "data": null}]}
	}`
	ev, err := ParseEventPayload([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Message.Text != "" {
		t.Fatalf("message = %q", ev.Message.Text)
	}
	if ev.Exception == nil || len(ev.Exception.Values) != 1 {
		t.Fatalf("exception values = %+v", ev.Exception)
	}
	if ev.Breadcrumbs == nil || len(ev.Breadcrumbs.Values) != 1 {
		t.Fatalf("breadcrumbs = %+v", ev.Breadcrumbs)
	}
}
