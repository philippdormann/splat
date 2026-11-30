package sentryprotocol

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// PostgreSQL rejects U+0000 in text columns, SQLite stores it. An SDK payload
// carrying a NUL therefore ingested fine on a development database and failed
// on a production one. Sanitizing on the wire keeps both backends in sync.
//
// SanitizePayload removes raw NUL bytes and \u0000 JSON escapes from a payload
// without touching any other byte, so number precision, key order, whitespace
// and unrelated escapes survive verbatim. It is safe to call repeatedly.
func SanitizePayload(b []byte) []byte {
	if !bytes.ContainsRune(b, 0) && !bytes.Contains(b, []byte(`\u0000`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	inString := false
	for i := 0; i < len(b); {
		c := b[i]
		if c == 0 { // a bare NUL is invalid JSON, but SDKs have sent one
			i++
			continue
		}
		if inString && c == '\\' && i+5 < len(b) && b[i+1] == 'u' &&
			b[i+2] == '0' && b[i+3] == '0' && b[i+4] == '0' && b[i+5] == '0' {
			i += 6 // drop the escaped NUL, leaving the surrounding string intact
			continue
		}
		if inString && c == '\\' && i+1 < len(b) {
			// Copy an escape pair as a unit: "\\u0000" is a literal backslash
			// followed by "u0000", not a NUL escape.
			out = append(out, c, b[i+1])
			i += 2
			continue
		}
		if c == '"' {
			inString = !inString
		}
		out = append(out, c)
		i++
	}
	return out
}

// Clamp cuts a string to at most n characters. Relay truncates over-long
// string fields instead of rejecting the event; strict backends reject them.
func Clamp(s string, n int) string {
	if n < 0 {
		return ""
	}
	if len(s) <= n { // ASCII fast path, and safe because len is a rune upper bound
		return s
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// Relay's max_chars for the fields this collector persists. Splat's columns
// are TEXT, but these are the widths a strict backend enforces and the
// limits Relay itself applies before forwarding an event.
const (
	MaxEventID         = 64
	MaxLevel           = 20
	MaxPlatform        = 64
	MaxEnvironment     = 64
	MaxRelease         = 200
	MaxName            = 200 // transaction name / issue title
	MaxTraceID         = 64
	MaxSpanID          = 32
	MaxSpanOp          = 128
	MaxStatus          = 32
	MaxSDKName         = 255
	MaxSDKVersion      = 255
	MaxSpanDescription = 500
	MaxLogMessage      = 4000
	MaxEventMessage    = 8192
	MaxExceptionValue  = 1024
)

// NormalizeLevel maps a Sentry wire level to one of the levels the UI knows,
// falling back for an empty or unrecognized value instead of storing it as-is.
func NormalizeLevel(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return "debug"
	case "info", "log":
		return "info"
	case "warn", "warning":
		return "warning"
	case "error":
		return "error"
	case "fatal", "critical":
		return "fatal"
	default:
		return fallback
	}
}

// IsStale reports whether raw is a timestamp from before 1970. Relay drops
// events, transactions, spans and breadcrumbs carrying one; so do we.
func IsStale(raw json.RawMessage) bool {
	t, ok := parseFlexibleTimestamp(raw)
	return ok && t.Before(time.Unix(0, 0).UTC())
}
