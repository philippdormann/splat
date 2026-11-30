package httpserver

import (
	"net/http/httptest"
	"testing"
)

// TestSPARoutesAreRegistered guards deep links and refreshes: the Go server
// must hand every dashboard route to index.html, not just the client router.
func TestSPARoutesAreRegistered(t *testing.T) {
	s := testHealthServer(t)
	for _, path := range []string{
		"/", "/login", "/issues", "/issues/1", "/projects", "/projects/new",
		"/projects/1", "/projects/1/releases", "/projects/1/releases/1.0",
		"/projects/1/traces/abc", "/projects/1/crons", "/settings",
		"/security", "/preferences", "/assistants", "/invite/token",
	} {
		_, pattern := s.mux.Handler(httptest.NewRequest("GET", path, nil))
		if pattern == "" {
			t.Errorf("GET %s: no route registered", path)
		}
	}
}
