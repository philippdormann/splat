package sentryprotocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func numberedFrames(n int) []Frame {
	frames := make([]Frame, n)
	for i := range frames {
		frames[i] = Frame{Function: fmt.Sprintf("fn-%03d", i)}
	}
	return frames
}

func assertFrames(t *testing.T, frames []Frame, want int) {
	t.Helper()
	if len(frames) != want {
		t.Fatalf("got %d frames, want %d", len(frames), want)
	}
}

func TestCapStacktraceFrames(t *testing.T) {
	t.Run("short trace is untouched", func(t *testing.T) {
		frames := numberedFrames(3)
		got := CapStacktraceFrames(frames)
		assertFrames(t, got, 3)
		for i := range frames {
			if got[i].Function != frames[i].Function {
				t.Fatalf("frame %d = %q, want %q", i, got[i].Function, frames[i].Function)
			}
		}
	})

	t.Run("trace exactly at the limit is untouched", func(t *testing.T) {
		frames := numberedFrames(MaxStacktraceFrames)
		got := CapStacktraceFrames(frames)
		assertFrames(t, got, MaxStacktraceFrames)
		for i := range frames {
			if got[i].Function != frames[i].Function {
				t.Fatalf("frame %d = %q, want %q", i, got[i].Function, frames[i].Function)
			}
		}
	})

	t.Run("oversized trace keeps the oldest and newest frames", func(t *testing.T) {
		const total = MaxStacktraceFrames + 37
		frames := numberedFrames(total)
		got := CapStacktraceFrames(frames)
		assertFrames(t, got, MaxStacktraceFrames)
		for i := 0; i < MaxStacktraceFramesOldest; i++ {
			if want := fmt.Sprintf("fn-%03d", i); got[i].Function != want {
				t.Fatalf("oldest frame %d = %q, want %q", i, got[i].Function, want)
			}
		}
		for i, f := range got[MaxStacktraceFramesOldest:] {
			want := fmt.Sprintf("fn-%03d", total-MaxStacktraceFramesNewest+i)
			if f.Function != want {
				t.Fatalf("newest frame %d = %q, want %q", i, f.Function, want)
			}
		}
		// Trimming must not mutate the caller's slice.
		if len(frames) != total || frames[0].Function != "fn-000" {
			t.Fatalf("input slice mutated: %+v", frames[:1])
		}
	})
}

func TestParseEventPayloadCapsStacktraceFrames(t *testing.T) {
	const total = MaxStacktraceFrames + 12
	var frames []map[string]any
	for i := 0; i < total; i++ {
		frames = append(frames, map[string]any{"filename": "app.py", "function": fmt.Sprintf("fn-%03d", i), "lineno": i})
	}
	payload := fmt.Sprintf(`{"event_id":"abc","exception":{"values":[
		{"type":"Outer","stacktrace":{"frames":%s}},
		{"type":"Inner","stacktrace":{"frames":%s}}
	]}}`, mustJSON(frames), mustJSON(frames))

	ev, err := ParseEventPayload([]byte(payload))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ev.Exception.Values) != 2 {
		t.Fatalf("exception values = %d", len(ev.Exception.Values))
	}
	for i, v := range ev.Exception.Values {
		assertFrames(t, v.Stacktrace.Frames, MaxStacktraceFrames)
		if got := v.Stacktrace.Frames[0].Function; got != "fn-000" {
			t.Fatalf("exception %d oldest frame = %q", i, got)
		}
		if got := v.Stacktrace.Frames[MaxStacktraceFrames-1].Function; got != fmt.Sprintf("fn-%03d", total-1) {
			t.Fatalf("exception %d newest frame = %q", i, got)
		}
	}
}

func TestCapExceptionFramesJSON(t *testing.T) {
	raw := []byte(`{"values":[{"type":"E","extra":"keep-me","stacktrace":{"frames":` +
		strings.Repeat(`{"filename":"a.py"},`, 5) + `{"filename":"z.py"}` + `,"note":"keep-too"}}],"top":"keep"}`)

	// An already-bounded document must be returned byte-for-byte.
	if got := CapExceptionFramesJSON(raw); !bytes.Equal(got, raw) {
		t.Fatalf("bounded payload changed:\n got %s\nwant %s", got, raw)
	}

	var frames []map[string]any
	for i := 0; i < MaxStacktraceFrames+20; i++ {
		frames = append(frames, map[string]any{"function": fmt.Sprintf("fn-%03d", i)})
	}
	raw = []byte(`{"values":[{"type":"E","extra":"keep-me","stacktrace":{"frames":` + mustJSON(frames) + `,"note":"keep-too"}}],"top":"keep"}`)
	got := CapExceptionFramesJSON(raw)

	var doc struct {
		Top    string `json:"top"`
		Values []struct {
			Type       string `json:"type"`
			Extra      string `json:"extra"`
			Stacktrace struct {
				Frames []Frame `json:"frames"`
				Note   string  `json:"note"`
			} `json:"stacktrace"`
		} `json:"values"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("unmarshal capped json: %v", err)
	}
	if doc.Top != "keep" || len(doc.Values) != 1 || doc.Values[0].Extra != "keep-me" || doc.Values[0].Stacktrace.Note != "keep-too" {
		t.Fatalf("unrelated fields lost: %+v", doc)
	}
	st := doc.Values[0].Stacktrace
	assertFrames(t, st.Frames, MaxStacktraceFrames)
	if st.Frames[0].Function != "fn-000" {
		t.Fatalf("oldest frame = %q", st.Frames[0].Function)
	}
	if want := fmt.Sprintf("fn-%03d", MaxStacktraceFrames+19); st.Frames[MaxStacktraceFrames-1].Function != want {
		t.Fatalf("newest frame = %q, want %q", st.Frames[MaxStacktraceFrames-1].Function, want)
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
