package sentryprotocol

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSanitizePayloadStripsOnlyNULs(t *testing.T) {
	raw := []byte("{\"message\":\"a\\u0000b\x00c\",\"n\":1234.5678,\"literal\":\"\\\\u0000\"}")
	want := `{"message":"abc","n":1234.5678,"literal":"\\u0000"}`
	got := SanitizePayload(raw)
	if string(got) != want {
		t.Fatalf("sanitized = %q, want %q", got, want)
	}
	if !bytes.Equal(SanitizePayload(got), got) {
		t.Fatal("sanitizing twice changed the payload")
	}
	var obj map[string]any
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("sanitized payload is not valid JSON: %v", err)
	}
	if obj["n"].(float64) != 1234.5678 {
		t.Fatalf("number changed: %v", obj["n"])
	}
}

func TestParseEventPayloadSanitizesNULs(t *testing.T) {
	ev, err := ParseEventPayload([]byte(`{"message":"a\u0000b","tags":{"k":"v\u0000w"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ev.Message.Text != "ab" {
		t.Fatalf("message = %q", ev.Message.Text)
	}
	if ev.Tags["k"] != "vw" {
		t.Fatalf("tag = %q", ev.Tags["k"])
	}
}

func TestClampCountsRunes(t *testing.T) {
	if got := Clamp("abcdef", 3); got != "abc" {
		t.Fatalf("ascii clamp = %q", got)
	}
	if got := Clamp("äöü!", 2); got != "äö" {
		t.Fatalf("rune clamp = %q", got)
	}
	if got := Clamp("short", 10); got != "short" {
		t.Fatalf("short clamp = %q", got)
	}
}

func TestNormalizeLevelFallsBackForUnknown(t *testing.T) {
	for raw, want := range map[string]string{
		"": "error", "nonsense": "error", "WARNING": "warning",
		"warn": "warning", "log": "info", "critical": "fatal",
	} {
		if got := NormalizeLevel(raw, "error"); got != want {
			t.Errorf("NormalizeLevel(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestIsStale(t *testing.T) {
	for _, raw := range []string{`-5`, `"1969-12-31T23:59:59Z"`} {
		if !IsStale(json.RawMessage(raw)) {
			t.Errorf("%s should be stale", raw)
		}
	}
	for _, raw := range []string{`0`, `1719398400`, `"2024-06-26T12:00:00Z"`, `""`, `null`} {
		if IsStale(json.RawMessage(raw)) {
			t.Errorf("%s should not be stale", raw)
		}
	}
	if bad, ok := parseFlexibleTimestamp(json.RawMessage(`"10000-01-01T00:00:00Z"`)); ok || !bad.IsZero() {
		t.Fatalf("out-of-range year parsed as %v", bad)
	}
	t1, ok := parseFlexibleTimestamp(json.RawMessage(`"2026-10-19T09:50:34"`))
	if !ok || t1.Location() != time.UTC {
		t.Fatalf("offset-less timestamp = %v, %v", t1, ok)
	}
	if !strings.HasSuffix(t1.Format(time.RFC3339), "Z") {
		t.Fatalf("offset-less timestamp did not read as UTC: %v", t1)
	}
}
