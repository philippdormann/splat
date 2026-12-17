package httpserver

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// TestSPARoutesAreRegistered guards deep links and refreshes: the Go server
// must hand every dashboard route to index.html, not just the client router.
func TestSPARoutesAreRegistered(t *testing.T) {
	s := testHealthServer(t)
	for _, path := range []string{
		"/", "/login", "/issues", "/issues/1", "/triage", "/projects", "/projects/new",
		"/projects/1", "/projects/1/releases", "/projects/1/releases/1.0",
		"/projects/1/logs", "/projects/1/traces", "/projects/1/traces/abc",
		"/projects/1/performance", "/projects/1/metrics",
		"/projects/1/crons", "/settings", "/security", "/preferences",
		"/assistants", "/invite/token",
	} {
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Errorf("GET %s: status %d, want 200", path, rec.Code)
		}
		if !strings.HasPrefix(rec.Body.String(), "<!doctype html>") {
			t.Errorf("GET %s: response is not the SPA shell", path)
		}
	}
}
