package ingestion

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func postCulpritEvent(t *testing.T, srv *httptest.Server, projectID int64, publicKey, eventID string, event map[string]any) {
	t.Helper()
	event["event_id"] = eventID
	event["timestamp"] = float64(time.Now().Unix())
	event["level"] = "error"

	header, _ := json.Marshal(map[string]any{"event_id": eventID})
	item, _ := json.Marshal(map[string]any{"type": "event"})
	payload, _ := json.Marshal(event)
	body := strings.Join([]string{string(header), string(item), string(payload), ""}, "\n")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(projectID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+publicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func checkStoredCulprit(t *testing.T, h *Handler, eventID, want string) {
	t.Helper()
	ev, err := h.Events.Get(eventID)
	if err != nil {
		t.Fatalf("event not stored: %v", err)
	}
	if ev.Culprit != want {
		t.Fatalf("event culprit = %q, want %q", ev.Culprit, want)
	}
	iss, err := h.Issues.Get(ev.IssueID)
	if err != nil {
		t.Fatalf("issue not stored: %v", err)
	}
	if iss.Culprit != want {
		t.Fatalf("issue culprit = %q, want %q", iss.Culprit, want)
	}
}

func exceptionWithFrame(platform, module, filename, function string) map[string]any {
	return map[string]any{
		"platform": platform,
		"exception": map[string]any{"values": []map[string]any{{
			"type": "ValueError", "value": "boom",
			"stacktrace": map[string]any{"frames": []map[string]any{{
				"module": module, "filename": filename, "function": function, "in_app": true,
			}}},
		}}},
	}
}

func TestEnvelopeUsesSDKProvidedCulprit(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "cccccccccccccccccccccccccccccccc"
	event := exceptionWithFrame("python", "app.views", "app/views.py", "profile_view")
	event["culprit"] = "custom culprit from SDK"
	event["transaction"] = "GET /profile/"
	postCulpritEvent(t, srv, p.ID, p.PublicKey, eventID, event)
	checkStoredCulprit(t, h, eventID, "custom culprit from SDK")
}

func TestEnvelopeDerivesCulpritAcrossPlatforms(t *testing.T) {
	tests := []struct {
		name     string
		platform string
		module   string
		filename string
		function string
		want     string
	}{
		{"python", "python", "app.views", "app/views.py", "profile_view", "app.views in profile_view"},
		{"java", "java", "com.example.App", "App.java", "run", "com.example.App in run"},
		{"javascript", "javascript", "", "foo/baz.js", "fooBar", "fooBar(foo/baz.js)"},
		{"node framework", "node-express", "", "routes/checkout.js", "checkout", "checkout(routes/checkout.js)"},
		{"cocoa", "cocoa", "", "MyApp/CRLCrash.m", "-[CRLCrash crash]", "-[CRLCrash crash]"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, p := newTestHandler(t)
			srv := httptest.NewServer(mux(h))
			defer srv.Close()

			eventID := strings.Repeat(strconv.FormatInt(int64(i+1), 16), 32)
			event := exceptionWithFrame(tt.platform, tt.module, tt.filename, tt.function)

			postCulpritEvent(t, srv, p.ID, p.PublicKey, eventID, event)
			checkStoredCulprit(t, h, eventID, tt.want)
		})
	}
}

func TestEnvelopeKeepsTransactionAsCulpritFallback(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "dddddddddddddddddddddddddddddddd"
	event := exceptionWithFrame("python", "app.views", "app/views.py", "profile_view")
	event["transaction"] = "GET /profile/"
	postCulpritEvent(t, srv, p.ID, p.PublicKey, eventID, event)
	checkStoredCulprit(t, h, eventID, "GET /profile/")
}
