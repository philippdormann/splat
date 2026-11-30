package sentryprotocol

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseEnvelopeWithLength(t *testing.T) {
	// The length-prefixed payload below embeds a raw newline, which plain
	// line-splitting would misparse as the end of the item; the explicit
	// "length" field must take priority.
	body := "{\"event_id\":\"abc\"}\n" +
		"{\"type\":\"attachment\",\"length\":5}\n" +
		"ab\ncd\n" +
		"{\"type\":\"event\"}\n{\"message\":\"hi\"}\n"

	env, err := ParseEnvelope([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if env.Header.EventID != "abc" {
		t.Fatalf("event id = %q", env.Header.EventID)
	}
	if len(env.Items) != 2 {
		t.Fatalf("want 2 items, got %d: %+v", len(env.Items), env.Items)
	}
	if string(env.Items[0].Payload) != "ab\ncd" {
		t.Fatalf("length-prefixed payload = %q", env.Items[0].Payload)
	}
	if env.Items[1].Header.Type != "event" || string(env.Items[1].Payload) != `{"message":"hi"}` {
		t.Fatalf("second item = %+v", env.Items[1])
	}
}

func TestParseEnvelopeNoLength(t *testing.T) {
	body := "{\"event_id\":\"e1\"}\n{\"type\":\"event\"}\n{\"message\":\"hi\"}\n"
	env, err := ParseEnvelope([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(env.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(env.Items))
	}
	if string(env.Items[0].Payload) != `{"message":"hi"}` {
		t.Fatalf("payload = %q", env.Items[0].Payload)
	}
}

func TestParseEnvelopeRejectsOversizedLength(t *testing.T) {
	body := "{}\n{\"type\":\"event\",\"length\":999999}\nshort\n"
	if _, err := ParseEnvelope([]byte(body)); err == nil {
		t.Fatal("expected error for length exceeding remaining body")
	}
}

func TestParseAuthHeader(t *testing.T) {
	got := ParseAuthHeader("Sentry sentry_version=7, sentry_client=sentry.python/2.0, sentry_key=abc123")
	if got != "abc123" {
		t.Fatalf("got %q", got)
	}
}

func TestKeyFromDSN(t *testing.T) {
	got := KeyFromDSN("http://pubkey123@errors.example.com/api/5")
	if got != "pubkey123" {
		t.Fatalf("got %q", got)
	}
}

func TestMessageFieldBothShapes(t *testing.T) {
	var m MessageField
	if err := m.UnmarshalJSON([]byte(`"plain string"`)); err != nil || m.Text != "plain string" {
		t.Fatalf("plain string: %v %q", err, m.Text)
	}
	if err := m.UnmarshalJSON([]byte(`{"formatted":"fmt text","message":"raw"}`)); err != nil || m.Text != "fmt text" {
		t.Fatalf("object form: %v %q", err, m.Text)
	}
}

func TestTagsBothShapes(t *testing.T) {
	var t1 Tags
	if err := t1.UnmarshalJSON([]byte(`{"a":"1","b":"2"}`)); err != nil || t1["a"] != "1" {
		t.Fatalf("object form: %v %+v", err, t1)
	}
	var t2 Tags
	if err := t2.UnmarshalJSON([]byte(`[["a","1"],["b","2"]]`)); err != nil || t2["b"] != "2" {
		t.Fatalf("array form: %v %+v", err, t2)
	}
}

func TestParsedTimestampUnixFloat(t *testing.T) {
	e := Event{Timestamp: []byte(`1700000000.5`)}
	ts := e.ParsedTimestamp()
	if ts.Unix() != 1700000000 {
		t.Fatalf("got unix %d", ts.Unix())
	}
}

func TestParsedTimestampISO(t *testing.T) {
	e := Event{Timestamp: []byte(`"2023-11-14T22:13:20Z"`)}
	ts := e.ParsedTimestamp()
	if ts.Year() != 2023 || ts.Month() != 11 || ts.Day() != 14 {
		t.Fatalf("got %v", ts)
	}
}

// buildSizedEnvelope makes one length-prefixed item of exactly size bytes.
func buildSizedEnvelope(headers string, size int) []byte {
	all := fmt.Sprintf(`{"type":%s,"length":%d}`, headers, size)
	return []byte("{}\n" + all + "\n" + strings.Repeat("x", size) + "\n")
}

func acceptedItem(t *testing.T, headers string, size int) bool {
	t.Helper()
	_, err := ParseEnvelope(buildSizedEnvelope(headers, size))
	var tooLarge *PayloadTooLargeError
	if errors.As(err, &tooLarge) {
		return false
	}
	if err != nil {
		t.Fatalf("unexpected parse error for %s: %v", headers, err)
	}
	return true
}

func TestEnvelopeRelayItemSizeLimits(t *testing.T) {
	for _, tc := range []struct {
		headers string
		size    int
		want    bool
	}{
		{`"check_in"`, 100 * 1024, true},
		{`"check_in"`, 100*1024 + 1, false},
		{`"client_report"`, 100*1024 + 1, false},
		{`"transaction"`, 1024 * 1024, true},
		{`"transaction"`, 1024*1024 + 1, false},
		{`"session"`, 2 * 1024 * 1024, true}, // under Relay's 10 MiB, over the old 1 MiB
		{`"log"`, 2 * 1024 * 1024, true},
		{`"log"`, 2*1024*1024 + 1, false},
		// Relay forward-unknown item types without a size check.
		{`"from_the_future"`, 2*1024*1024 + 1, true},
	} {
		if got := acceptedItem(t, tc.headers, tc.size); got != tc.want {
			t.Errorf("%s with %d bytes accepted = %v, want %v", tc.headers, tc.size, got, tc.want)
		}
	}
}

func TestEnvelopeContainerSizeCheckedByAverage(t *testing.T) {
	logs := `"log","content_type":"application/vnd.sentry.items.log+json","item_count":%d`
	if !acceptedItem(t, fmt.Sprintf(logs, 2), 4*1024*1024) {
		t.Fatal("2 MiB per log on average should be accepted")
	}
	if acceptedItem(t, fmt.Sprintf(logs, 2), 4*1024*1024+1) {
		t.Fatal("more than 2 MiB per log on average should be rejected")
	}
	if acceptedItem(t, fmt.Sprintf(logs, 1), 2*1024*1024+1) {
		t.Fatal("one log over 2 MiB should be rejected")
	}
	if acceptedItem(t, fmt.Sprintf(logs, 1), 12*1024*1024+1) {
		t.Fatal("a container over 12 MiB should be rejected")
	}
}

func TestParseEnvelopeSanitizesItemPayloadAfterSplitting(t *testing.T) {
	// Declared lengths refer to the original bytes; sanitizing the whole
	// body first would make them invalid.
	payload := []byte(`{"message":"a\u0000b"}`)
	body := fmt.Sprintf("{}\n{\"type\":\"event\",\"length\":%d}\n%s\n", len(payload), payload)
	env, err := ParseEnvelope([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := string(env.Items[0].Payload); got != `{"message":"ab"}` {
		t.Fatalf("item payload = %q", got)
	}
}
