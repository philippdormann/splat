package ingestion

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/philippdormann/splat/internal/crons"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/feedback"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/nplusone"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/sessions"
	"github.com/philippdormann/splat/internal/tracemetrics"
	"github.com/philippdormann/splat/internal/traces"
)

func newTestHandler(t testing.TB) (*Handler, *projects.Project) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	projStore := projects.NewStore(db)
	p, err := projStore.Create("Demo", "demo", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}

	logger := slog.New(slog.NewTextHandler(discard{}, nil))
	iss := issues.NewStore(db)
	h := &Handler{
		Projects:      projStore,
		Issues:        iss,
		Events:        events.NewStore(db),
		Crons:         crons.NewStore(db, crons.Alerts{Issues: iss, Projects: projStore, Logger: logger}),
		Notifications: notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!"),
		Sessions:      sessions.NewStore(db),
		Logs:          logs.NewStore(db),
		TraceMetrics:  tracmetrics.NewStore(db),
		Traces:        traces.NewStore(db),
		Feedback:      feedback.NewStore(db),
		Logger:        logger,
		PublicURL:     "http://localhost:8080",
	}
	return h, p
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func mux(h *Handler) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST /api/{project}/envelope/", h.Envelope)
	m.HandleFunc("POST /api/{project}/store/", h.Store)
	return m
}

func djangoLikeEnvelope(eventID, publicKey string) []byte {
	header := map[string]any{"event_id": eventID}
	item := map[string]any{"type": "event"}
	event := map[string]any{
		"event_id": eventID, "timestamp": float64(time.Now().Unix()), "level": "error",
		"environment": "production", "platform": "python",
		"exception": map[string]any{"values": []map[string]any{{
			"type": "KeyError", "value": "'user_id'",
			"stacktrace": map[string]any{"frames": []map[string]any{
				{"filename": "app/views.py", "function": "profile_view", "module": "app.views", "lineno": 17, "in_app": true},
			}},
		}}},
	}
	hb, _ := json.Marshal(header)
	ib, _ := json.Marshal(item)
	eb, _ := json.Marshal(event)
	return []byte(strings.Join([]string{string(hb), string(ib), string(eb), ""}, "\n"))
}

func TestEnvelopeIngestsDjangoLikeException(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	body := djangoLikeEnvelope(eventID, p.PublicKey)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	ev, err := h.Events.Get(eventID)
	if err != nil {
		t.Fatalf("event not stored: %v", err)
	}
	if ev.ExceptionType != "KeyError" {
		t.Fatalf("exception type = %q", ev.ExceptionType)
	}

	issueList, total, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID})
	if err != nil || total != 1 {
		t.Fatalf("expected exactly 1 issue, got total=%d err=%v", total, err)
	}
	if issueList[0].EventCount != 1 {
		t.Fatalf("event count = %d", issueList[0].EventCount)
	}
}

func TestStoreCapsOversizedStacktrace(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	const total = sentryprotocol.MaxStacktraceFrames + 20
	frames := make([]map[string]any, total)
	for i := range frames {
		frames[i] = map[string]any{"function": fmt.Sprintf("fn-%03d", i), "filename": "app.py"}
	}
	frameJSON, _ := json.Marshal(frames)
	payload := fmt.Sprintf(`{"event_id":"cccccccccccccccccccccccccccccccc","timestamp":%d,"exception":{"values":[{"type":"ValueError","value":"boom","stacktrace":{"frames":%s}}]}}`, time.Now().Unix(), frameJSON)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/store/", strings.NewReader(payload))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post store: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	ev, err := h.Events.Get("cccccccccccccccccccccccccccccccc")
	if err != nil {
		t.Fatalf("event not stored: %v", err)
	}
	var exc sentryprotocol.ExceptionValues
	if err := json.Unmarshal([]byte(ev.StacktraceJSON), &exc); err != nil {
		t.Fatalf("unmarshal stacktrace: %v", err)
	}
	st := exc.Values[0].Stacktrace
	if len(st.Frames) != sentryprotocol.MaxStacktraceFrames {
		t.Fatalf("stored %d frames, want %d", len(st.Frames), sentryprotocol.MaxStacktraceFrames)
	}
	if st.Frames[0].Function != "fn-000" {
		t.Fatalf("oldest frame = %q", st.Frames[0].Function)
	}
	if want := fmt.Sprintf("fn-%03d", total-1); st.Frames[len(st.Frames)-1].Function != want {
		t.Fatalf("newest frame = %q, want %q", st.Frames[len(st.Frames)-1].Function, want)
	}
}

func TestEnvelopeRejectsWrongProjectID(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	body := djangoLikeEnvelope("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", p.PublicKey)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/999999/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for mismatched project id, got %d", resp.StatusCode)
	}
}

func TestEnvelopeRejectsUnknownKey(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	body := djangoLikeEnvelope("cccccccccccccccccccccccccccccccc", "not-a-real-key")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key=not-a-real-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unknown key, got %d", resp.StatusCode)
	}
}

func TestEnvelopeRejectsDisabledProject(t *testing.T) {
	h, p := newTestHandler(t)
	if err := h.Projects.SetEnabled(p.ID, false); err != nil {
		t.Fatalf("disable project: %v", err)
	}
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	body := djangoLikeEnvelope("dddddddddddddddddddddddddddddddd", p.PublicKey)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled project, got %d", resp.StatusCode)
	}
}

func TestStoreEndpointLegacyFormat(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	event := map[string]any{
		"event_id": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "timestamp": float64(time.Now().Unix()),
		"level": "warning", "message": "legacy store smoke test",
	}
	b, _ := json.Marshal(event)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/store/", strings.NewReader(string(b)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if _, err := h.Events.Get("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"); err != nil {
		t.Fatalf("legacy event not stored: %v", err)
	}
}

func TestRepeatedEventsIncrementSameIssue(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	for i := 0; i < 3; i++ {
		body := djangoLikeEnvelope("repeat-event-"+strconv.Itoa(i), p.PublicKey)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post %d: %v", i, err)
		}
		resp.Body.Close()
	}

	list, total, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID})
	if err != nil || total != 1 {
		t.Fatalf("expected 1 issue after 3 matching events, got total=%d err=%v", total, err)
	}
	if list[0].EventCount != 3 {
		t.Fatalf("expected event_count=3, got %d", list[0].EventCount)
	}
}

// TestEnvelopeAcceptsNonStringFrameVars guards against a real bug found by
// running Flask's sentry-sdk integration against this server: despite the
// field's name, a captured local variable isn't always repr()'d to a plain
// string - a dict/list-valued local (e.g. Flask's WSGI "environ") can arrive
// as nested JSON. Frame.Vars used to be map[string]string, which made the
// *entire event* fail json.Unmarshal and get silently dropped (envelope
// still returned 200, nothing stored) the instant any frame had one
// non-string local - a real Flask request handler exception, not a
// synthetic edge case.
func TestEnvelopeAcceptsNonStringFrameVars(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "ffffffffffffffffffffffffffffffff"
	header := map[string]any{"event_id": eventID}
	item := map[string]any{"type": "event"}
	event := map[string]any{
		"event_id": eventID, "timestamp": float64(time.Now().Unix()), "level": "error",
		"exception": map[string]any{"values": []map[string]any{{
			"type": "KeyError", "value": "'missing_key'",
			"stacktrace": map[string]any{"frames": []map[string]any{
				{
					"filename": "app.py", "function": "handler", "lineno": 10, "in_app": true,
					"vars": map[string]any{
						"request_id": "abc-123",                                   // plain string, like before
						"environ":    map[string]any{"a": 1, "b": []int{1, 2, 3}}, // nested object - the shape that broke it
						"count":      42,                                          // bare number
						"flag":       true,                                        // bare bool
					},
				},
			}},
		}}},
	}
	hb, _ := json.Marshal(header)
	ib, _ := json.Marshal(item)
	eb, _ := json.Marshal(event)
	body := strings.Join([]string{string(hb), string(ib), string(eb), ""}, "\n")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	if _, err := h.Events.Get(eventID); err != nil {
		t.Fatalf("event with non-string frame vars was silently dropped: %v", err)
	}
}

// TestEnvelopePersistsFullPythonSDKEventShape sends a representative
// sentry-sdk (Django) payload with every optional section populated -
// tags, user, sdk, request (with headers/cookies/env/query_string/data),
// breadcrumbs, and extra - and checks each one survives ingestion into its
// own column verbatim. The display layer (internal/httpserver) is
// responsible for redacting secrets at render time; this test only proves
// the pipeline doesn't drop or mangle data before it gets that far.
func TestEnvelopePersistsFullPythonSDKEventShape(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "11111111111111111111111111111111"
	header := map[string]any{"event_id": eventID}
	item := map[string]any{"type": "event"}
	event := map[string]any{
		"event_id": eventID, "timestamp": float64(time.Now().Unix()), "level": "error",
		"environment": "production", "platform": "python", "release": "myapp@1.4.0",
		"transaction": "checkout_view",
		"exception": map[string]any{"values": []map[string]any{{
			"type": "ValueError", "value": "invalid cart total",
			"stacktrace": map[string]any{"frames": []map[string]any{
				{"filename": "app/checkout.py", "function": "checkout_view", "lineno": 42, "in_app": true},
			}},
		}}},
		"tags": map[string]any{"url": "/checkout/"},
		"user": map[string]any{"id": "42", "email": "alice@example.com"},
		"sdk":  map[string]any{"name": "sentry.python.django", "version": "2.18.0", "integrations": []string{"django"}},
		"request": map[string]any{
			"url": "http://example.com/checkout/", "method": "POST",
			"query_string": "ref=email",
			"headers":      map[string]any{"User-Agent": "Mozilla/5.0", "Authorization": "Bearer secret-token"},
			"cookies":      map[string]any{"sessionid": "abc123"},
			"env":          map[string]any{"REMOTE_ADDR": "203.0.113.5"},
			"data":         map[string]any{"username": "alice"},
		},
		"breadcrumbs": map[string]any{"values": []map[string]any{
			{"timestamp": float64(time.Now().Add(-time.Minute).Unix()), "category": "navigation", "message": "visited /cart/"},
		}},
		"extra": map[string]any{"cart_total": 59.99},
	}
	hb, _ := json.Marshal(header)
	ib, _ := json.Marshal(item)
	eb, _ := json.Marshal(event)
	body := strings.Join([]string{string(hb), string(ib), string(eb), ""}, "\n")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	ev, err := h.Events.Get(eventID)
	if err != nil {
		t.Fatalf("event not stored: %v", err)
	}
	if ev.TransactionName != "checkout_view" || ev.Release != "myapp@1.4.0" {
		t.Fatalf("got transaction=%q release=%q", ev.TransactionName, ev.Release)
	}
	for name, got := range map[string]string{
		"tags": ev.TagsJSON, "user": ev.UserJSON, "sdk": ev.SDKJSON,
		"request": ev.RequestJSON, "breadcrumbs": ev.BreadcrumbsJSON, "extra": ev.ExtraJSON,
	} {
		if got == "" || got == "{}" || got == "null" {
			t.Errorf("%s was not persisted (got %q)", name, got)
		}
	}
	// The raw columns intentionally keep everything, secrets included - the
	// redaction documented in internal/httpserver/eventfields.go happens at
	// render time, not storage time, so the admin's own account of what an
	// SDK actually sent is never silently altered.
	if !strings.Contains(ev.RequestJSON, "secret-token") {
		t.Fatal("expected the raw request JSON to still contain the full payload prior to any display-time redaction")
	}
}

func TestEnvelopeStoresSessionItems(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	header, _ := json.Marshal(map[string]any{"event_id": "ssssssssssssssssssssssssssssssss"})
	sessItem, _ := json.Marshal(map[string]any{"type": "session"})
	sess, _ := json.Marshal(map[string]any{
		"sid": "sid-1", "did": "user-9", "status": "crashed",
		"attrs": map[string]any{"release": "9.9", "environment": "production"},
	})
	aggrItem, _ := json.Marshal(map[string]any{"type": "sessions"})
	aggr, _ := json.Marshal(map[string]any{
		"attrs":      map[string]any{"release": "9.9", "environment": "production"},
		"aggregates": []map[string]any{{"started": time.Now().UTC().Format(time.RFC3339), "exited": 4, "crashed": 1}},
	})
	body := strings.Join([]string{string(header), string(sessItem), string(sess), string(aggrItem), string(aggr), ""}, "\n")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	sum, err := h.Sessions.CrashFree(p.ID, "9.9", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	// 1 individual (crashed) + 5 aggregated (4 exited, 1 crashed).
	if sum.TotalSessions != 6 {
		t.Fatalf("sessions = %d, want 6", sum.TotalSessions)
	}
	if sum.TotalUsers != 1 || sum.CrashFreeUsers != 0 {
		t.Fatalf("users = %d crash-free = %v", sum.TotalUsers, sum.CrashFreeUsers)
	}
}

func TestEnvelopeIngestsLogsAndTransactions(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	header, _ := json.Marshal(map[string]any{"event_id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	logPayload := `{"items": [
		{"timestamp": 1719398400, "severity_number": 9, "body": "user signed in", "trace_id": "t9"},
		{"timestamp": 1719398401, "severity_number": 17, "body": "payment failed"}
	]}`
	txnPayload := `{"event_id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "transaction": "GET /checkout",
		"release": "2.0.0", "start_timestamp": 1719398400.0, "timestamp": 1719398400.5,
		"contexts": {"trace": {"trace_id": "t9", "span_id": "s9", "op": "http.server"}},
		"spans": [{"trace_id": "t9", "span_id": "s10", "parent_span_id": "s9", "op": "db",
			"start_timestamp": 1719398400.1, "timestamp": 1719398400.2}]}`
	logItem, _ := json.Marshal(map[string]any{"type": "log", "item_count": 2, "length": len(logPayload)})
	txnItem, _ := json.Marshal(map[string]any{"type": "transaction", "length": len(txnPayload)})

	body := strings.Join([]string{
		string(header), string(logItem), logPayload,
		string(txnItem), txnPayload, "",
	}, "\n")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	entries, err := h.Logs.List(p.ID, logs.Filter{})
	if err != nil || len(entries) != 2 {
		t.Fatalf("logs = %v, %v", entries, err)
	}
	if entries[0].Level != "error" || entries[1].TraceID != "t9" {
		t.Fatalf("entries = %+v", entries)
	}

	recent, err := h.Traces.Recent(p.ID, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("transactions = %v, %v", recent, err)
	}
	if recent[0].Name != "GET /checkout" || recent[0].Release != "2.0.0" || recent[0].SpanCount != 1 {
		t.Fatalf("txn = %+v", recent[0])
	}
	txns, spans, err := h.Traces.Trace(p.ID, "t9")
	if err != nil || len(txns) != 1 || len(spans) != 1 {
		t.Fatalf("trace = %d/%d, %v", len(txns), len(spans), err)
	}
}

func TestEnvelopeOpensNPlusOneIssue(t *testing.T) {
	h, p := newTestHandler(t)
	h.Traces.SetObserver(nplusone.New(nplusone.Alerts{
		Issues: h.Issues, Notifications: h.Notifications, Projects: h.Projects,
		Logger: h.Logger, PublicURL: h.PublicURL,
	}, nplusone.Config{MinQueries: 3, MaxSpans: 500}).Observe)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	header, _ := json.Marshal(map[string]any{"event_id": "cccccccccccccccccccccccccccccccc"})
	txnPayload := `{"event_id": "cccccccccccccccccccccccccccccccc", "transaction": "GET /users",
		"start_timestamp": 1719398400.0, "timestamp": 1719398400.5,
		"contexts": {"trace": {"trace_id": "tn1", "span_id": "sn1", "op": "http.server"}},
		"spans": [
			{"span_id": "sn2", "parent_span_id": "sn1", "op": "db", "description": "SELECT * FROM users WHERE id = 1",
			 "start_timestamp": 1719398400.1, "timestamp": 1719398400.2},
			{"span_id": "sn3", "parent_span_id": "sn1", "op": "db", "description": "SELECT * FROM users WHERE id = 2",
			 "start_timestamp": 1719398400.2, "timestamp": 1719398400.3},
			{"span_id": "sn4", "parent_span_id": "sn1", "op": "db", "description": "SELECT * FROM users WHERE id = 3",
			 "start_timestamp": 1719398400.3, "timestamp": 1719398400.4}]}`
	txnItem, _ := json.Marshal(map[string]any{"type": "transaction", "length": len(txnPayload)})
	body := strings.Join([]string{string(header), string(txnItem), txnPayload, ""}, "\n")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	list, total, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID})
	if err != nil || total != 1 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	if list[0].ExceptionType != "NPlusOneQuery" || !strings.Contains(list[0].Title, "GET /users") {
		t.Fatalf("issue = %+v", list[0])
	}
	txns, spans, err := h.Traces.Trace(p.ID, "tn1")
	if err != nil || len(txns) != 1 || len(spans) != 3 {
		t.Fatalf("trace = %d/%d, %v", len(txns), len(spans), err)
	}
}

func checkInEnvelope(eventID string, item map[string]any) []byte {
	header, _ := json.Marshal(map[string]any{"event_id": eventID})
	itemHeader, _ := json.Marshal(map[string]any{"type": "check_in"})
	payload, _ := json.Marshal(item)
	return []byte(strings.Join([]string{string(header), string(itemHeader), string(payload), ""}, "\n"))
}

func TestEnvelopeStoresCheckIns(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	config := map[string]any{
		"schedule": map[string]any{"type": "crontab", "value": "0 2 * * *"},
		"timezone": "Europe/Berlin",
	}
	items := []map[string]any{
		{"monitor_slug": "nightly", "status": "ok", "environment": "production", "monitor_config": config},
		{"monitor_slug": "nightly", "status": "error", "environment": "production"},
	}
	for i, item := range items {
		eventID := fmt.Sprintf("%032d", i+1)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/",
			strings.NewReader(string(checkInEnvelope(eventID, item))))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post check-in: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}

	views, err := h.Crons.List(p.ID)
	if err != nil || len(views) != 1 {
		t.Fatalf("monitors = %d, %v", len(views), err)
	}
	if views[0].Slug != "nightly" || views[0].ScheduleValue != "0 2 * * *" {
		t.Fatalf("monitor = %+v", views[0].Monitor)
	}
	checkins, err := h.Crons.Checkins(p.ID, views[0].ID, 10)
	if err != nil || len(checkins) != 2 {
		t.Fatalf("check-ins = %d, %v", len(checkins), err)
	}
	found, _, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID, Query: "Cron monitor"})
	if err != nil || len(found) != 1 {
		t.Fatalf("cron issues = %d, %v", len(found), err)
	}
}

func TestEnvelopeStoresFeedback(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	post := func(body string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}

	// A regular error event first, so feedback can link to its issue.
	const errorEventID = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	postEnvelopeBody(t, srv.URL, p, djangoLikeEnvelope(errorEventID, p.PublicKey)).Body.Close()
	list, _, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID})
	if err != nil || len(list) != 1 {
		t.Fatalf("issues = %d, %v", len(list), err)
	}
	issueID := list[0].ID

	// Feedback widget submission referencing that event.
	feedbackPayload, _ := json.Marshal(map[string]any{
		"event_id":    "ffffffffffffffffffffffffffffffff",
		"environment": "production",
		"contexts": map[string]any{"feedback": map[string]any{
			"name":                "Maya R.",
			"email":               "maya@example.com",
			"message":             "It broke on checkout",
			"url":                 "https://example.com/checkout/",
			"associated_event_id": errorEventID,
		}},
	})
	header, _ := json.Marshal(map[string]any{"event_id": "ffffffffffffffffffffffffffffffff"})
	itemHeader, _ := json.Marshal(map[string]any{"type": "feedback", "length": len(feedbackPayload)})
	post(strings.Join([]string{string(header), string(itemHeader), string(feedbackPayload), ""}, "\n"))

	// Older shape: comments instead of message, unknown associated event.
	feedbackPayload2, _ := json.Marshal(map[string]any{
		"event_id": "11111111111111111111111111111111",
		"contexts": map[string]any{"feedback": map[string]any{
			"comments":            "still broken",
			"associated_event_id": "22222222222222222222222222222222",
		}},
	})
	header2, _ := json.Marshal(map[string]any{"event_id": "11111111111111111111111111111111"})
	itemHeader2, _ := json.Marshal(map[string]any{"type": "feedback", "length": len(feedbackPayload2)})
	post(strings.Join([]string{string(header2), string(itemHeader2), string(feedbackPayload2), ""}, "\n"))

	entries, err := h.Feedback.List(p.ID, 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("feedback = %d, %v", len(entries), err)
	}
	byMessage := map[string]feedback.Entry{}
	for _, e := range entries {
		byMessage[e.Message] = e
	}
	linked, ok := byMessage["It broke on checkout"]
	if !ok {
		t.Fatalf("linked feedback missing: %+v", entries)
	}
	if linked.Name != "Maya R." || linked.Email != "maya@example.com" ||
		linked.URL != "https://example.com/checkout/" || linked.Environment != "production" {
		t.Fatalf("linked = %+v", linked)
	}
	if linked.AssociatedIssueID != issueID {
		t.Fatalf("associated issue = %d, want %d", linked.AssociatedIssueID, issueID)
	}
	if unlinked, ok := byMessage["still broken"]; !ok || unlinked.AssociatedIssueID != 0 {
		t.Fatalf("comments fallback = %+v (ok=%v)", unlinked, ok)
	}
}

func TestIssueTitleTruncatesOnRuneBoundary(t *testing.T) {
	got := issueTitle("", "", strings.Repeat("ä", 300))
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != 201 {
		t.Fatalf("title = %q (valid=%v, runes=%d)", got, utf8.ValidString(got), utf8.RuneCountInString(got))
	}
}

func postEnvelopeBody(t *testing.T, srvURL string, p *projects.Project, body []byte) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srvURL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(string(body)))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	return resp
}

func TestEnvelopeSanitizesAndClampsRealSDKPayload(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "sanitized-event-000000000000000"
	event := map[string]any{
		"event_id": eventID, "timestamp": float64(time.Now().Unix()), "level": "nonsense",
		"message": "a\x00b", "release": strings.Repeat("r", 250),
		"transaction": strings.Repeat("t", 250),
		"exception": map[string]any{"values": []map[string]any{{
			"type": "Boom", "value": "boom\x00!",
		}}},
		"breadcrumbs": map[string]any{"values": []map[string]any{
			{"timestamp": float64(time.Now().Unix()), "message": "keep\x00me"},
			{"timestamp": -5, "message": "from before 1970"},
			{"message": 42},
		}},
	}
	payload, _ := json.Marshal(event)
	header, _ := json.Marshal(map[string]any{"event_id": eventID})
	item, _ := json.Marshal(map[string]any{"type": "event", "length": len(payload)})
	body := strings.Join([]string{string(header), string(item), string(payload), ""}, "\n")

	resp := postEnvelopeBody(t, srv.URL, p, []byte(body))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	ev, err := h.Events.Get(eventID)
	if err != nil {
		t.Fatalf("event not stored: %v", err)
	}
	if ev.Message != "ab" || ev.ExceptionValue != "boom!" {
		t.Fatalf("NULs survived: message=%q exception=%q", ev.Message, ev.ExceptionValue)
	}
	if len(ev.Release) != 200 || len(ev.TransactionName) != 200 {
		t.Fatalf("fields not clamped: release=%d transaction=%d", len(ev.Release), len(ev.TransactionName))
	}
	if !strings.Contains(ev.BreadcrumbsJSON, "keepme") || strings.Contains(ev.BreadcrumbsJSON, "before 1970") {
		t.Fatalf("breadcrumbs not sanitized: %s", ev.BreadcrumbsJSON)
	}
	list, _, err := h.Issues.List(issues.ListFilter{ProjectID: p.ID})
	if err != nil || len(list) != 1 || list[0].Level != "error" {
		t.Fatalf("issue level = %+v, %v", list, err)
	}
}

func TestEnvelopeDropsStaleEventAndTransaction(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "stale-event-0000000000000000"
	header, _ := json.Marshal(map[string]any{"event_id": eventID})
	eventItem, _ := json.Marshal(map[string]any{"type": "event"})
	event, _ := json.Marshal(map[string]any{"event_id": eventID, "timestamp": -5, "message": "old"})
	txnItem, _ := json.Marshal(map[string]any{"type": "transaction"})
	txn := `{"event_id":"stale-txn","transaction":"old","start_timestamp":-5,"timestamp":-4}`
	body := strings.Join([]string{string(header), string(eventItem), string(event), string(txnItem), txn, ""}, "\n")

	resp := postEnvelopeBody(t, srv.URL, p, []byte(body))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if _, err := h.Events.Get(eventID); err == nil {
		t.Fatal("pre-1970 event was stored")
	}
	if txns, err := h.Traces.Recent(p.ID, 10, time.Time{}); err != nil || len(txns) != 0 {
		t.Fatalf("pre-1970 transaction was stored: %+v, %v", txns, err)
	}
}

func TestEnvelopeRejectsOversizedItemWith413(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	header, _ := json.Marshal(map[string]any{"event_id": "oversized-0000000000000000"})
	payload := strings.Repeat("x", 100*1024+1)
	item, _ := json.Marshal(map[string]any{"type": "check_in", "length": len(payload)})
	body := strings.Join([]string{string(header), string(item), payload, ""}, "\n")

	resp := postEnvelopeBody(t, srv.URL, p, []byte(body))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
}

func TestEnvelopeSkipsMalformedLogAndSpanEntries(t *testing.T) {
	h, p := newTestHandler(t)
	reg := metrics.NewRegistry()
	reg.CounterVec("splat_envelope_items_skipped_total", "Envelope items accepted but not stored, by item type.", []string{"type"})
	h.Metrics = reg
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	const traceID = "11111111111111111111111111111111"
	const segmentID = "aaaaaaaaaaaaaaaa"
	const rootID = "bbbbbbbbbbbbbbbb"
	const childID = "cccccccccccccccc"

	logPayload := `{"items":[
		{"timestamp":1719398400,"severity_number":9,"body":"keep one","trace_id":"t-mixed"},
		{"timestamp":1719398401,"severity_number":"high","body":"bad severity"},
		null,
		{"timestamp":1719398402,"severity_number":18,"body":{"not":"a string"}},
		{"timestamp":1719398403,"severity_number":17,"body":"keep two"}
	]}`
	spanPayload := fmt.Sprintf(`{"version":2,"items":[
		{"name":"GET /mixed","span_id":%q,"trace_id":%q,"start_timestamp":1719398400,
			"end_timestamp":1719398400.25,"is_segment":true,"status":"ok",
			"attributes":{"sentry.segment.id":{"value":%q,"type":"string"},
			"sentry.op":{"value":"http.server","type":"string"}}},
		{"name":"bad id","span_id":123,"trace_id":%q},
		null,
		{"name":"SELECT 1","span_id":%q,"trace_id":%q,"parent_span_id":%q,
			"start_timestamp":1719398400.01,"end_timestamp":1719398400.09,
			"attributes":{"sentry.segment.id":{"value":%q,"type":"string"},
			"sentry.op":{"value":"db.query","type":"string"}}},
		{"name":"bad attributes","span_id":%q,"trace_id":%q,"attributes":[]}
	]}`, rootID, traceID, segmentID, traceID, childID, traceID, rootID, segmentID, "dddddddddddddddd", traceID)

	logItem, _ := json.Marshal(map[string]any{
		"type": "log", "content_type": "application/vnd.sentry.items.log+json",
		"item_count": 5, "length": len(logPayload),
	})
	spanItem, _ := json.Marshal(map[string]any{
		"type": "span", "content_type": "application/vnd.sentry.items.span.v2+json",
		"item_count": 5, "length": len(spanPayload),
	})
	header, _ := json.Marshal(map[string]any{"event_id": "0123456789abcdef0123456789abcdef"})
	body := strings.Join([]string{
		string(header), string(logItem), logPayload,
		string(spanItem), spanPayload, "",
	}, "\n")

	resp := postEnvelopeBody(t, srv.URL, p, []byte(body))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	entries, err := h.Logs.List(p.ID, logs.Filter{})
	if err != nil || len(entries) != 2 {
		t.Fatalf("logs = %v, %v", entries, err)
	}
	if entries[0].Message != "keep two" || entries[0].Level != "error" ||
		entries[1].Message != "keep one" || entries[1].TraceID != "t-mixed" {
		t.Fatalf("log entries = %+v", entries)
	}

	recent, err := h.Traces.Recent(p.ID, 10, time.Time{})
	if err != nil || len(recent) != 1 || recent[0].SpanCount != 1 {
		t.Fatalf("transactions = %v, %v", recent, err)
	}
	txns, spans, err := h.Traces.Trace(p.ID, traceID)
	if err != nil || len(txns) != 1 || len(spans) != 1 || spans[0].SpanID != childID {
		t.Fatalf("trace = %d txns/%d spans, %v", len(txns), len(spans), err)
	}

	rec := httptest.NewRecorder()
	reg.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		`splat_envelope_items_skipped_total{type="log"} 3`,
		`splat_envelope_items_skipped_total{type="span"} 3`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, rec.Body.String())
		}
	}
}

func TestEnvelopeIngestsTraceMetrics(t *testing.T) {
	h, p := newTestHandler(t)
	reg := metrics.NewRegistry()
	reg.CounterVec("splat_envelope_items_skipped_total", "Envelope items accepted but not stored, by item type.", []string{"type"})
	h.Metrics = reg
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	now := time.Now().UTC()
	ts := float64(now.Unix())
	payload := fmt.Sprintf(`{"version":2,"items":[
		{"timestamp":%v,"trace_id":"5b8efff798038103d269b633813fc60c","span_id":"b0e6f15b45c36b12","name":"orders.created","value":1,"type":"counter","attributes":{"channel":{"value":"web","type":"string"},"sentry.environment":{"value":"staging","type":"string"},"sentry.release":{"value":"1.2.3","type":"string"}}},
		{"timestamp":%v,"trace_id":"5b8efff798038103d269b633813fc60c","name":"bad.value","value":"one","type":"counter"},
		null,
		{"timestamp":%v,"trace_id":"5b8efff798038103d269b633813fc60c","name":"queue.depth","value":42,"unit":"ms","type":"gauge"}
	]}`, ts, ts, ts)
	item, _ := json.Marshal(map[string]any{
		"type": "trace_metric", "content_type": "application/vnd.sentry.items.trace-metric+json",
		"item_count": 4, "length": len(payload),
	})
	header, _ := json.Marshal(map[string]any{"event_id": "0123456789abcdef0123456789abcdef"})
	body := []byte(strings.Join([]string{string(header), string(item), payload, ""}, "\n"))

	post := func() {
		t.Helper()
		resp := postEnvelopeBody(t, srv.URL, p, []byte(body))
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}
	post()
	// A retried delivery stores nothing new (dedupe).
	post()

	q := tracmetrics.Query{
		Identity: tracmetrics.Identity{Name: "orders.created", Type: "counter"},
		Since:    now.Add(-time.Hour), Until: now.Add(time.Minute),
	}
	agg, err := h.TraceMetrics.Aggregates(p.ID, q, []string{"sum"})
	if err != nil {
		t.Fatal(err)
	}
	if *agg.Rows[0].Values["sum"] != 1 {
		t.Fatalf("counter sum = %v, want 1 despite retry", *agg.Rows[0].Values["sum"])
	}
	items, count, err := h.TraceMetrics.Samples(p.ID, q, "", 10, 0)
	if err != nil || len(items) != 1 || count.Total != 1 {
		t.Fatalf("samples = %v count=%+v err=%v", items, count, err)
	}
	if items[0].Environment != "staging" || items[0].Release != "1.2.3" || items[0].SpanID != "b0e6f15b45c36b12" {
		t.Errorf("sample = %+v", items[0])
	}
	if !strings.Contains(items[0].Attributes, `"channel":"web"`) {
		t.Errorf("attributes not flattened: %s", items[0].Attributes)
	}

	rec := httptest.NewRecorder()
	reg.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	// 2 malformed entries counted once (the retry's dedupe is not a skip,
	// and its malformed entries are the same payload re-parsed).
	if !strings.Contains(rec.Body.String(), `splat_envelope_items_skipped_total{type="trace_metric"} 4`) {
		t.Fatalf("skipped counter missing/wrong in:\n%s", rec.Body.String())
	}

	// Disabled ingestion drops the item but still answers 200.
	h.DisableTraceMetrics = true
	post()
	items, _, err = h.TraceMetrics.Samples(p.ID, q, "", 10, 0)
	if err != nil || len(items) != 1 {
		t.Fatalf("after disabled post samples = %d err=%v, want still 1", len(items), err)
	}
}

func TestEnvelopeAssemblesStreamedSpans(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	const traceID = "1e57b752bc6e4544bbaa246cd1d05dee"
	const segmentID = "a1b2c3d4e5f60718"

	post := func(items ...string) {
		t.Helper()
		header, _ := json.Marshal(map[string]any{"event_id": "0123456789abcdef0123456789abcdef"})
		parts := []string{string(header)}
		for _, payload := range items {
			item, _ := json.Marshal(map[string]any{
				"type": "span", "item_count": 1, "length": len(payload),
				"content_type": "application/vnd.sentry.items.span.v2+json",
			})
			parts = append(parts, string(item), payload)
		}
		body := strings.Join(append(parts, ""), "\n")
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
		req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post span envelope: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}

	span := func(name, id, parent string, segment bool, start, end float64, extra string) string {
		attrs := []string{
			fmt.Sprintf(`"sentry.segment.id": {"value": %q, "type": "string"}`, segmentID),
			`"sentry.sdk.name": {"value": "sentry.javascript.browser", "type": "string"}`,
			`"sentry.sdk.version": {"value": "11.4.0", "type": "string"}`,
		}
		if segment {
			attrs = append(attrs,
				fmt.Sprintf(`"sentry.segment.name": {"value": %q, "type": "string"}`, name),
				`"sentry.op": {"value": "http.server", "type": "string"}`,
				`"sentry.release": {"value": "web@2.1.0", "type": "string"}`,
				`"sentry.environment": {"value": "production", "type": "string"}`,
				`"sentry.status.message": {"value": "ok", "type": "string"}`,
			)
		} else {
			attrs = append(attrs, extra)
		}
		return fmt.Sprintf(`{"version":2,"items":[{
			"name":%q,"span_id":%q,"trace_id":%q,"parent_span_id":%q,
			"start_timestamp":%v,"end_timestamp":%v,"is_segment":%v,"status":"ok",
			"attributes":{%s}}]}`, name, id, traceID, parent, start, end, segment, strings.Join(attrs, ","))
	}

	// A child finishes and is sent before its segment root.
	post(span("SELECT users", "b1b2c3d4e5f60719", segmentID, false, 1719398400.01, 1719398400.09,
		`"sentry.op": {"value": "db.query", "type": "string"}`))
	if recent, err := h.Traces.Recent(p.ID, 10, time.Time{}); err != nil || len(recent) != 0 {
		t.Fatalf("transaction before root = %v, %v", recent, err)
	}

	// Segment root plus another child in the same container.
	post(span("GET /api/users", segmentID, "", true, 1719398400.0, 1719398400.25, ""),
		span("GET /app.js", "c1b2c3d4e5f60720", segmentID, false, 1719398400.1, 1719398400.18,
			`"sentry.op": {"value": "resource", "type": "string"}`))

	recent, err := h.Traces.Recent(p.ID, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("transactions = %v, %v", recent, err)
	}
	if recent[0].Name != "GET /api/users" || recent[0].Status != "ok" || recent[0].Platform != "javascript" || recent[0].SpanCount != 2 {
		t.Fatalf("assembled transaction = %+v", recent[0])
	}
	txns, spans, err := h.Traces.Trace(p.ID, traceID)
	if err != nil || len(txns) != 1 || len(spans) != 2 {
		t.Fatalf("trace = %d/%d, %v", len(txns), len(spans), err)
	}

	// LCP lands after the segment root has already been stored.
	post(span("LCP", "d1b2c3d4e5f60721", segmentID, false, 1719398400.3, 1719398400.9,
		`"sentry.op": {"value": "ui.event", "type": "string"}`))
	recent, err = h.Traces.Recent(p.ID, 10, time.Time{})
	if err != nil || len(recent) != 1 {
		t.Fatalf("transactions after late span = %v, %v", recent, err)
	}
	if recent[0].SpanCount != 3 || recent[0].DurationMS < 899.9 || recent[0].DurationMS > 900.1 {
		t.Fatalf("extended transaction = %+v", recent[0])
	}
	_, spans, err = h.Traces.Trace(p.ID, traceID)
	if err != nil || len(spans) != 3 {
		t.Fatalf("trace after late span = %d spans, %v", len(spans), err)
	}
}

func TestEnvelopeAcceptsNullFields(t *testing.T) {
	h, p := newTestHandler(t)
	srv := httptest.NewServer(mux(h))
	defer srv.Close()

	eventID := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	header := map[string]any{"event_id": eventID}
	item := map[string]any{"type": "event"}
	event := map[string]any{
		"event_id": eventID, "timestamp": float64(time.Now().Unix()), "level": "error",
		"platform": "ruby", "message": nil,
		"exception": map[string]any{"values": []map[string]any{{
			"type": "NoMethodError", "value": nil,
			"stacktrace": map[string]any{"frames": []map[string]any{
				{"filename": nil, "function": nil, "module": nil, "lineno": nil, "colno": nil,
					"context_line": nil, "pre_context": nil, "post_context": nil, "vars": nil, "in_app": nil},
			}},
		}}},
		"tags": nil, "user": nil, "sdk": nil, "request": nil,
		"breadcrumbs": map[string]any{"values": []map[string]any{
			{"timestamp": nil, "type": nil, "category": nil, "level": nil, "message": nil, "data": nil},
		}},
		"extra": nil, "contexts": nil,
	}
	hb, _ := json.Marshal(header)
	ib, _ := json.Marshal(item)
	eb, _ := json.Marshal(event)
	body := strings.Join([]string{string(hb), string(ib), string(eb), ""}, "\n")

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/"+strconv.FormatInt(p.ID, 10)+"/envelope/", strings.NewReader(body))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post envelope: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if _, err := h.Events.Get(eventID); err != nil {
		t.Fatalf("event with null fields was dropped: %v", err)
	}
}
