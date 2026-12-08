package forwarding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/secretbox"
)

const testSecret = "test-session-secret-32-bytes-minimum!!"

func newTestSetup(t *testing.T, allowPrivate bool) (*Store, *database.DB, *projects.Project) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "forward.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("Demo", "demo", "production", "go", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return NewStore(db, testSecret, allowPrivate), db, p
}

func testDSN(srv *httptest.Server) string {
	return strings.Replace(srv.URL, "://", "://targetkey@", 1) + "/99"
}

func newTestRelay(store *Store, logger *slog.Logger) *Relay {
	reg := metrics.NewRegistry()
	reg.Counter("splat_events_forwarded_total", "")
	reg.Counter("splat_events_forward_failed_total", "")
	reg.Counter("splat_events_forward_dropped_total", "")
	return NewRelay(store, logger, reg)
}

func counter(t *testing.T, reg *metrics.Registry, name string) float64 {
	t.Helper()
	rec := httptest.NewRecorder()
	reg.Handler()(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if strings.HasPrefix(line, name+" ") {
			v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, name)), 64)
			if err != nil {
				t.Fatalf("parse %s: %v", line, err)
			}
			return v
		}
	}
	return 0
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRelayForwardsEnvelopeUnchanged(t *testing.T) {
	store, _, p := newTestSetup(t, true)
	requests := make(chan *http.Request, 1)
	bodies := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		requests <- r
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	dsn := testDSN(srv)
	if err := store.Save(p.ID, dsn); err != nil {
		t.Fatalf("save DSN: %v", err)
	}

	relay := newTestRelay(store, discardLogger())
	relay.Start()
	t.Cleanup(relay.Close)

	payload := []byte(`{"message":"hello","sdk":{"name":"test.sdk","version":"1.2"}}`)
	itemHeader := []byte(fmt.Sprintf(`{"type":"event","length":%d}`, len(payload)))
	envelope := bytes.Join([][]byte{
		[]byte(`{"event_id":"abc123","sent_at":"2024-01-01T00:00:00Z","dsn":"http://source@old/1"}`),
		itemHeader, payload,
	}, []byte("\n"))
	auth := "Sentry sentry_version=7, sentry_key=sourcekey, sentry_client=test.sdk/1.2"
	relay.Enqueue(p.ID, envelope, auth, true)

	select {
	case r := <-requests:
		if r.URL.Path != "/api/99/envelope/" {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotAuth := r.Header.Get("X-Sentry-Auth")
		if !strings.Contains(gotAuth, "sentry_key=targetkey") || !strings.Contains(gotAuth, "sentry_client=test.sdk/1.2") || strings.Contains(gotAuth, "sourcekey") {
			t.Errorf("auth = %q", gotAuth)
		}
		if r.Header.Get("Content-Type") != "application/x-sentry-envelope" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no forwarded request received")
	}
	body := <-bodies
	lines := bytes.Split(body, []byte("\n"))
	if len(lines) < 3 {
		t.Fatalf("forwarded envelope has %d lines: %s", len(lines), body)
	}
	header := string(lines[0])
	if !strings.Contains(header, `"event_id":"abc123"`) || !strings.Contains(header, `"sent_at":"2024-01-01T00:00:00Z"`) ||
		!strings.Contains(header, `"dsn":"`+dsn+`"`) || strings.Contains(header, "source@old") {
		t.Errorf("envelope header = %s", header)
	}
	if !bytes.Equal(lines[1], itemHeader) {
		t.Errorf("item header changed: %s", lines[1])
	}
	if !bytes.Equal(lines[2], payload) {
		t.Errorf("item payload changed: %s", lines[2])
	}
}

func TestRelayForwardsStoreBodyUnchanged(t *testing.T) {
	store, _, p := newTestSetup(t, true)
	bodyCh := make(chan []byte, 1)
	pathCh := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodyCh <- body
		pathCh <- r.URL.Path
	}))
	defer srv.Close()
	if err := store.Save(p.ID, testDSN(srv)); err != nil {
		t.Fatalf("save DSN: %v", err)
	}

	relay := newTestRelay(store, discardLogger())
	relay.Start()
	t.Cleanup(relay.Close)

	event := []byte(`{"event_id":"abc123","message":"legacy"}`)
	relay.Enqueue(p.ID, event, "", false)
	select {
	case path := <-pathCh:
		if path != "/api/99/store/" {
			t.Errorf("path = %q", path)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no forwarded request received")
	}
	if got := <-bodyCh; !bytes.Equal(got, event) {
		t.Errorf("body = %s, want %s", got, event)
	}
}

func TestRelayFailureIsLoggedOnly(t *testing.T) {
	store, _, p := newTestSetup(t, true)
	var fail atomic.Bool
	fail.Store(true)
	requests := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if err := store.Save(p.ID, testDSN(srv)); err != nil {
		t.Fatalf("save DSN: %v", err)
	}

	var logs lockedBuffer
	relay := newTestRelay(store, slog.New(slog.NewTextHandler(&logs, nil)))
	relay.Start()
	t.Cleanup(relay.Close)

	relay.Enqueue(p.ID, []byte(`{"event_id":"first"}`), "", false)
	select {
	case <-requests:
	case <-time.After(3 * time.Second):
		t.Fatal("first forward never ran")
	}
	// Give the worker a moment to record the failed attempt.
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), "event forwarding failed") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "event forwarding failed") {
		t.Errorf("no failure log: %s", logs.String())
	}

	// A failed send must not stop later events from being relayed.
	fail.Store(false)
	relay.Enqueue(p.ID, []byte(`{"event_id":"second"}`), "", false)
	select {
	case <-requests:
	case <-time.After(3 * time.Second):
		t.Fatal("second forward never ran")
	}
	if got, want := counter(t, relay.metrics, "splat_events_forward_failed_total"), 1.0; got != want {
		t.Errorf("failed counter = %v, want %v", got, want)
	}
}

func TestRelayDropsPastBoundedQueue(t *testing.T) {
	store, _, p := newTestSetup(t, true)
	// Workers are deliberately not started: the queue cannot drain, so the
	// byte ceiling is the only limit under test.
	relay := newTestRelay(store, discardLogger())
	relay.maxBytes = 100

	relay.Enqueue(p.ID, bytes.Repeat([]byte("a"), 60), "", false)
	relay.Enqueue(p.ID, bytes.Repeat([]byte("b"), 60), "", false)  // would make 120 > 100
	relay.Enqueue(p.ID, bytes.Repeat([]byte("c"), 200), "", false) // over the ceiling alone

	if got, want := counter(t, relay.metrics, "splat_events_forward_dropped_total"), 2.0; got != want {
		t.Errorf("dropped counter = %v, want %v", got, want)
	}
	if got := len(relay.queue); got != 1 {
		t.Errorf("queued jobs = %d, want 1", got)
	}
}

func TestValidateDSNSSRF(t *testing.T) {
	cases := []struct {
		name   string
		dsn    string
		allow  bool
		accept bool
	}{
		{"localhost", "http://key@localhost/1", false, false},
		{"loopback", "http://key@127.0.0.1/1", false, false},
		{"link-local", "http://key@169.254.169.254/1", false, false},
		{"private", "http://key@10.0.0.5/1", false, false},
		{"public", "https://key@8.8.8.8/1", false, true},
		{"localhost allowed", "http://key@localhost/1", true, true},
		{"bad scheme", "ftp://key@8.8.8.8/1", true, false},
		{"missing key", "https://8.8.8.8/1", true, false},
		{"non-numeric project", "https://key@8.8.8.8/abc", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateDSN(tc.dsn, tc.allow)
			if tc.accept && err != nil {
				t.Errorf("ValidateDSN(%q) = %v, want nil", tc.dsn, err)
			}
			if !tc.accept && err == nil {
				t.Errorf("ValidateDSN(%q) = nil, want error", tc.dsn)
			}
		})
	}
}

func TestStoreSealsDSNAtRest(t *testing.T) {
	store, db, p := newTestSetup(t, false)
	dsn := "https://targetkey@8.8.8.8/42"
	if err := store.Save(p.ID, dsn); err != nil {
		t.Fatalf("save DSN: %v", err)
	}

	var stored string
	if err := db.QueryRow(`SELECT forward_dsn FROM projects WHERE id = ?`, p.ID).Scan(&stored); err != nil {
		t.Fatalf("read raw column: %v", err)
	}
	if !secretbox.IsEncrypted(stored) {
		t.Errorf("stored DSN is not sealed: %q", stored)
	}
	if strings.Contains(stored, "targetkey") || strings.Contains(stored, "8.8.8.8") {
		t.Errorf("stored DSN leaks plaintext: %q", stored)
	}

	cfg, err := store.Get(p.ID)
	if err != nil || !cfg.HasDSN || cfg.DSN != dsn {
		t.Fatalf("Get = %+v, %v", cfg, err)
	}
	view, err := store.View(p.ID)
	if err != nil || !view.HasDSN || view.Endpoint != "8.8.8.8/42" {
		t.Fatalf("View = %+v, %v", view, err)
	}
	viewJSON, _ := json.Marshal(view)
	if strings.Contains(string(viewJSON), "targetkey") {
		t.Errorf("View leaks the key: %s", viewJSON)
	}

	// A different session secret cannot open the ciphertext.
	other := NewStore(db, "a-completely-different-secret-value!!", false)
	if _, err := other.Get(p.ID); err == nil {
		t.Error("expected decrypt failure with a different secret")
	}

	if err := store.Save(p.ID, ""); err != nil {
		t.Fatalf("clear DSN: %v", err)
	}
	var cleared string
	if err := db.QueryRow(`SELECT forward_dsn FROM projects WHERE id = ?`, p.ID).Scan(&cleared); err != nil {
		t.Fatal(err)
	}
	if cleared != "" {
		t.Errorf("cleared column = %q", cleared)
	}
	cfg, err = store.Get(p.ID)
	if err != nil || cfg.HasDSN {
		t.Fatalf("Get after clear = %+v, %v", cfg, err)
	}
}
