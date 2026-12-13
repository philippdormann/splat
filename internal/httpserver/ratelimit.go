package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ipRateLimiter gives each key (a client IP, or a login identifier) its own
// token bucket so one noisy Django process can't starve ingestion for the
// others. Idle entries are swept periodically so the map can't grow without
// bound.
type ipRateLimiter struct {
	mu       sync.Mutex
	limiters map[string]*entry
	rps      rate.Limit
	burst    int
}

type entry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

func newIPRateLimiter(rps float64, burst int) *ipRateLimiter {
	l := &ipRateLimiter{limiters: map[string]*entry{}, rps: rate.Limit(rps), burst: burst}
	go l.sweep()
	return l
}

func (l *ipRateLimiter) allow(ip string) bool {
	l.mu.Lock()
	e, ok := l.limiters[ip]
	if !ok {
		e = &entry{limiter: rate.NewLimiter(l.rps, l.burst)}
		l.limiters[ip] = e
	}
	e.lastSeen = time.Now()
	l.mu.Unlock()
	return e.limiter.Allow()
}

func (l *ipRateLimiter) sweep() {
	for {
		time.Sleep(10 * time.Minute)
		cutoff := time.Now().Add(-10 * time.Minute)
		l.mu.Lock()
		for ip, e := range l.limiters {
			if e.lastSeen.Before(cutoff) {
				delete(l.limiters, ip)
			}
		}
		l.mu.Unlock()
	}
}

func (s *Server) rateLimit(l *ipRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !l.allow(s.clientIP(r)) {
			tooManyRequests(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loginRateLimit stacks a per-identifier bucket on top of the per-IP one.
// The IP bucket alone lets an attacker distribute guesses over many
// addresses; the identifier bucket (an email/username) alone lets one
// address spray many accounts. Both must allow the attempt.
func (s *Server) loginRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loginIPLimiter.allow(s.clientIP(r)) {
			tooManyRequests(w)
			return
		}
		if key := loginIdentifier(r); key != "" && !s.loginIDLimiter.allow(key) {
			tooManyRequests(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// loginIdentifier reads the claimed account from the request body without
// consuming it for the handler. Unknown claims are left to the per-IP
// bucket so malformed requests can't fill a shared identifier bucket.
func loginIdentifier(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxAPIBodyBytes))
	if err != nil {
		return ""
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var input struct {
		Username string `json:"username"`
	}
	if json.Unmarshal(body, &input) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(input.Username))
}

func tooManyRequests(w http.ResponseWriter) {
	http.Error(w, `{"error":"rate limited"}`, http.StatusTooManyRequests)
}

// clientIP resolves the client address used for rate limiting and audit
// logs. By default that is the TCP peer. When the peer is inside a
// configured trusted-proxy network, X-Forwarded-For is honored: walking
// right-to-left, the first hop that is not itself a trusted proxy is the
// client (anything further left may have been spoofed by that hop's own
// client). If every hop is trusted, the leftmost entry is the client.
// Malformed forwarding headers fall back to the peer.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if len(s.TrustedProxies) == 0 {
		return host
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !s.isTrustedProxy(peer) {
		return host
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return host
	}
	parts := strings.Split(xff, ",")
	addrs := make([]netip.Addr, 0, len(parts))
	for _, p := range parts {
		addr, err := netip.ParseAddr(strings.TrimSpace(p))
		if err != nil {
			return host
		}
		addrs = append(addrs, addr)
	}
	for i := len(addrs) - 1; i >= 0; i-- {
		if !s.isTrustedProxy(addrs[i]) {
			return addrs[i].String()
		}
	}
	return addrs[0].String()
}

func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	for _, p := range s.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
