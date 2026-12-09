package traces

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/strutil"
)

// A streamed segment is open for as long as its spans can arrive. Holding
// them in memory is bounded: the oldest segments are discarded first once
// either limit is hit. Nothing unique to streamed spans is lost at restart -
// the deterministic event id still deduplicates a resent segment root, and
// late spans that arrive after a restart simply have no root to join.
const (
	segmentTTL         = 15 * time.Minute
	maxPendingSegments = 4096
)

type pendingSegment struct {
	root     *sentryprotocol.StreamedSpan
	newSpans []sentryprotocol.StreamedSpan // children not yet persisted
	seen     map[string]struct{}           // every child span id observed
	stored   bool
	last     time.Time
}

// SegmentAssembler turns v2 streamed spans into the transactions the rest
// of the package already knows how to store. It is owned by Store so callers
// only need IngestSpans; one assembler serves all concurrent HTTP requests.
type SegmentAssembler struct {
	store   *Store
	mu      sync.Mutex
	pending map[string]*pendingSegment
}

func newSegmentAssembler(store *Store) *SegmentAssembler {
	return &SegmentAssembler{store: store, pending: map[string]*pendingSegment{}}
}

// Apply groups spans by segment, inserts a transaction once its root has
// arrived, and appends spans that finish later. It returns the number of
// child spans persisted.
func (a *SegmentAssembler) Apply(projectID int64, defaultEnv string, spans []sentryprotocol.StreamedSpan) (int, error) {
	if len(spans) == 0 {
		return 0, nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.sweep(now)

	groups := make(map[string][]sentryprotocol.StreamedSpan)
	for _, span := range spans {
		key := segmentKey(projectID, span.TraceID, span.SegmentID())
		groups[key] = append(groups[key], span)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	stored := 0
	var firstErr error
	for _, key := range keys {
		seg := a.pending[key]
		if seg == nil {
			seg = &pendingSegment{seen: map[string]struct{}{}}
			a.pending[key] = seg
		}
		seg.last = now
		for _, span := range groups[key] {
			if span.IsSegment {
				if seg.root == nil {
					root := span
					seg.root = &root
				}
				continue
			}
			if span.SpanID == "" {
				continue
			}
			if _, duplicate := seg.seen[span.SpanID]; duplicate {
				continue
			}
			if len(seg.seen) >= MaxSpans {
				continue
			}
			seg.seen[span.SpanID] = struct{}{}
			seg.newSpans = append(seg.newSpans, span)
		}
		if seg.root == nil || len(seg.newSpans) == 0 {
			continue
		}

		eventID := syntheticEventID(projectID, seg.root.TraceID, seg.root.SegmentID())
		if !seg.stored {
			txn := segmentTransaction(defaultEnv, seg.root, seg.newSpans, eventID)
			if err := a.store.Insert(projectID, defaultEnv, txn); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			seg.stored = true
			stored += len(seg.newSpans)
			seg.newSpans = nil
			continue
		}

		// The root is already stored: these are late spans (LCP and other
		// web vitals commonly finish after the segment). Extend the
		// transaction to cover them so its duration matches the waterfall.
		var end time.Time
		children := make([]sentryprotocol.Span, 0, len(seg.newSpans))
		for _, span := range seg.newSpans {
			_, spanEnd := span.StartEnd()
			if spanEnd.After(end) {
				end = spanEnd
			}
			children = append(children, span.AsSpan())
		}
		if err := a.store.Append(projectID, eventID, end, children); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		stored += len(children)
		seg.newSpans = nil
	}
	return stored, firstErr
}

func (a *SegmentAssembler) sweep(now time.Time) {
	for key, seg := range a.pending {
		if now.Sub(seg.last) > segmentTTL {
			delete(a.pending, key)
		}
	}
	for len(a.pending) > maxPendingSegments {
		var oldestKey string
		var oldest time.Time
		for key, seg := range a.pending {
			if oldestKey == "" || seg.last.Before(oldest) {
				oldestKey, oldest = key, seg.last
			}
		}
		delete(a.pending, oldestKey)
		oldestKey = ""
	}
}

func segmentKey(projectID int64, traceID, segmentID string) string {
	return strconv.FormatInt(projectID, 10) + "|" + traceID + "|" + segmentID
}

// syntheticEventID derives a stable event id from the segment identity so
// retries and late spans resolve to the same transaction row. It is a real
// RFC 9562 UUIDv8: 128 pseudorandom bits from the hash with the version
// nibble (8) and variant bits (10) overwritten as the spec requires - a
// bare SHA-256 prefix is not a valid UUID and breaks consumers that parse
// it as one.
func syntheticEventID(projectID int64, traceID, segmentID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("splat-segment|%d|%s|%s", projectID, traceID, segmentID)))
	id := sum[:16]
	id[6] = (id[6] & 0x0f) | 0x80 // version 8
	id[8] = (id[8] & 0x3f) | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

// segmentTransaction builds the static transaction shape from a segment
// root and the child spans gathered so far. The root is the transaction, so
// it is not duplicated as a span in the waterfall.
func segmentTransaction(defaultEnv string, root *sentryprotocol.StreamedSpan, children []sentryprotocol.StreamedSpan, eventID string) *sentryprotocol.Transaction {
	start, end := root.StartEnd()
	spans := make([]sentryprotocol.Span, 0, len(children))
	for _, child := range children {
		_, childEnd := child.StartEnd()
		if childEnd.After(end) {
			end = childEnd
		}
		spans = append(spans, child.AsSpan())
	}
	contexts, _ := json.Marshal(map[string]any{"trace": map[string]any{
		"trace_id": root.TraceID,
		"span_id":  root.SpanID,
		"op":       root.Op(),
		"status":   root.NormalizedStatus(),
	}})
	return &sentryprotocol.Transaction{
		EventID:        eventID,
		Name:           root.TransactionName(),
		Platform:       root.Platform(),
		Release:        root.Attribute("sentry.release"),
		Environment:    strutil.FirstNonEmpty(root.Attribute("sentry.environment"), defaultEnv),
		StartTimestamp: json.RawMessage(strconv.Quote(start.Format(time.RFC3339Nano))),
		Timestamp:      json.RawMessage(strconv.Quote(end.Format(time.RFC3339Nano))),
		Contexts:       contexts,
		Spans:          spans,
	}
}
