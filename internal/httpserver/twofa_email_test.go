package httpserver

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/notifications"
)

// fakeSMTP speaks just enough SMTP for net/smtp's plain-text delivery path
// (no TLS, no auth), so tests can assert which security emails were sent
// without a real mail server.
type fakeSMTP struct {
	listener net.Listener
	mu       sync.Mutex
	messages []string
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{listener: l}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.handle(conn)
		}
	}()
	t.Cleanup(func() { _ = l.Close() })
	return f
}

func (f *fakeSMTP) handle(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	_, _ = fmt.Fprint(conn, "220 localhost fake smtp\r\n")
	data := false
	var message strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if data {
			if line == ".\r\n" || line == ".\n" {
				_, _ = fmt.Fprint(conn, "250 queued\r\n")
				f.mu.Lock()
				f.messages = append(f.messages, message.String())
				f.mu.Unlock()
				message.Reset()
				data = false
			} else {
				message.WriteString(line)
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
			_, _ = fmt.Fprint(conn, "250-localhost\r\n250 OK\r\n")
		case strings.HasPrefix(line, "MAIL FROM"), strings.HasPrefix(line, "RCPT TO"):
			_, _ = fmt.Fprint(conn, "250 OK\r\n")
		case strings.HasPrefix(line, "DATA"):
			_, _ = fmt.Fprint(conn, "354 send data\r\n")
			data = true
		case strings.HasPrefix(line, "QUIT"):
			_, _ = fmt.Fprint(conn, "221 bye\r\n")
			return
		default:
			_, _ = fmt.Fprint(conn, "250 OK\r\n")
		}
	}
}

func (f *fakeSMTP) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.messages...)
	f.messages = nil
	return out
}

func attachFakeSMTP(t *testing.T, s *Server, f *fakeSMTP) {
	t.Helper()
	host, portText, err := net.SplitHostPort(f.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Notifications.CreateIntegration(notifications.Integration{
		Name: "test mail", Provider: "smtp", IsEnabled: true,
		Credentials: map[string]any{
			"host": host, "port": port, "from": "splat@example.com", "use_tls": false,
		},
	})
	if err != nil {
		t.Fatalf("create smtp integration: %v", err)
	}
}

// postFromIP varies RemoteAddr so the login brute-force limiter does not
// mask the failure-count behavior under test.
func postFromIP(t *testing.T, s *Server, path, body, ip string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":1234"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func expectSecurityEmail(t *testing.T, f *fakeSMTP, to, subject string) {
	t.Helper()
	msgs := f.take()
	if len(msgs) != 1 {
		t.Fatalf("emails = %d, want 1: %q", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0], "To: "+to) || !strings.Contains(msgs[0], "Subject: [Splat] Security: "+subject) {
		t.Fatalf("unexpected email: %q", msgs[0])
	}
}

func Test2FAChangeSecurityEmails(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := startFakeSMTP(t)
	attachFakeSMTP(t, s, f)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	member, _ := a.CreateUser("member", "password123", auth.RoleMember)
	if err := a.SetEmail(member.ID, "member@example.com"); err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	cookie := sessionCookie(t, a, member.ID)

	enable2FAHTTP(t, s, cookie)
	expectSecurityEmail(t, f, "member@example.com", "Two-factor authentication enabled")

	rec := postJSON(t, s, http.MethodPost, "/api/v1/2fa/recovery-codes/regenerate", cookie, `{"password":"password123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("regenerate = %d %s", rec.Code, rec.Body.String())
	}
	expectSecurityEmail(t, f, "member@example.com", "Two-factor recovery codes replaced")

	rec = postJSON(t, s, http.MethodPost, "/api/v1/2fa/disable", cookie, `{"password":"password123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body.String())
	}
	expectSecurityEmail(t, f, "member@example.com", "Two-factor authentication disabled")

	// An admin reset mails the affected user, not the administrator.
	enable2FAHTTP(t, s, cookie)
	f.take()
	rec = postJSON(t, s, http.MethodPost, "/api/v1/users/"+itoa(member.ID)+"/2fa/reset", adminCookie, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reset = %d %s", rec.Code, rec.Body.String())
	}
	expectSecurityEmail(t, f, "member@example.com", "Two-factor authentication reset")
}

func Test2FAWrongCodeSecurityEmail(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := startFakeSMTP(t)
	attachFakeSMTP(t, s, f)
	u, _ := a.CreateUser("guesser", "password123", auth.RoleMember)
	if err := a.SetEmail(u.ID, "guesser@example.com"); err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, u.ID)
	enable2FAHTTP(t, s, cookie)
	f.take()

	rec := postJSON(t, s, http.MethodPost, "/api/v1/login", "", `{"username":"guesser","password":"password123"}`)
	var step struct {
		Challenge string `json:"challenge"`
	}
	jsonBody(t, rec.Body.Bytes(), &step)
	wrong := `{"challenge":"` + step.Challenge + `","code":"000000"}`
	for i := 0; i < 4; i++ {
		rec = postFromIP(t, s, "/api/v1/login/2fa", wrong, fmt.Sprintf("192.0.2.%d", i+1))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong code %d = %d", i+1, rec.Code)
		}
		if msgs := f.take(); len(msgs) != 0 {
			t.Fatalf("alert before threshold: %q", msgs)
		}
	}
	rec = postFromIP(t, s, "/api/v1/login/2fa", wrong, "192.0.2.5")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("threshold wrong code = %d %s", rec.Code, rec.Body.String())
	}
	expectSecurityEmail(t, f, "guesser@example.com", "Multiple failed two-factor attempts")

	// One alert per window: further wrong codes are still rejected but do
	// not flood the mailbox.
	postFromIP(t, s, "/api/v1/login/2fa", wrong, "192.0.2.6")
	if msgs := f.take(); len(msgs) != 0 {
		t.Fatalf("duplicate alert: %q", msgs)
	}
}
