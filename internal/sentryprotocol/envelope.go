// Package sentryprotocol implements just enough of the Sentry ingestion
// protocol (envelope + legacy store endpoint, auth header/DSN parsing) to
// accept events from the official Python/Django SDK.
//
// Reference: https://develop.sentry.dev/sdk/envelopes/
// Reference: https://develop.sentry.dev/sdk/store/
//
// Unsupported on purpose: attachments, client reports, replays, profiles.
// These item types are parsed enough to skip over safely but their
// payloads are discarded. Sessions ("session"/"sessions" items) ARE
// stored - see internal/sessions - for release-health aggregation, v2
// "span" items are reassembled into transactions - see internal/traces -
// and "trace_metric" items are stored as application metrics - see
// internal/tracemetrics.
package sentryprotocol

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type EnvelopeHeader struct {
	EventID string `json:"event_id"`
	DSN     string `json:"dsn"`
	SentAt  string `json:"sent_at"`
}

type ItemHeader struct {
	Type        string `json:"type"`
	Length      *int   `json:"length"`
	ContentType string `json:"content_type"`
	ItemCount   *int   `json:"item_count"`
}

type Item struct {
	Header  ItemHeader
	Payload []byte
}

// PayloadTooLargeError marks an envelope item over its Relay-like size limit
// so the HTTP layer can answer 413 instead of calling it a malformed body.
type PayloadTooLargeError struct {
	ItemType string
}

func (e *PayloadTooLargeError) Error() string {
	return fmt.Sprintf("item %q exceeds its size limit", e.ItemType)
}

type Envelope struct {
	Header EnvelopeHeader
	Items  []Item
}

const maxItems = 50 // defends against pathological envelopes; real SDKs send a handful

const (
	kiB = 1024
	miB = 1024 * kiB
)

// itemSizeLimit mirrors Relay's check_envelope_size_limits with its default
// config, capped at the envelope reader's own ceiling. A zero total means an
// item type Relay forwards without a size check (unknown types, attachments).
// Containers get a total and an average-per-entry limit taken from item_count.
func itemSizeLimit(header ItemHeader) (total, perItem int) {
	isContainer := header.ContentType == "application/vnd.sentry.items.log+json" ||
		header.ContentType == "application/vnd.sentry.items.span.v2+json" ||
		header.ContentType == "application/vnd.sentry.items.trace-metric+json"
	single := func(n int) (int, int) { return n, n }
	switch header.Type {
	case "event", "":
		return single(4 * miB) // relaxed ceiling: a digest trims a verbose event
	case "transaction", "feedback", "security", "raw_security", "form_data",
		"replay_event", "statsd", "metric_buckets":
		return single(miB)
	case "session", "sessions", "replay_recording", "replay_video":
		return single(10 * miB)
	case "profile", "profile_chunk":
		return single(50 * miB)
	case "check_in", "client_report":
		return single(100 * kiB)
	case "log":
		if isContainer {
			return 12 * miB, 2 * miB
		}
		return single(2 * miB)
	case "span":
		if isContainer {
			return 12 * miB, 10 * miB
		}
		return single(10 * miB)
	case "trace_metric":
		return 12 * miB, miB
	default:
		return 0, 0
	}
}

// ParseEnvelope parses the newline-delimited envelope format used by
// POST /api/<project>/envelope/.
func ParseEnvelope(body []byte) (*Envelope, error) {
	env := &Envelope{}

	headerLine, rest := splitLine(body)
	if len(bytes.TrimSpace(headerLine)) > 0 {
		if err := json.Unmarshal(SanitizePayload(headerLine), &env.Header); err != nil {
			return nil, fmt.Errorf("envelope header: %w", err)
		}
	}

	for len(rest) > 0 {
		itemHeaderLine, after := splitLine(rest)
		if len(bytes.TrimSpace(itemHeaderLine)) == 0 {
			rest = after
			continue
		}
		var ih ItemHeader
		if err := json.Unmarshal(SanitizePayload(itemHeaderLine), &ih); err != nil {
			return nil, fmt.Errorf("item header: %w", err)
		}
		rest = after

		limit, perItem := itemSizeLimit(ih)
		if ih.Length != nil && limit > 0 && *ih.Length > limit {
			return nil, &PayloadTooLargeError{ItemType: ih.Type}
		}

		var payload []byte
		if ih.Length != nil {
			n := *ih.Length
			if n < 0 || n > len(rest) {
				return nil, fmt.Errorf("item length %d exceeds remaining body", n)
			}
			payload = rest[:n]
			rest = rest[n:]
			if len(rest) > 0 && rest[0] == '\n' {
				rest = rest[1:]
			}
		} else {
			payload, rest = splitLine(rest)
		}
		if limit > 0 {
			count := 1
			if ih.ItemCount != nil && *ih.ItemCount > count {
				count = *ih.ItemCount
			}
			// (len-1)/perItem >= count is len > perItem*count in integer
			// arithmetic: an average just over the limit is still too big.
			if len(payload) > limit || (perItem > 0 && len(payload) > 0 && (len(payload)-1)/perItem >= count) {
				return nil, &PayloadTooLargeError{ItemType: ih.Type}
			}
		}

		if len(env.Items) >= maxItems {
			return nil, fmt.Errorf("envelope exceeds %d items", maxItems)
		}
		// Sanitize here, after the length-prefixed payload has been split:
		// removing NULs from the whole body first would invalidate the
		// declared lengths. Sessions and other unparsed types are covered too.
		env.Items = append(env.Items, Item{Header: ih, Payload: SanitizePayload(payload)})
	}
	return env, nil
}

func splitLine(b []byte) (line, rest []byte) {
	idx := bytes.IndexByte(b, '\n')
	if idx < 0 {
		return b, nil
	}
	return b[:idx], b[idx+1:]
}
