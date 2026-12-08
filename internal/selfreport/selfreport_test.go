package selfreport

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

// captureTransport records events instead of shipping them over the network.
type captureTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (t *captureTransport) Flush(time.Duration) bool              { return true }
func (t *captureTransport) FlushWithContext(context.Context) bool { return true }
func (t *captureTransport) Configure(sentry.ClientOptions)        {}
func (t *captureTransport) Close()                                {}

func (t *captureTransport) SendEvent(event *sentry.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, event)
}

func (t *captureTransport) snapshot() []*sentry.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*sentry.Event(nil), t.events...)
}

func initTestReporter(t *testing.T) *captureTransport {
	t.Helper()
	tr := &captureTransport{}
	if err := initClient(sentry.ClientOptions{
		Dsn:       "https://public@example.com/1",
		Transport: tr,
		Release:   "splat@test",
	}); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() { sentry.CurrentHub().BindClient(nil) })
	return tr
}

func TestCapturePanicReportsRequest(t *testing.T) {
	tr := initTestReporter(t)
	r := httptest.NewRequest("GET", "/api/v1/boom?x=1", nil)
	CapturePanic(context.Background(), r, errors.New("boom"))

	events := tr.snapshot()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Request == nil || ev.Request.URL != "http://example.com/api/v1/boom" {
		t.Fatalf("request = %+v", ev.Request)
	}
	if len(ev.Exception) == 0 || !strings.Contains(ev.Exception[0].Value, "boom") {
		t.Fatalf("exception = %+v", ev.Exception)
	}
	if ev.Tags["component"] != "backend" {
		t.Fatalf("component tag = %q", ev.Tags["component"])
	}
	if ev.Release != "splat@test" {
		t.Fatalf("release = %q", ev.Release)
	}
}

func TestCaptureHTTPErrorGroupsByRoute(t *testing.T) {
	tr := initTestReporter(t)
	r := httptest.NewRequest("GET", "/api/v1/projects/42", nil)
	CaptureHTTPError(r, 500, "GET /api/v1/projects/{id}")

	events := tr.snapshot()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Message != "HTTP 500 GET /api/v1/projects/{id}" {
		t.Fatalf("message = %q", ev.Message)
	}
	if ev.Level != sentry.LevelError {
		t.Fatalf("level = %q", ev.Level)
	}
	if ev.Request == nil || ev.Request.URL != "http://example.com/api/v1/projects/42" {
		t.Fatalf("request = %+v", ev.Request)
	}
}

func TestDisabledReportingIsNoop(t *testing.T) {
	sentry.CurrentHub().BindClient(nil)
	// Must not panic without an initialized client.
	CapturePanic(context.Background(), httptest.NewRequest("GET", "/", nil), "boom")
	CaptureHTTPError(httptest.NewRequest("GET", "/", nil), 500, "")
}
