// Package selfreport wires Splat's own failures into a Sentry-compatible
// tracker - typically the Splat instance itself, i.e. dogfooding. It is
// opt-in via SPLAT_SELF_DSN: with no DSN configured every call is a no-op.
package selfreport

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
)

// FlushTimeout bounds how long shutdown waits for queued events. Telemetry
// must never hold up a restart.
const FlushTimeout = 2 * time.Second

// Init starts reporting to dsn. An empty DSN disables reporting and is not an
// error; a malformed DSN returns the SDK's error so the caller can decide.
func Init(dsn, release string) error {
	if strings.TrimSpace(dsn) == "" {
		return nil
	}
	return initClient(sentry.ClientOptions{
		Dsn:     dsn,
		Release: release,
		// Attach stacktraces to messages too, not only recovered panics.
		AttachStacktrace: true,
	})
}

// initClient is Init with full SDK options, so tests can inject a transport.
func initClient(options sentry.ClientOptions) error {
	if err := sentry.Init(options); err != nil {
		return err
	}
	sentry.ConfigureScope(func(scope *sentry.Scope) {
		scope.SetTag("component", "backend")
	})
	return nil
}

// Flush delivers queued events before exit (best effort within timeout).
func Flush(timeout time.Duration) {
	sentry.Flush(timeout)
}

// CapturePanic reports a recovered panic together with the HTTP request it
// happened in. It is a no-op when reporting is disabled.
func CapturePanic(ctx context.Context, r *http.Request, rec any) {
	hub := sentry.CurrentHub().Clone()
	if r != nil {
		hub.Scope().SetRequest(r)
	}
	hub.RecoverWithContext(ctx, rec)
}

// CaptureHTTPError reports a request that finished with a 5xx status. route
// is the mux pattern (e.g. "GET /api/v1/projects/{id}", method included) so
// per-id URLs group into one issue; when empty, method and raw path are used.
func CaptureHTTPError(r *http.Request, status int, route string) {
	hub := sentry.CurrentHub().Clone()
	hub.Scope().SetRequest(r)
	hub.Scope().SetLevel(sentry.LevelError)
	target := route
	if target == "" {
		target = r.Method + " " + r.URL.Path
	}
	hub.CaptureMessage(fmt.Sprintf("HTTP %d %s", status, target))
}
