package sentryprotocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// SpanContainer is the payload of an envelope item with
// {"type":"span","content_type":"application/vnd.sentry.items.span.v2+json"}.
// JS SDK v11 emits one of these per batch of finished spans when
// traceLifecycle is "stream"; no "transaction" item is sent at all, so the
// segment root has to be reassembled into a transaction by the collector.
// Reference: https://develop.sentry.dev/sdk/telemetry/traces/
type SpanContainer struct {
	Version int            `json:"version"`
	Items   []StreamedSpan `json:"items"`
	Skipped int            `json:"-"` // malformed entries dropped while decoding; metrics only
}

// StreamedSpan is one v2 streamed span. Unlike the spans embedded in a
// transaction event, its name lives in "name", its end in "end_timestamp",
// and its op/status/environment in typed attributes rather than top-level
// fields. The "is_segment" flag marks the span that stands in for the
// transaction; every span of the segment carries "sentry.segment.id".
type StreamedSpan struct {
	Name           string                     `json:"name"`
	TraceID        string                     `json:"trace_id"`
	SpanID         string                     `json:"span_id"`
	ParentSpanID   string                     `json:"parent_span_id"`
	StartTimestamp json.RawMessage            `json:"start_timestamp"`
	EndTimestamp   json.RawMessage            `json:"end_timestamp"`
	IsSegment      bool                       `json:"is_segment"`
	Status         string                     `json:"status"`
	Attributes     map[string]json.RawMessage `json:"attributes"`
}

// UnmarshalJSON skips a single malformed span instead of failing the whole
// container: one bad entry in a large flush must not cost the other spans.
// Skipped entries are counted so ingestion can still report them.
func (c *SpanContainer) UnmarshalJSON(raw []byte) error {
	var obj struct {
		Version int               `json:"version"`
		Items   []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("decode span container: %w", err)
	}
	c.Version = obj.Version
	c.Items = nil
	c.Skipped = 0
	for _, rawItem := range obj.Items {
		if emptyRawItem(rawItem) {
			c.Skipped++
			continue
		}
		var span StreamedSpan
		if err := json.Unmarshal(rawItem, &span); err != nil {
			c.Skipped++
			continue
		}
		c.Items = append(c.Items, span)
	}
	return nil
}

// ParseSpanContainer decodes a span item's container payload.
func ParseSpanContainer(b []byte) (*SpanContainer, error) {
	var container SpanContainer
	if err := json.Unmarshal(SanitizePayload(b), &container); err != nil {
		return nil, fmt.Errorf("decode span container: %w", err)
	}
	return &container, nil
}

// Attribute returns the string form of a typed attribute. SDKs serialize
// attributes as {"value":...,"type":"string"}; older and hand-rolled senders
// sometimes use a bare scalar, so both shapes are accepted.
func (s *StreamedSpan) Attribute(key string) string {
	raw, ok := s.Attributes[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var typed struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(raw, &typed); err == nil && len(typed.Value) > 0 && string(typed.Value) != "null" {
		raw = typed.Value
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var value any
	if err := json.Unmarshal(raw, &value); err == nil && value != nil {
		return fmt.Sprint(value)
	}
	return ""
}

// SegmentID identifies the segment this span belongs to. The root's span id
// is the natural key; SDKs also put it in the "sentry.segment.id" attribute.
func (s *StreamedSpan) SegmentID() string {
	if id := s.Attribute("sentry.segment.id"); id != "" {
		return id
	}
	return s.SpanID
}

// TransactionName is the segment name the SDK assigned to the equivalent
// transaction. Root spans use "name", but the attribute is a useful fallback
// for late, re-emitted segments whose name was inferred after the fact.
func (s *StreamedSpan) TransactionName() string {
	if s.Name != "" {
		return s.Name
	}
	return s.Attribute("sentry.segment.name")
}

// Op returns the span operation from the "sentry.op" attribute.
func (s *StreamedSpan) Op() string { return s.Attribute("sentry.op") }

// Platform derives Sentry's platform from the SDK name: the JS SDK reports
// "sentry.javascript.browser", whose language segment is "javascript".
func (s *StreamedSpan) Platform() string { return SDKLanguage(s.Attribute("sentry.sdk.name")) }

// SDKLanguage extracts the language portion of an SDK name such as
// "sentry.python.django" or "sentry.javascript.nextjs".
func SDKLanguage(name string) string {
	parts := strings.Split(name, ".")
	if len(parts) >= 2 && parts[0] == "sentry" {
		return parts[1]
	}
	return ""
}

// NormalizedStatus maps the segment root's "sentry.status.message" attribute
// to the binary status the trace pages understand. The attribute wins over
// the top-level "status" flag because it carries the SDK's final decision
// after any late status updates (e.g. an error observed during load).
func (s *StreamedSpan) NormalizedStatus() string {
	if msg := s.Attribute("sentry.status.message"); msg != "" {
		if msg == "ok" {
			return "ok"
		}
		return "error"
	}
	if s.Status == "error" {
		return "error"
	}
	return "ok"
}

// StartEnd resolves the span's time range, falling back to the start when
// the SDK omitted an end timestamp.
func (s *StreamedSpan) StartEnd() (start, end time.Time) {
	start, _ = ParseFlexibleTimestamp(s.StartTimestamp)
	end, ok := ParseFlexibleTimestamp(s.EndTimestamp)
	if !ok {
		end = start
	}
	return start, end
}

// AsSpan converts a streamed span to the span shape the traces store keeps.
func (s *StreamedSpan) AsSpan() Span {
	return Span{
		TraceID:        s.TraceID,
		SpanID:         s.SpanID,
		ParentSpanID:   s.ParentSpanID,
		Op:             s.Op(),
		Description:    s.Name,
		Status:         s.Status,
		StartTimestamp: s.StartTimestamp,
		Timestamp:      s.EndTimestamp,
	}
}
