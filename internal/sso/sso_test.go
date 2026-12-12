package sso

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeIdP is a minimal OIDC provider: discovery, JWKS, token and
// userinfo endpoints backed by one generated RSA key.
type fakeIdP struct {
	t      *testing.T
	key    *rsa.PrivateKey
	kid    string
	issuer string
	srv    *httptest.Server
	mutate func(claims map[string]any)
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{t: t, key: key, kid: "test-key-1"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 f.issuer,
			"authorization_endpoint": f.issuer + "/auth",
			"token_endpoint":         f.issuer + "/token",
			"userinfo_endpoint":      f.issuer + "/userinfo",
			"jwks_uri":               f.issuer + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "use": "sig", "kid": f.kid, "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "authorization_code" {
			http.Error(w, "bad grant", http.StatusBadRequest)
			return
		}
		user, _, _ := r.BasicAuth()
		if user != "test-client" {
			http.Error(w, "bad client", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"id_token":     f.idToken(map[string]any{}),
			"access_token": "test-access",
			"token_type":   "Bearer",
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-access" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"email": "fallback@example.com", "email_verified": true})
	})
	f.srv = httptest.NewServer(mux)
	f.issuer = f.srv.URL
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) idToken(over map[string]any) string {
	claims := map[string]any{
		"iss": f.issuer, "sub": "user-123", "aud": "test-client",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"nonce": "test-nonce", "email": "user@example.com", "email_verified": true,
		"name": "Test User", "preferred_username": "testuser",
	}
	for k, v := range over {
		claims[k] = v
	}
	if f.mutate != nil {
		f.mutate(claims)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test-key-1","typ":"JWT"}`))
	payload, _ := json.Marshal(claims)
	pb := base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(header + "." + pb))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return header + "." + pb + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func testProvider(t *testing.T, f *fakeIdP, additional ...string) *Provider {
	t.Helper()
	return NewProvider(Config{
		Issuer: f.issuer, ClientID: "test-client", ClientSecret: "s3cret",
		Name: "Test", Scopes: "openid email profile", RedirectURL: "http://localhost/cb",
		AdditionalAudiences: additional,
	}, "server-secret")
}

func TestFlowStateRoundtrip(t *testing.T) {
	p := NewProvider(Config{}, "server-secret")
	state, nonce, verifier, err := p.NewFlow()
	if err != nil {
		t.Fatal(err)
	}
	n2, v2, ok := p.VerifyFlow(state)
	if !ok || n2 != nonce || v2 != verifier {
		t.Fatal("valid state rejected")
	}
	if _, _, ok := p.VerifyFlow(state + "x"); ok {
		t.Fatal("tampered state accepted")
	}
	// No server secret: fail closed.
	q := NewProvider(Config{}, "")
	if _, _, _, err := q.NewFlow(); err == nil {
		t.Fatal("stateless flow must fail")
	}
	if _, _, ok := q.VerifyFlow(state); ok {
		t.Fatal("stateless verify must fail")
	}
}

func TestFullFlowAgainstFakeIdP(t *testing.T) {
	f := newFakeIdP(t)
	p := testProvider(t, f)
	ctx := context.Background()

	redirect, state, err := p.AuthURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(redirect, f.issuer+"/auth?") || !strings.Contains(redirect, "code_challenge=") {
		t.Fatalf("auth url = %s", redirect)
	}
	if _, _, ok := p.VerifyFlow(state); !ok {
		t.Fatal("own state rejected")
	}
	idToken, accessToken, err := p.Exchange(ctx, "auth-code", "verifier-is-not-checked-by-fake")
	if err != nil {
		t.Fatal(err)
	}
	if accessToken != "test-access" {
		t.Fatalf("access token = %q", accessToken)
	}
	claims, err := p.VerifyIDToken(ctx, idToken, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "user-123" || claims.Email != "user@example.com" || !claims.EmailVerified {
		t.Fatalf("claims = %+v", claims)
	}
	if claims.PreferredUsername != "testuser" || claims.Name != "Test User" {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestVerifyRejects(t *testing.T) {
	f := newFakeIdP(t)
	p := testProvider(t, f)
	ctx := context.Background()

	cases := map[string]map[string]any{
		"nonce":    {"nonce": "wrong"},
		"audience": {"aud": "other-client"},
		"issuer":   {"iss": "https://evil.example.com"},
		"expired":  {"exp": time.Now().Add(-time.Hour).Unix()},
		"no-sub":   {"sub": ""},
	}
	for name, over := range cases {
		tok := f.idToken(over)
		// The nonce case keeps a valid token shape; others too.
		if _, err := p.VerifyIDToken(ctx, tok, "test-nonce"); err == nil {
			t.Fatalf("%s: bad token accepted", name)
		}
	}
	if _, err := p.VerifyIDToken(ctx, "not.a.token", "test-nonce"); err == nil {
		t.Fatal("garbage accepted")
	}
	// Unverified email is rejected...
	tok := f.idToken(map[string]any{"email_verified": false})
	if _, err := p.VerifyIDToken(ctx, tok, "test-nonce"); err == nil {
		t.Fatal("unverified email accepted")
	}
	// ...and a missing flag is not verified either: the token is
	// accepted (subject-linked logins do not depend on the email), but
	// EmailVerified stays false so email-based linking stays gated.
	tok = f.idToken(map[string]any{"email_verified": nil})
	c, err := p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil || c.EmailVerified {
		t.Fatalf("missing flag: %+v %v", c, err)
	}
}

func TestAdditionalTrustedAudiences(t *testing.T) {
	f := newFakeIdP(t)
	ctx := context.Background()

	cases := []struct {
		name string
		aud  any
		p    *Provider
		want bool
	}{
		{"client id", "test-client", testProvider(t, f), true},
		{"additional string", "extra-aud", testProvider(t, f, "extra-aud"), true},
		{"additional among many", []any{"other", "extra-b"}, testProvider(t, f, "extra-b"), true},
		{"unlisted audience", "unknown", testProvider(t, f, "extra-aud"), false},
		{"array without a trusted audience", []any{"other"}, testProvider(t, f, "extra-aud"), false},
	}
	for _, tc := range cases {
		tok := f.idToken(map[string]any{"aud": tc.aud})
		_, err := tc.p.VerifyIDToken(ctx, tok, "test-nonce")
		if accepted := err == nil; accepted != tc.want {
			t.Fatalf("%s: accepted=%v, err=%v", tc.name, accepted, err)
		}
	}
}

func TestUserinfoFallback(t *testing.T) {
	f := newFakeIdP(t)
	p := testProvider(t, f)
	ctx := context.Background()

	// ID token without email: userinfo fills it in.
	tok := f.idToken(map[string]any{"email": "", "email_verified": nil})
	c, err := p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.FillEmail(ctx, &c, "test-access"); err != nil {
		t.Fatal(err)
	}
	if c.Email != "fallback@example.com" || !c.EmailVerified {
		t.Fatalf("claims = %+v", c)
	}
	// Nothing to fill and nothing available: error.
	c2 := Claims{}
	if err := p.FillEmail(ctx, &c2, "bad-token"); err == nil {
		t.Fatal("userinfo failure tolerated")
	}
}

func TestGroupsClaimAndAdminDecision(t *testing.T) {
	f := newFakeIdP(t)
	p := NewProvider(Config{
		Issuer: f.issuer, ClientID: "test-client", ClientSecret: "s3cret",
		RedirectURL: "http://localhost/cb", AdminGroups: []string{"admins", "ops"},
	}, "server-secret")
	ctx := context.Background()

	tok := f.idToken(map[string]any{"groups": []any{"members", "ops", ""}})
	c, err := p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if !p.AdminGroupsEnabled() || !p.IsAdmin(c) {
		t.Fatalf("matching group not detected: %+v", c)
	}

	tok = f.idToken(map[string]any{"groups": []any{"members"}})
	c, err = p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if p.IsAdmin(c) {
		t.Fatal("non-matching group granted admin")
	}

	// A custom claim name, including the single-string form.
	q := NewProvider(Config{
		Issuer: f.issuer, ClientID: "test-client", ClientSecret: "s3cret",
		RedirectURL: "http://localhost/cb", AdminGroups: []string{"admins"},
		GroupsClaim: "realm_groups",
	}, "server-secret")
	tok = f.idToken(map[string]any{"realm_groups": "admins", "groups": []any{"random"}})
	c, err = q.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if !q.IsAdmin(c) {
		t.Fatalf("custom groups claim ignored: %+v", c)
	}

	// Wrong claim shape or no claim at all: no groups, no admin.
	tok = f.idToken(map[string]any{"realm_groups": 42})
	c, err = q.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil || len(c.Groups) != 0 || q.IsAdmin(c) {
		t.Fatalf("malformed claim: %+v %v", c, err)
	}
}

func TestAdminMappingDisabledLeavesDecisionToCaller(t *testing.T) {
	p := testProvider(t, newFakeIdP(t))
	if p.AdminGroupsEnabled() {
		t.Fatal("empty admin groups must disable role sync")
	}
	if p.IsAdmin(Claims{Groups: []string{"admins"}}) {
		t.Fatal("disabled mapping must not claim admin")
	}
}

func TestDiscoveryMismatch(t *testing.T) {
	f := newFakeIdP(t)
	p := NewProvider(Config{
		Issuer: f.issuer, ClientID: "test-client", ClientSecret: "s3cret",
		RedirectURL: "http://localhost/cb",
	}, "server-secret")
	// Point the issuer at a server whose document names another issuer.
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": "https://evil.example.com", "authorization_endpoint": "x",
			"token_endpoint": "x", "jwks_uri": "x",
		})
	}))
	defer evil.Close()
	p.cfg.Issuer = evil.URL
	if _, err := p.discovery(context.Background()); err == nil {
		t.Fatal("issuer mismatch tolerated")
	}
}

func TestRunDiscoveryRetriesUntilReachable(t *testing.T) {
	var issuer string
	var attempts atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) < 3 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/auth",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	}))
	srv.Start()
	issuer = srv.URL
	defer srv.Close()

	p := NewProvider(Config{Issuer: issuer, ClientID: "test-client"}, "secret")
	if p.Discovered() {
		t.Fatal("provider discovered without a request")
	}
	done := make(chan struct{})
	go func() {
		p.runDiscovery(context.Background(), quietLogger(), time.Millisecond, 2*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery loop did not converge")
	}
	if !p.Discovered() {
		t.Fatal("reachable provider not exposed")
	}
	if n := attempts.Load(); n < 3 {
		t.Fatalf("attempts = %d, want retries after failures", n)
	}
}

func TestRunDiscoveryCancelDuringBackoff(t *testing.T) {
	attempted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case attempted <- struct{}{}:
		default:
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	p := NewProvider(Config{Issuer: srv.URL, ClientID: "test-client"}, "secret")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		p.runDiscovery(ctx, quietLogger(), time.Hour, time.Hour)
		close(done)
	}()
	select {
	case <-attempted:
	case <-time.After(5 * time.Second):
		t.Fatal("no discovery attempt")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("backoff blocked shutdown")
	}
}

func TestRunDiscoveryCancelDuringRequest(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	p := NewProvider(Config{Issuer: srv.URL, ClientID: "test-client"}, "secret")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		p.runDiscovery(ctx, quietLogger(), time.Hour, time.Hour)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no discovery request")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight discovery blocked shutdown")
	}
}

func TestMFAAssertionFromClaims(t *testing.T) {
	cases := []struct {
		name string
		c    Claims
		want bool
	}{
		{"no claims", Claims{}, false},
		{"password only", Claims{AMR: []string{"pwd"}}, false},
		{"email only", Claims{AMR: []string{"email"}}, false},
		{"amr mfa", Claims{AMR: []string{"pwd", "mfa"}}, true},
		{"amr otp", Claims{AMR: []string{"otp"}}, true},
		{"amr webauthn", Claims{AMR: []string{"pwd", "webauthn"}}, true},
		{"amr hardware key", Claims{AMR: []string{"hwk"}}, true},
		{"acr aal2", Claims{ACR: "aal2"}, true},
		{"acr mfa case insensitive", Claims{ACR: " MFA "}, true},
		{"acr microsoft", Claims{ACR: "http://schemas.microsoft.com/claims/multipleauthn"}, true},
		{"acr single factor", Claims{ACR: "aal1"}, false},
		{"acr lookalike", Claims{ACR: "https://example.com/not-mfa"}, false},
	}
	for _, tc := range cases {
		if got := tc.c.MFAAsserted(); got != tc.want {
			t.Errorf("%s: MFAAsserted = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMFAAssertionParsedFromIDToken(t *testing.T) {
	f := newFakeIdP(t)
	p := testProvider(t, f)
	ctx := context.Background()

	tok := f.idToken(map[string]any{"amr": []any{"pwd", "otp"}, "acr": "aal2"})
	c, err := p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.AMR) != 2 || c.AMR[1] != "otp" || c.ACR != "aal2" || !c.MFAAsserted() {
		t.Fatalf("claims = %+v", c)
	}

	// A single-string amr and a malformed acr do not assert MFA by accident.
	tok = f.idToken(map[string]any{"amr": "pwd", "acr": map[string]any{"level": "mfa"}})
	c, err = p.VerifyIDToken(ctx, tok, "test-nonce")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.AMR) != 1 || c.AMR[0] != "pwd" || c.ACR != "" || c.MFAAsserted() {
		t.Fatalf("claims = %+v", c)
	}
}
