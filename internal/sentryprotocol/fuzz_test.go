package sentryprotocol

import "testing"

// Fuzz targets for the parsers that consume attacker-controlled bytes
// (anyone holding a project's public DSN). They run their seed corpus as
// ordinary unit tests under `go test` and fuzz under `go test -fuzz`.

func FuzzParseEnvelope(f *testing.F) {
	f.Add([]byte("{\"event_id\":\"abc\"}\n{\"type\":\"event\"}\n{\"message\":\"hi\"}\n"))
	f.Add([]byte("{\"event_id\":\"abc\"}\n{\"type\":\"attachment\",\"length\":5}\nab\ncd\n{\"type\":\"event\"}\n{\"message\":\"hi\"}\n"))
	f.Add([]byte(""))
	f.Add([]byte("not an envelope"))
	f.Fuzz(func(t *testing.T, body []byte) {
		env, err := ParseEnvelope(body)
		if err != nil {
			return
		}
		if len(env.Items) > 50 {
			t.Fatalf("item cap exceeded: %d items", len(env.Items))
		}
		for _, item := range env.Items {
			// Item payloads go through the same parsers as the legacy
			// store body; exercise them here too.
			if item.Header.Type == "event" || item.Header.Type == "" {
				_, _ = ParseEventPayload(item.Payload)
			}
		}
	})
}

func FuzzParseEventPayload(f *testing.F) {
	f.Add([]byte(`{"event_id":"abc","message":"hi","exception":{"values":[{"type":"ValueError","value":"bad","stacktrace":{"frames":[{"filename":"app.py","function":"f","lineno":1}]}}]}}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"tags":[["k","v"],["x"]]}`))
	f.Add([]byte(""))
	f.Fuzz(func(t *testing.T, body []byte) {
		ev, err := ParseEventPayload(body)
		if err != nil {
			return
		}
		// Frame cap must hold for every accepted shape.
		if ev.Exception == nil {
			return
		}
		for _, v := range ev.Exception.Values {
			if v.Stacktrace != nil && len(v.Stacktrace.Frames) > 250 {
				t.Fatalf("frame cap exceeded: %d", len(v.Stacktrace.Frames))
			}
		}
	})
}
