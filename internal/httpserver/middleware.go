package httpserver

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/selfreport"
)

// recoverMiddleware turns a panicking handler into a generic 500 instead of
// taking down the process - event ingestion processes untrusted payloads,
// so a parsing bug in one request must not affect any other. The panic is
// also self-reported when SPLAT_SELF_DSN is configured.
func recoverMiddleware(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				selfreport.CapturePanic(r.Context(), r, rec)
				logger.Error("panic recovered", "error", rec, "path", r.URL.Path)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// securityHeadersMiddleware sets headers that cost nothing and only ever
// restrict behavior. The Content-Security-Policy below is possible because
// the dashboard is a Vite SPA with no inline scripts/styles and no
// third-party fetches - everything comes from 'self'. If the frontend ever
// gains a CDN dependency, this policy must grow with it (the build will
// keep working, browsers will just refuse to load the new origin).
//
// selfDSN is the DSN Splat reports its own errors to; when it points at an
// externally hosted Sentry, its origin must be allowed in connect-src or
// the browser SDK's deliveries would be blocked.
func securityHeadersMiddleware(secure bool, selfDSN string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; "+
				"img-src 'self' data:; font-src 'self' data:; connect-src 'self'"+dsnConnectSrc(selfDSN)+"; "+
				"frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		// An error tracker is authenticated internal tooling, never public
		// content: keep it out of search indexes even if accidentally
		// exposed. Belt and suspenders with /robots.txt below.
		h.Set("X-Robots-Tag", "noindex, nofollow")
		if secure {
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func loggingMiddleware(logger *slog.Logger, m *metrics.Registry, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logger.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.status, "duration", time.Since(start))
		// r.Pattern is only populated for handlers inside the mux;
		// this middleware wraps it from the outside, so resolve the
		// pattern explicitly ("" when nothing matched). Patterns
		// already include the method ("GET /metrics").
		route := ""
		if m != nil || rec.status >= 500 {
			if mux, ok := next.(*http.ServeMux); ok {
				_, route = mux.Handler(r)
			}
		}
		if m != nil {
			metricRoute := route
			if metricRoute == "" {
				metricRoute = "unknown"
			}
			m.Inc("splat_http_requests_total", metricRoute, strconv.Itoa(rec.status))
		}
		if rec.status >= 500 {
			// Panics never reach this point (recoverMiddleware sits
			// outside and reports them itself); this catches handlers
			// that return a 500 for a server-side failure.
			selfreport.CaptureHTTPError(r, rec.status, route)
		}
	})
}

// dsnConnectSrc returns the CSP source expression for the DSN's origin, so
// the browser SDK may deliver events to an externally hosted Sentry. An
// empty or unparsable DSN adds nothing; same-origin dogfooding is already
// covered by 'self'.
func dsnConnectSrc(dsn string) string {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return " " + u.Scheme + "://" + u.Host
}
