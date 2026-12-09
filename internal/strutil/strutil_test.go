package strutil

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "", "x", "y"); got != "x" {
		t.Fatalf("FirstNonEmpty = %q, want x", got)
	}
	if got := FirstNonEmpty("", ""); got != "" {
		t.Fatalf("FirstNonEmpty(all empty) = %q, want empty", got)
	}
	if got := FirstNonEmpty(); got != "" {
		t.Fatalf("FirstNonEmpty() = %q, want empty", got)
	}
}

func TestTruncateRuneSafe(t *testing.T) {
	// Multi-byte input must cut on a rune boundary and stay valid UTF-8.
	got := Truncate(strings.Repeat("ä", 300), 200)
	if !utf8.ValidString(got) {
		t.Fatalf("Truncate produced invalid UTF-8: %q", got)
	}
	if n := utf8.RuneCountInString(got); n != 201 {
		t.Fatalf("Truncate runes = %d, want 201 (200 + ellipsis)", n)
	}
	if got := Truncate("short", 200); got != "short" {
		t.Fatalf("Truncate(short) = %q, want unchanged", got)
	}
	if got := Truncate("exactly5!", 9); got != "exactly5!" {
		t.Fatalf("Truncate at limit = %q, want unchanged", got)
	}
}

func TestParseDBTimeShapes(t *testing.T) {
	for _, raw := range []string{
		"2026-10-28T12:34:56.789Z",   // Go-written / SQLite fractional
		"2026-10-28T12:34:56Z",       // Go-written, whole seconds
		"2026-10-28 12:34:56.789+00", // Postgres now()::text default
		"2026-10-28 12:34:56+00",
		"2026-10-28T12:34:56.789+00", // T separator, colon-less offset
	} {
		got := ParseDBTime(raw)
		if got.IsZero() {
			t.Fatalf("ParseDBTime(%q) = zero time", raw)
		}
		if got.Year() != 2026 || got.Month() != time.October || got.Day() != 28 {
			t.Fatalf("ParseDBTime(%q) = %v, want 2026-10-28", raw, got)
		}
	}
	if got := ParseDBTime(""); !got.IsZero() {
		t.Fatalf("ParseDBTime(empty) = %v, want zero", got)
	}
	if got := ParseDBTime("not-a-time"); !got.IsZero() {
		t.Fatalf("ParseDBTime(garbage) = %v, want zero", got)
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := OrDash(""); got != "-" {
		t.Fatalf("OrDash(empty) = %q", got)
	}
	if got := OrDash("x"); got != "x" {
		t.Fatalf("OrDash(x) = %q", got)
	}
	if got := NormalizeEmail("  User@Example.COM "); got != "user@example.com" {
		t.Fatalf("NormalizeEmail = %q", got)
	}
	if !IsDigit('0') || !IsDigit('9') || IsDigit('a') || IsDigit('/') {
		t.Fatal("IsDigit boundary wrong")
	}
	tm := time.Date(2026, 10, 28, 12, 34, 56, 789, time.FixedZone("x", 3600))
	if got := FormatTime(tm); got != "2026-10-28T11:34:56.000000789Z" {
		t.Fatalf("FormatTime = %q", got)
	}
	if got := HashSecret(""); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("HashSecret(empty) = %q", got)
	}
	if got := EncodeScopes([]string{"read", "write"}); got != `["read","write"]` {
		t.Fatalf("EncodeScopes = %q", got)
	}
	id, err := NewID()
	if err != nil {
		t.Fatalf("NewID error: %v", err)
	}
	if len(id) != 32 {
		t.Fatalf("NewID = %q, want 32 hex chars", id)
	}
	if _, err := NewID(); err != nil {
		t.Fatalf("second NewID error: %v", err)
	}
}
