package sentryprotocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// LogBatch is the payload of an envelope item with {"type":"log"}: the
// shape SDKs with logs enabled (sentry_sdk.logger.* / Sentry.logger.*)
// send. Reference: https://develop.sentry.dev/sdk/telemetry/logs/
//
// Fields are parsed defensively: firmware-era SDKs disagree on names
// ("body" vs "message", "severity_text" vs "level"), so every accessor
// below falls back rather than failing the batch.
type LogBatch struct {
	Items   []LogRecord `json:"items"`
	Skipped int         `json:"-"` // malformed entries dropped while decoding; metrics only
}

type LogRecord struct {
	Timestamp      json.RawMessage `json:"timestamp"` // float seconds OR ISO8601 string
	TraceID        string          `json:"trace_id"`
	SpanID         string          `json:"span_id"`
	SeverityNumber *int            `json:"severity_number"`
	SeverityText   string          `json:"severity_text"`
	Level          string          `json:"level"`
	Body           string          `json:"body"`
	Message        string          `json:"message"`
	Attributes     json.RawMessage `json:"attributes"`
}

// ParsedTimestamp converts the record's timestamp, falling back to now -
// a log line is persisted regardless, so it needs *some* timestamp.
func (l *LogRecord) ParsedTimestamp() time.Time {
	if t, ok := parseFlexibleTimestamp(l.Timestamp); ok {
		return t
	}
	return time.Now().UTC()
}

// severityText maps an OTel-style severity number (1-24) to a Sentry log
// level. Only used when the SDK sent no usable text level.
func severityText(n int) string {
	switch {
	case n >= 21:
		return "fatal"
	case n >= 17:
		return "error"
	case n >= 13:
		return "warn"
	case n >= 9:
		return "info"
	case n >= 5:
		return "debug"
	case n >= 1:
		return "trace"
	default:
		return "info"
	}
}

// NormalizedLevel normalizes the record's level to a lowercase Sentry level,
// defaulting to info for an unknown one.
func (l *LogRecord) NormalizedLevel() string {
	for _, cand := range []string{l.SeverityText, l.Level} {
		if lvl := normalizeLogLevel(cand); lvl != "" {
			return lvl
		}
	}
	if l.SeverityNumber != nil {
		return severityText(*l.SeverityNumber)
	}
	return "info"
}

func normalizeLogLevel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "trace":
		return "trace"
	case "debug":
		return "debug"
	case "info", "information", "log":
		return "info"
	case "warn", "warning":
		return "warn"
	case "error", "err":
		return "error"
	case "fatal", "critical", "dpanic", "panic":
		return "fatal"
	default:
		return ""
	}
}

// Text returns the log body, tolerating both field names.
func (l *LogRecord) Text() string {
	if l.Body != "" {
		return l.Body
	}
	return l.Message
}

// emptyRawItem reports a blank or null slot in a container's items list.
func emptyRawItem(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// UnmarshalJSON skips a single malformed log entry instead of failing the
// whole batch; SDKs have been known to send one bad field in a large flush.
// Skipped entries are counted so ingestion can still report them.
func (b *LogBatch) UnmarshalJSON(raw []byte) error {
	var obj struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("decode log batch: %w", err)
	}
	b.Items = nil
	b.Skipped = 0
	for _, rawItem := range obj.Items {
		if emptyRawItem(rawItem) {
			b.Skipped++
			continue
		}
		var rec LogRecord
		if err := json.Unmarshal(rawItem, &rec); err != nil {
			b.Skipped++
			continue
		}
		b.Items = append(b.Items, rec)
	}
	return nil
}

// ParseLogBatch decodes a single log-item payload.
func ParseLogBatch(b []byte) (*LogBatch, error) {
	var batch LogBatch
	if err := json.Unmarshal(SanitizePayload(b), &batch); err != nil {
		return nil, fmt.Errorf("decode log batch: %w", err)
	}
	return &batch, nil
}

// Transaction is the subset of Sentry's transaction event schema this
// collector stores: identity, timing, trace context, and the span list.
// Measurements, profiling sidecars, and request/user blobs ride along
// unparsed - this is an error tracker with trace visibility, not APM.
// Reference: https://develop.sentry.dev/sdk/telemetry/traces/
type Transaction struct {
	EventID        string          `json:"event_id"`
	Name           string          `json:"transaction"`
	Platform       string          `json:"platform"`
	Release        string          `json:"release"`
	Environment    string          `json:"environment"`
	StartTimestamp json.RawMessage `json:"start_timestamp"`
	Timestamp      json.RawMessage `json:"timestamp"` // end timestamp
	Contexts       json.RawMessage `json:"contexts"`
	Spans          Spans           `json:"spans"`
	Measurements   json.RawMessage `json:"measurements"`
}

// WebVitals extracts LCP/INP/CLS/FCP/TTFB from a transaction's measurements.
// Missing or malformed values come back as zero.
func (t *Transaction) WebVitals() (lcp, inp, cls, fcp, ttfb float64) {
	if len(t.Measurements) == 0 {
		return
	}
	var m map[string]struct {
		Value float64 `json:"value"`
		Unit  string  `json:"unit"`
	}
	if err := json.Unmarshal(t.Measurements, &m); err != nil {
		return
	}
	get := func(key string) float64 {
		if v, ok := m[key]; ok {
			return v.Value
		}
		return 0
	}
	return get("lcp"), get("inp"), get("cls"), get("fcp"), get("ttfb")
}

// TraceContext is the decoded contexts.trace object.
type TraceContext struct {
	TraceID      string `json:"trace_id"`
	SpanID       string `json:"span_id"`
	ParentSpanID string `json:"parent_span_id"`
	Op           string `json:"op"`
	Status       string `json:"status"`
}

func (t *Transaction) Trace() TraceContext {
	var wrapper struct {
		Trace TraceContext `json:"trace"`
	}
	if len(t.Contexts) == 0 {
		return TraceContext{}
	}
	if err := json.Unmarshal(t.Contexts, &wrapper); err != nil {
		return TraceContext{}
	}
	return wrapper.Trace
}

// Spans is a transaction's span list. A malformed or pre-1970 entry is
// skipped on its own rather than discarding the whole transaction.
type Spans []Span

func (s *Spans) UnmarshalJSON(raw []byte) error {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return fmt.Errorf("spans: %w", err)
	}
	out := make(Spans, 0, len(list))
	for _, rawSpan := range list {
		// Skip null slots so they don't become zero-value spans.
		if emptyRawItem(rawSpan) {
			continue
		}
		var sp Span
		if err := json.Unmarshal(rawSpan, &sp); err != nil {
			continue
		}
		if IsStale(sp.StartTimestamp) || IsStale(sp.Timestamp) {
			continue
		}
		out = append(out, sp)
	}
	*s = out
	return nil
}

// Span is one entry of a transaction's spans array.
type Span struct {
	TraceID        string          `json:"trace_id"`
	SpanID         string          `json:"span_id"`
	ParentSpanID   string          `json:"parent_span_id"`
	Op             string          `json:"op"`
	Description    string          `json:"description"`
	Status         string          `json:"status"`
	StartTimestamp json.RawMessage `json:"start_timestamp"`
	Timestamp      json.RawMessage `json:"timestamp"` // end timestamp
	Tags           Tags            `json:"tags"`
	Data           json.RawMessage `json:"data"`
}

// StartEnd resolves the span's time range; missing ends fall back to the
// start so duration math never goes negative or NaN.
func (s *Span) StartEnd() (start, end time.Time) {
	start, _ = parseFlexibleTimestamp(s.StartTimestamp)
	end, ok := parseFlexibleTimestamp(s.Timestamp)
	if !ok {
		end = start
	}
	return start, end
}

// DurationMS is the span's wall time in milliseconds, floored at 0.
func (s *Span) DurationMS() float64 {
	start, end := s.StartEnd()
	if d := end.Sub(start).Seconds() * 1000; d > 0 {
		return d
	}
	return 0
}

// Stale reports a transaction dated before 1970 (either end), which Relay
// drops along with such spans and breadcrumbs.
func (t *Transaction) Stale() bool {
	return IsStale(t.StartTimestamp) || IsStale(t.Timestamp)
}

// ParseTransaction decodes a single transaction-item payload.
func ParseTransaction(b []byte) (*Transaction, error) {
	var t Transaction
	if err := json.Unmarshal(SanitizePayload(b), &t); err != nil {
		return nil, fmt.Errorf("decode transaction: %w", err)
	}
	return &t, nil
}
