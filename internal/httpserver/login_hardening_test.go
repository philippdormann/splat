package httpserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// loginFromIP posts a password login from a distinct address so the
// per-IP and per-account buckets can be tested independently.
func loginFromIP(t *testing.T, s *Server, ip, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"username":` + fmt.Sprintf("%q", username) + `,"password":` + fmt.Sprintf("%q", password) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":12345"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// freezeLoginLimits removes token refill so these tests do not depend on
// how long bcrypt takes (the race detector slows it by an order of magnitude).
func freezeLoginLimits(s *Server) {
	s.loginIPLimiter = newIPRateLimiter(0, 5)
	s.loginIDLimiter = newIPRateLimiter(0, 5)
}

func TestLoginRateLimitPerAccountAcrossIPs(t *testing.T) {
	s, _, _, _ := fullTestServer(t)
	freezeLoginLimits(s)
	// The identifier bucket is normalized, so mixed case shares a bucket.
	for i := 0; i < 5; i++ {
		rec := loginFromIP(t, s, fmt.Sprintf("203.0.113.%d", i+1), "Alice@Example.com", "wrong-password")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d from a fresh IP = %d, want 401: %s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := loginFromIP(t, s, "203.0.114.1", "alice@example.com", "wrong-password")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 6 for the same account = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	// A different account from a fresh IP still reaches the handler.
	rec = loginFromIP(t, s, "203.0.114.2", "bob@example.com", "wrong-password")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("different account = %d, want 401: %s", rec.Code, rec.Body.String())
	}
}

func TestLoginRateLimitStillPerIP(t *testing.T) {
	s, _, _, _ := fullTestServer(t)
	freezeLoginLimits(s)
	for i := 0; i < 5; i++ {
		rec := loginFromIP(t, s, "198.51.100.7", fmt.Sprintf("user%d@example.com", i), "wrong-password")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d from one IP = %d, want 401: %s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := loginFromIP(t, s, "198.51.100.7", "another@example.com", "wrong-password")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 6 from one IP = %d, want 429: %s", rec.Code, rec.Body.String())
	}
}

func TestLoginFailuresDoNotRevealAccountState(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	if _, err := a.CreateUser("known", "password123", "member"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateSSOUser("sso-only", "sso@example.com", "issuer", "subject"); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ username, password string }{
		{"nobody@example.com", "password123"}, // unknown account
		{"known", "wrong-password"},           // wrong password
		{"sso-only", "password123"},           // account with no usable password
	}
	for i, tc := range cases {
		rec := loginFromIP(t, s, fmt.Sprintf("192.0.2.%d", i+1), tc.username, tc.password)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s = %d, want 401: %s", tc.username, rec.Code, rec.Body.String())
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"invalid username or password"}` {
			t.Fatalf("%s revealed account state: %s", tc.username, got)
		}
		if hasSessionCookie(rec) {
			t.Fatalf("%s issued a session on failed login", tc.username)
		}
	}
}
