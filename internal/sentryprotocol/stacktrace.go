package sentryprotocol

import (
	"bytes"
	"encoding/json"
)

// Frame budget for a single stacktrace. An over-long trace keeps the oldest
// frames (the entry points that explain how execution got here) and the newest
// ones (where the error actually happened), dropping the middle. Keeping both
// ends preserves the parts a reader needs while bounding what an SDK can make
// the database and the issue page hold.
const (
	MaxStacktraceFramesOldest = 50
	MaxStacktraceFramesNewest = 200
	MaxStacktraceFrames       = MaxStacktraceFramesOldest + MaxStacktraceFramesNewest
)

// CapStacktraceFrames returns frames unchanged when they fit the budget.
// Longer traces are trimmed to the oldest MaxStacktraceFramesOldest and the
// newest MaxStacktraceFramesNewest frames; when trimming, the returned slice
// never aliases the input.
func CapStacktraceFrames(frames []Frame) []Frame {
	if len(frames) <= MaxStacktraceFrames {
		return frames
	}
	out := make([]Frame, 0, MaxStacktraceFrames)
	out = append(out, frames[:MaxStacktraceFramesOldest]...)
	out = append(out, frames[len(frames)-MaxStacktraceFramesNewest:]...)
	return out
}

// UnmarshalJSON decodes a stacktrace and caps its frames as it is parsed, so
// every event entering through the wire protocol is bounded before it reaches
// fingerprinting, storage or display.
func (s *Stacktrace) UnmarshalJSON(raw []byte) error {
	var decoded struct {
		Frames []Frame `json:"frames"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	s.Frames = CapStacktraceFrames(decoded.Frames)
	return nil
}

// CapExceptionFramesJSON applies the same frame budget to a serialized
// exception object ({"values": [{"stacktrace": {"frames": [...]}}]}). It is
// used at the storage and read paths as a backstop for callers that build an
// event without going through JSON parsing. Every field other than an
// over-long "frames" array is passed through untouched, and an already-bounded
// payload is returned byte-for-byte unchanged.
func CapExceptionFramesJSON(raw []byte) []byte {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return raw
	}
	valuesRaw, ok := root["values"]
	if !ok {
		return raw
	}
	var values []map[string]json.RawMessage
	if err := json.Unmarshal(valuesRaw, &values); err != nil {
		return raw
	}
	changed := false
	for i := range values {
		stRaw, ok := values[i]["stacktrace"]
		if !ok || bytes.Equal(bytes.TrimSpace(stRaw), []byte("null")) {
			continue
		}
		var st map[string]json.RawMessage
		if err := json.Unmarshal(stRaw, &st); err != nil {
			continue
		}
		framesRaw, ok := st["frames"]
		if !ok {
			continue
		}
		var frames []json.RawMessage
		if err := json.Unmarshal(framesRaw, &frames); err != nil {
			continue
		}
		if len(frames) <= MaxStacktraceFrames {
			continue
		}
		capped := make([]json.RawMessage, 0, MaxStacktraceFrames)
		capped = append(capped, frames[:MaxStacktraceFramesOldest]...)
		capped = append(capped, frames[len(frames)-MaxStacktraceFramesNewest:]...)
		b, err := json.Marshal(capped)
		if err != nil {
			continue
		}
		st["frames"] = b
		b, err = json.Marshal(st)
		if err != nil {
			continue
		}
		values[i]["stacktrace"] = b
		changed = true
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(values)
	if err != nil {
		return raw
	}
	root["values"] = b
	out, err := json.Marshal(root)
	if err != nil {
		return raw
	}
	return out
}
