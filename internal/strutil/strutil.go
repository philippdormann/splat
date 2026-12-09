// Package strutil holds the small string/time helpers that were previously
// copy-pasted across packages (firstNonEmpty, truncate, fmtTime, ...).
package strutil

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/sentryprotocol"
)

// FirstNonEmpty returns the first non-empty value, or "".
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// OrDash renders an empty string as "-".
func OrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// NormalizeEmail lowercases and trims an email address.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// IsDigit reports whether c is an ASCII digit.
func IsDigit(c byte) bool { return c >= '0' && c <= '9' }

// FormatTime formats t as RFC3339Nano in UTC, the wire shape stored in the
// TEXT timestamp columns.
func FormatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// Truncate caps s at n runes, appending "…" when anything was cut. Rune-safe:
// it never splits a multi-byte character (a byte-slice here once did).
func Truncate(s string, n int) string {
	cut := sentryprotocol.Clamp(s, n)
	if cut == s {
		return s
	}
	return cut + "…"
}

// NewID returns 16 crypto-random bytes hex-encoded (32 chars), suitable as
// an event or check-in ID. Callers must handle the error.
func NewID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// HashSecret returns the hex SHA256 of a secret; only this is ever stored.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// EncodeScopes JSON-encodes a scope list for storage.
func EncodeScopes(scopes []string) string {
	b, _ := json.Marshal(scopes)
	return string(b)
}

// ParseDBTime parses a timestamp read back from a TEXT column, tolerating
// every stored shape: Go-written RFC3339Nano and Postgres now()::text
// ("2006-01-02 15:04:05.999999+00"), left by column defaults on rows created
// before inserts set the column explicitly. It delegates to the Sentry wire
// parser (extended with the Postgres layouts) so there is one list to keep
// in sync; unparseable input yields the zero time.
func ParseDBTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, ok := sentryprotocol.ParseFlexibleTimestamp(json.RawMessage(strconv.Quote(s)))
	if !ok {
		return time.Time{}
	}
	return t
}
