package sentryprotocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// TraceMetricBatch is the payload of an envelope item with
// {"type":"trace_metric"}: the application metrics SDKs send in batches
// (Sentry.metrics.count/gauge/distribution). Real SDKs always send the
// container form {"version":2,"items":[...]}; a bare single metric object
// and a bare array are also accepted for hand-rolled senders.
// Reference: https://develop.sentry.dev/sdk/telemetry/metrics/
type TraceMetricBatch struct {
	Items   []TraceMetric `json:"items"`
	Skipped int           `json:"-"` // malformed entries dropped while decoding; metrics only
}

// TraceMetric is one metric sample as sent, after Relay-style
// normalization: the name is sanitized to [a-zA-Z0-9_.], only known units
// survive (canonicalized), trace/span ids are lowercase hex, and
// Attributes holds the typed attribute map flattened to plain JSON
// values ({"endpoint":"/api/users","status_code":201}) so metric
// attributes filter and group exactly like log attributes. The wire
// types are counter, gauge and distribution only — the earlier "set"
// type was removed from the spec and such entries are dropped.
type TraceMetric struct {
	Timestamp  json.RawMessage `json:"timestamp"` // float seconds OR RFC3339 string
	TraceID    string          `json:"trace_id"`
	SpanID     string          `json:"span_id"`
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Value      *float64        `json:"value"`
	Unit       string          `json:"unit"`
	Attributes json.RawMessage `json:"attributes"` // flattened JSON object after parsing
	weight     float64         // 1 / sentry.client_sample_rate when valid, else 1
}

// Weight returns how many samples this one stands for, extrapolated from
// the sentry.client_sample_rate attribute the way Relay does: sums,
// counts, averages and rates are weighted by it.
func (m *TraceMetric) Weight() float64 {
	if m.weight <= 0 || math.IsInf(m.weight, 0) || math.IsNaN(m.weight) {
		return 1
	}
	return m.weight
}

// ValidType reports whether the (normalized) type is one the wire format
// defines.
func ValidMetricType(t string) bool {
	switch t {
	case "counter", "gauge", "distribution":
		return true
	}
	return false
}

// UnmarshalJSON decodes one metric entry leniently: untyped fields that
// cannot convert (e.g. a string "value") fail the entry, and semantic
// validation happens in normalizeTraceMetric. Entries that fail either
// are dropped by the batch decoder, never the whole batch.
func (m *TraceMetric) UnmarshalJSON(raw []byte) error {
	type rawMetric struct {
		Timestamp  json.RawMessage `json:"timestamp"`
		TraceID    string          `json:"trace_id"`
		SpanID     string          `json:"span_id"`
		Name       string          `json:"name"`
		Type       string          `json:"type"`
		Value      *float64        `json:"value"`
		Unit       string          `json:"unit"`
		Attributes json.RawMessage `json:"attributes"`
	}
	var r rawMetric
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	m.Timestamp, m.TraceID, m.SpanID = r.Timestamp, r.TraceID, r.SpanID
	m.Name, m.Type, m.Value, m.Unit, m.Attributes = r.Name, r.Type, r.Value, r.Unit, r.Attributes
	m.weight = 1
	return nil
}

// ParseTraceMetricBatch decodes a trace_metric item payload. A payload
// that is not a container, a single metric object or an array is a
// structural error; within a container, each malformed entry is dropped
// alone and counted in Skipped.
func ParseTraceMetricBatch(b []byte) (*TraceMetricBatch, error) {
	raw := SanitizePayload(b)
	batch := &TraceMetricBatch{}
	add := func(entry json.RawMessage) {
		if emptyRawItem(entry) {
			batch.Skipped++
			return
		}
		var m TraceMetric
		if err := json.Unmarshal(entry, &m); err != nil || !normalizeTraceMetric(&m) {
			batch.Skipped++
			return
		}
		batch.Items = append(batch.Items, m)
	}

	trimmed := strings.TrimSpace(string(raw))
	switch {
	case strings.HasPrefix(trimmed, "["):
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, fmt.Errorf("decode trace metric batch: %w", err)
		}
		for _, entry := range list {
			add(entry)
		}
	case strings.HasPrefix(trimmed, "{"):
		var obj struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("decode trace metric batch: %w", err)
		}
		if obj.Items == nil {
			// Single-object form: the top level is the metric itself.
			var probe map[string]json.RawMessage
			if err := json.Unmarshal(raw, &probe); err != nil || len(probe) == 0 {
				return nil, fmt.Errorf("decode trace metric batch: empty object")
			}
			add(raw)
			return batch, nil
		}
		for _, entry := range obj.Items {
			add(entry)
		}
	default:
		return nil, fmt.Errorf("decode trace metric batch: not an object or array")
	}
	return batch, nil
}

// normalizeTraceMetric validates and normalizes one entry in place,
// returning false when the entry must be dropped.
func normalizeTraceMetric(m *TraceMetric) bool {
	m.Type = strings.ToLower(strings.TrimSpace(m.Type))
	if !ValidMetricType(m.Type) {
		return false
	}
	if strings.TrimSpace(m.Name) == "" || m.Value == nil || math.IsNaN(*m.Value) || math.IsInf(*m.Value, 0) {
		return false
	}
	if _, ok := ParseFlexibleTimestamp(m.Timestamp); !ok {
		return false
	}
	traceID, ok := normalizeTraceID(m.TraceID)
	if !ok {
		return false
	}
	m.TraceID = traceID
	m.SpanID = normalizeSpanID(m.SpanID)
	m.Name = normalizeMetricName(m.Name)
	if m.Name == "" {
		return false
	}
	m.Unit = knownMetricUnit(m.Unit)
	m.Attributes, m.weight = flattenMetricAttributes(m.Attributes)
	return true
}

// NormalizeMetricName applies Relay's metric-name sanitization: every
// run of characters outside [a-zA-Z0-9_.] becomes one '_'.
func NormalizeMetricName(name string) string { return normalizeMetricName(name) }

func normalizeMetricName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	inRun := false
	for _, c := range name {
		allowed := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.'
		if allowed {
			b.WriteRune(c)
		} else if !inRun {
			b.WriteByte('_')
		}
		inRun = !allowed
	}
	return b.String()
}

// normalizeTraceID accepts any UUID form and stores 32 lowercase hex
// digits, as Relay's TraceId does. The nil UUID becomes a random id
// (the SDK had no active trace); anything else is not a trace id.
func normalizeTraceID(raw string) (string, bool) {
	s := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), "-", ""))
	if len(s) != 32 {
		return "", false
	}
	for _, c := range s {
		if !isHexRune(c) {
			return "", false
		}
	}
	if strings.Trim(s, "0") == "" {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", false
		}
		return hex.EncodeToString(buf[:]), true
	}
	return s, true
}

// normalizeSpanID keeps a valid nonzero 16-hex-digit span id (lowercase)
// and drops anything else to empty.
func normalizeSpanID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) != 16 || strings.Trim(s, "0") == "" {
		return ""
	}
	for _, c := range s {
		if !isHexRune(c) {
			return ""
		}
	}
	return s
}

func isHexRune(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

// knownMetricUnit returns the canonical name of a unit Relay knows.
func knownMetricUnit(unit string) string {
	switch strings.TrimSpace(unit) {
	case "nanosecond", "ns":
		return "nanosecond"
	case "microsecond":
		return "microsecond"
	case "millisecond", "ms":
		return "millisecond"
	case "second", "s":
		return "second"
	case "minute":
		return "minute"
	case "hour":
		return "hour"
	case "day":
		return "day"
	case "week":
		return "week"
	case "bit":
		return "bit"
	case "byte":
		return "byte"
	case "kilobyte":
		return "kilobyte"
	case "kibibyte":
		return "kibibyte"
	case "megabyte":
		return "megabyte"
	case "mebibyte":
		return "mebibyte"
	case "gigabyte":
		return "gigabyte"
	case "gibibyte":
		return "gibibyte"
	case "terabyte":
		return "terabyte"
	case "tebibyte":
		return "tebibyte"
	case "petabyte":
		return "petabyte"
	case "pebibyte":
		return "pebibyte"
	case "exabyte":
		return "exabyte"
	case "exbibyte":
		return "exbibyte"
	case "ratio":
		return "ratio"
	case "percent":
		return "percent"
	}
	return ""
}

// flattenMetricAttributes converts the typed attribute map
// ({"key":{"value":x,"type":"string"}}) to a flat JSON object of plain
// values, dropping attributes whose value does not match its declared
// type (Relay's normalize_attribute_types). Bare scalar values from
// hand-rolled senders are kept as-is; nested objects are dropped. It
// also extracts the sample-rate weight. Output is deterministic:
// encoding/json sorts map keys.
func flattenMetricAttributes(raw json.RawMessage) (json.RawMessage, float64) {
	weight := 1.0
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage("{}"), weight
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return json.RawMessage("{}"), weight
	}
	flat := make(map[string]json.RawMessage, len(obj))
	for key, entry := range obj {
		value, ok := flattenMetricAttribute(entry)
		if !ok {
			continue
		}
		flat[key] = value
		if key == "sentry.client_sample_rate" {
			if f, err := strconv.ParseFloat(strings.TrimSpace(string(value)), 64); err == nil && f > 0 && f <= 1 {
				if w := 1 / f; w > 0 && !math.IsInf(w, 0) {
					weight = w
				}
			}
		}
	}
	out, err := json.Marshal(flat)
	if err != nil || len(out) == 0 {
		return json.RawMessage("{}"), weight
	}
	return out, weight
}

func flattenMetricAttribute(entry json.RawMessage) (json.RawMessage, bool) {
	s := strings.TrimSpace(string(entry))
	if s == "" {
		return nil, false
	}
	if s[0] != '{' {
		// Bare value: kept verbatim (scalar or homogeneous array as sent).
		return json.RawMessage(s), true
	}
	var typed struct {
		Value json.RawMessage `json:"value"`
		Type  string          `json:"type"`
	}
	if err := json.Unmarshal(entry, &typed); err != nil || len(typed.Value) == 0 {
		return nil, false
	}
	v := strings.TrimSpace(string(typed.Value))
	switch typed.Type {
	case "string":
		var str string
		return typed.Value, json.Unmarshal(typed.Value, &str) == nil
	case "boolean":
		var b bool
		return typed.Value, json.Unmarshal(typed.Value, &b) == nil
	case "integer":
		var n json.Number
		dec := json.NewDecoder(strings.NewReader(v))
		dec.UseNumber()
		if err := dec.Decode(&n); err != nil {
			return nil, false
		}
		if _, err := n.Int64(); err != nil {
			return nil, false
		}
		return typed.Value, true
	case "double":
		var f float64
		return typed.Value, json.Unmarshal(typed.Value, &f) == nil
	case "array":
		var items []json.RawMessage
		if err := json.Unmarshal(typed.Value, &items); err != nil || !homogeneousMetricArray(items) {
			return nil, false
		}
		return typed.Value, true
	}
	return nil, false
}

func homogeneousMetricArray(items []json.RawMessage) bool {
	kind := -1
	for _, item := range items {
		s := strings.TrimSpace(string(item))
		if s == "" || s == "null" {
			continue
		}
		var k int
		switch s[0] {
		case '"':
			k = 0
		case 't', 'f':
			k = 1
		case '[', '{':
			return false
		default:
			k = 2
		}
		if kind == -1 {
			kind = k
		} else if kind != k {
			return false
		}
	}
	return true
}
