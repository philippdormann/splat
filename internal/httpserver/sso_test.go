package httpserver

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/config"
	"github.com/philippdormann/splat/internal/sso"
	"github.com/pquerna/otp/totp"
)

// fakeOIDC is a minimal provider for SSO tests: discovery, JWKS, token
// (minting whatever claims the test stages) and userinfo.
type fakeOIDC struct {
	key    *rsa.PrivateKey
	srv    *httptest.Server
	issuer string
	claims map[string]any
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeOIDC{key: key, claims: map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.issuer, "authorization_endpoint": f.issuer + "/auth",
			"token_endpoint": f.issuer + "/token", "userinfo_endpoint": f.issuer + "/userinfo",
			"jwks_uri": f.issuer + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"id_token": f.mint(), "access_token": "acc", "token_type": "Bearer",
		})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"email": "fallback@example.com", "email_verified": true})
	})
	f.srv = httptest.NewServer(mux)
	f.issuer = f.srv.URL
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOIDC) mint() string {
	base := map[string]any{
		"iss": f.issuer, "sub": "sso-sub-1", "aud": "cid",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		"email": "sso@example.com", "email_verified": true,
		"name": "SSO User", "preferred_username": "SSO User!",
	}
	for k, v := range f.claims {
		base[k] = v
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"k1"}`))
	payload, _ := json.Marshal(base)
	pb := base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(header + "." + pb))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return header + "." + pb + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// attachSSO wires SSO against the fake IdP (same session secret as the
// test auth store so flow state verifies).
func attachSSO(t *testing.T, f *fakeOIDC, s *Server) {
	t.Helper()
	s.SSO = sso.NewProvider(sso.Config{
		Issuer: f.issuer, ClientID: "cid", ClientSecret: "sec",
		Name: "TestID", Scopes: "openid email profile",
		RedirectURL: "http://localhost:8080/api/v1/sso/callback",
	}, "test-session-secret-for-2fa-tests")
	if err := s.SSO.Discover(context.Background()); err != nil {
		t.Fatalf("discover: %v", err)
	}
}

// attachSSOWithGroups wires SSO with group-based admin mapping enabled.
func attachSSOWithGroups(t *testing.T, f *fakeOIDC, s *Server, groups []string, claim string) {
	t.Helper()
	s.SSO = sso.NewProvider(sso.Config{
		Issuer: f.issuer, ClientID: "cid", ClientSecret: "sec",
		Name: "TestID", Scopes: "openid email profile",
		RedirectURL: "http://localhost:8080/api/v1/sso/callback",
		AdminGroups: groups, GroupsClaim: claim,
	}, "test-session-secret-for-2fa-tests")
	if err := s.SSO.Discover(context.Background()); err != nil {
		t.Fatalf("discover: %v", err)
	}
}

func ssoRole(t *testing.T, s *Server, cookie string) string {
	t.Helper()
	rec := get(t, s, "/api/v1/me", cookie)
	var me struct {
		Role string `json:"role"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &me)
	return me.Role
}

// ssoLogin runs login → callback for the currently staged claims. The
// flow nonce comes from the redirect's own state, so the minted token
// always matches.
func ssoLogin(t *testing.T, s *Server, f *fakeOIDC) (cookie string, location string) {
	t.Helper()
	rec := get(t, s, "/api/v1/sso/login", "")
	if rec.Code != http.StatusFound {
		t.Fatalf("sso login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(loc.String(), f.issuer+"/auth?") {
		t.Fatalf("redirect = %s", loc.String())
	}
	state := loc.Query().Get("state")
	nonce, ok := s.SSO.NonceForState(state)
	if !ok {
		t.Fatalf("state = %q", state)
	}
	f.claims["nonce"] = nonce
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sso/callback?code=authcode&state="+url.QueryEscape(state), nil)
	cb := httptest.NewRecorder()
	s.Handler().ServeHTTP(cb, req)
	if cb.Code != http.StatusFound {
		t.Fatalf("callback = %d %s", cb.Code, cb.Body.String())
	}
	location = cb.Header().Get("Location")
	for _, c := range cb.Result().Cookies() {
		if c.Name == "splat_session" && c.Value != "" {
			cookie = "splat_session=" + c.Value
		}
	}
	return cookie, location
}

func TestSSOProvisionAndRelogin(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	adminCookie := sessionCookie(t, a, admin.ID)

	rec := get(t, s, "/api/v1/sso/config", "")
	var cfg struct {
		Enabled               bool   `json:"enabled"`
		Name                  string `json:"name"`
		PasswordLoginDisabled bool   `json:"passwordLoginDisabled"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &cfg)
	if !cfg.Enabled || cfg.Name != "TestID" || cfg.PasswordLoginDisabled {
		t.Fatalf("config = %s", rec.Body.String())
	}
	// SSO login disabled server-side: 404.
	s2, _, _, _ := fullTestServer(t)
	if rec := get(t, s2, "/api/v1/sso/login", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unconfigured sso login = %d", rec.Code)
	}

	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("callback -> %q cookie=%v", location, cookie != "")
	}
	rec = get(t, s, "/api/v1/me", cookie)
	var me struct {
		Authenticated bool   `json:"authenticated"`
		Username      string `json:"username"`
		Role          string `json:"role"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &me)
	if !me.Authenticated || me.Role != "member" {
		t.Fatalf("me = %s", rec.Body.String())
	}
	if me.Username != "ssouser" {
		t.Fatalf("username = %q, want sanitized claims handle", me.Username)
	}
	users, err := a.ListUsers()
	if err != nil || len(users) != 2 {
		t.Fatalf("users = %+v %v", users, err)
	}
	var ssoUser auth.User
	for _, u := range users {
		if u.Email == "sso@example.com" {
			ssoUser = u
		}
	}
	if ssoUser.ID == 0 || !ssoUser.SSO {
		t.Fatalf("users = %+v", users)
	}
	firstID := ssoUser.ID

	// Second login resolves the same user, no duplicate.
	cookie2, _ := ssoLogin(t, s, f)
	if cookie2 == "" {
		t.Fatal("relogin failed")
	}
	users, _ = a.ListUsers()
	if len(users) != 2 {
		t.Fatalf("relogin users = %+v", users)
	}
	for _, u := range users {
		if u.Email == "sso@example.com" && u.ID != firstID {
			t.Fatalf("relogin users = %+v", users)
		}
	}
	// Both logins + provisioning are audited.
	total, _ := auditEntries(t, s, adminCookie, "?action=auth.sso_login")
	if total != 2 {
		t.Fatalf("sso login audit = %d, want 2", total)
	}
}

func TestSSOLinksExistingEmail(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)

	pre, _ := a.CreateUser("jane", "password123", auth.RoleMember)
	// Email-only link under another issuer (simulates a pre-created account).
	if err := a.LinkSSO(pre.ID, "sso@example.com", "other-issuer", "other-sub"); err != nil {
		t.Fatal(err)
	}
	cookie, _ := ssoLogin(t, s, f)
	rec := get(t, s, "/api/v1/me", cookie)
	var me struct {
		Username string `json:"username"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &me)
	if me.Username != "jane" {
		t.Fatalf("linked login username = %q, want jane", me.Username)
	}
	users, _ := a.ListUsers()
	if len(users) != 1 || users[0].ID != pre.ID || !users[0].SSO {
		t.Fatalf("users = %+v", users)
	}
}

func TestSSORejects(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	adminCookie := sessionCookie(t, a, admin.ID)

	// Tampered state bounces to login with an error code, no session.
	rec := get(t, s, "/api/v1/sso/login", "")
	loc, _ := url.Parse(rec.Header().Get("Location"))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sso/callback?code=x&state="+url.QueryEscape(loc.Query().Get("state")+"x"), nil)
	cb := httptest.NewRecorder()
	s.Handler().ServeHTTP(cb, req)
	if cb.Code != http.StatusFound || cb.Header().Get("Location") != "/login?ssoError=state" {
		t.Fatalf("tampered callback = %d %q", cb.Code, cb.Header().Get("Location"))
	}
	// Provider-side denial bounces too.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/sso/callback?error=access_denied", nil)
	cb = httptest.NewRecorder()
	s.Handler().ServeHTTP(cb, req)
	if cb.Header().Get("Location") != "/login?ssoError=provider" {
		t.Fatalf("denied callback -> %q", cb.Header().Get("Location"))
	}
	// Unverified email is refused.
	f.claims["email_verified"] = false
	_, location := ssoLogin(t, s, f)
	if location != "/login?ssoError=verify" {
		t.Fatalf("unverified email -> %q", location)
	}
	f.claims["email_verified"] = true
	_ = adminCookie
}

func TestSSOPasswordDisable(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	adminCookie := sessionCookie(t, a, admin.ID)

	// Refused without a configured provider (would lock everyone out).
	rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/sso", adminCookie, `{"passwordLoginDisabled":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disable without sso = %d, want 400", rec.Code)
	}
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	rec = postJSON(t, s, http.MethodPut, "/api/v1/settings/sso", adminCookie, `{"passwordLoginDisabled":true}`)
	if rec.Code != 200 {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body.String())
	}
	// Password login now fails closed...
	rec = postJSON(t, s, http.MethodPost, "/api/v1/login", "", `{"username":"admin","password":"password123"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("password login = %d, want 401", rec.Code)
	}
	// ...while SSO keeps working.
	cookie, _ := ssoLogin(t, s, f)
	if cookie == "" {
		t.Fatal("sso login failed in password-disabled mode")
	}
	// Re-enable to leave a working instance.
	rec = postJSON(t, s, http.MethodPut, "/api/v1/settings/sso", adminCookie, `{"passwordLoginDisabled":false}`)
	if rec.Code != 200 {
		t.Fatalf("re-enable = %d", rec.Code)
	}
}

func TestSSOBypassesLocalTOTP(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)

	cookie, _ := ssoLogin(t, s, f)
	users, _ := a.ListUsers()
	// Enable local 2FA out-of-band, then SSO again: the IdP is trusted,
	// so no second factor is requested.
	key, err := a.BeginTOTPSetup(users[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ConfirmTOTPSetup(users[0].ID, code); err != nil {
		t.Fatal(err)
	}
	cookie2, _ := ssoLogin(t, s, f)
	if cookie2 == "" || cookie2 == cookie {
		t.Fatal("sso login with local 2FA enabled must still issue a fresh session")
	}
}

// ssoCallbackNoSession runs the browser flow up to the callback and returns
// its response, without assuming a session was issued.
func ssoCallbackNoSession(t *testing.T, s *Server, f *fakeOIDC) *httptest.ResponseRecorder {
	t.Helper()
	rec := get(t, s, "/api/v1/sso/login", "")
	if rec.Code != http.StatusFound {
		t.Fatalf("sso login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := loc.Query().Get("state")
	nonce, ok := s.SSO.NonceForState(state)
	if !ok {
		t.Fatalf("state = %q", state)
	}
	f.claims["nonce"] = nonce
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sso/callback?code=authcode&state="+url.QueryEscape(state), nil)
	cb := httptest.NewRecorder()
	s.Handler().ServeHTTP(cb, req)
	if cb.Code != http.StatusFound {
		t.Fatalf("callback = %d %s", cb.Code, cb.Body.String())
	}
	return cb
}

func challengeFromRedirect(t *testing.T, location string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/login" || u.Query().Get("challenge") == "" {
		t.Fatalf("not a 2FA redirect: %q", location)
	}
	return u.Query().Get("challenge")
}

func TestSSOTrustProviderMFARequiresLocalFactor(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	s.OIDCTrustProviderMFA = true
	f := newFakeOIDC(t)
	attachSSO(t, f, s)

	// No factor yet: the callback redirects to inline enrollment with a
	// signed challenge and must not set a session cookie.
	cb := ssoCallbackNoSession(t, s, f)
	challenge := challengeFromRedirect(t, cb.Header().Get("Location"))
	if !strings.Contains(cb.Header().Get("Location"), "enroll=1") || hasSessionCookie(cb) {
		t.Fatalf("enrollment redirect = %q, cookie=%v", cb.Header().Get("Location"), hasSessionCookie(cb))
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/2fa/setup/begin", "", `{"challenge":"`+challenge+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("enroll begin = %d %s", rec.Code, rec.Body.String())
	}
	var begun struct {
		Secret string `json:"secret"`
	}
	jsonBody(t, rec.Body.Bytes(), &begun)
	rec = postJSON(t, s, http.MethodPost, "/api/v1/2fa/setup/confirm", "", `{"challenge":"`+challenge+`","code":"`+totpCode(t, begun.Secret)+`"}`)
	if rec.Code != http.StatusOK || !hasSessionCookie(rec) {
		t.Fatalf("enroll confirm = %d %s", rec.Code, rec.Body.String())
	}

	// A later SSO login with no provider MFA assertion still needs the
	// local code, this time without enrollment.
	cb = ssoCallbackNoSession(t, s, f)
	challenge = challengeFromRedirect(t, cb.Header().Get("Location"))
	if strings.Contains(cb.Header().Get("Location"), "enroll=1") || hasSessionCookie(cb) {
		t.Fatalf("2FA redirect = %q, cookie=%v", cb.Header().Get("Location"), hasSessionCookie(cb))
	}
	// An arbitrary code cannot complete a challenge without a local factor
	// check shortcut.
	rec = postJSON(t, s, http.MethodPost, "/api/v1/login/2fa", "", `{"challenge":"`+challenge+`","code":"bad"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong code = %d, want 401", rec.Code)
	}
	rec = postJSON(t, s, http.MethodPost, "/api/v1/login/2fa", "", `{"challenge":"`+challenge+`","code":"`+totpCode(t, begun.Secret)+`"}`)
	if rec.Code != http.StatusOK || !hasSessionCookie(rec) {
		t.Fatalf("sso local 2fa = %d %s", rec.Code, rec.Body.String())
	}

	users, _ := a.ListUsers()
	if len(users) != 1 || !users[0].TOTPEnabled {
		t.Fatalf("users = %+v", users)
	}
}

func TestSSOTrustProviderMFAHonorsAssertion(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	s.OIDCTrustProviderMFA = true
	f := newFakeOIDC(t)
	attachSSO(t, f, s)

	// An existing account with a local factor: an amr that asserts MFA
	// trusts the provider and issues the session directly.
	u, _ := a.CreateUser("jane", "password123", auth.RoleMember)
	if err := a.LinkSSO(u.ID, "sso@example.com", f.issuer, "sso-sub-1"); err != nil {
		t.Fatal(err)
	}
	key, err := a.BeginTOTPSetup(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ConfirmTOTPSetup(u.ID, code); err != nil {
		t.Fatal(err)
	}

	f.claims["amr"] = []string{"pwd", "otp"}
	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("amr otp login = %q cookie=%v", location, cookie != "")
	}
	f.claims["amr"] = nil
	f.claims["acr"] = "aal2"
	cookie, location = ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("acr aal2 login = %q cookie=%v", location, cookie != "")
	}

	// A single-factor assertion is not MFA: local TOTP is required.
	f.claims["acr"] = "aal1"
	cb := ssoCallbackNoSession(t, s, f)
	challenge := challengeFromRedirect(t, cb.Header().Get("Location"))
	if hasSessionCookie(cb) {
		t.Fatal("single-factor assertion bypassed local TOTP")
	}
	rec := postJSON(t, s, http.MethodPost, "/api/v1/login/2fa", "", `{"challenge":"`+challenge+`","code":"`+code+`"}`)
	if rec.Code != http.StatusOK || !hasSessionCookie(rec) {
		t.Fatalf("local 2fa = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSSODefaultKeepsProviderTrust(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	u, _ := a.CreateUser("jane", "password123", auth.RoleMember)
	if err := a.LinkSSO(u.ID, "sso@example.com", f.issuer, "sso-sub-1"); err != nil {
		t.Fatal(err)
	}
	key, err := a.BeginTOTPSetup(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(key.Secret(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ConfirmTOTPSetup(u.ID, code); err != nil {
		t.Fatal(err)
	}
	// No amr/acr claim and trust off: SSO still bypasses local TOTP.
	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("default sso login = %q cookie=%v", location, cookie != "")
	}
}

func TestUnreachableProviderKeepsOtherPathsWorking(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	issuer := down.URL
	down.Close() // connections are refused from here on

	s.SSO = sso.NewProvider(sso.Config{
		Issuer: issuer, ClientID: "cid", Name: "DownID",
		RedirectURL: "http://localhost:8080/api/v1/sso/callback",
	}, "test-session-secret-for-2fa-tests")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.SSO.RunDiscovery(ctx, s.Logger)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("discovery loop blocked shutdown")
		}
	})

	// SSO stays hidden until discovery succeeds.
	rec := get(t, s, "/api/v1/sso/config", "")
	var cfg struct {
		Enabled bool `json:"enabled"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &cfg)
	if cfg.Enabled {
		t.Fatalf("config = %s, want sso disabled", rec.Body.String())
	}
	if rec := get(t, s, "/api/v1/sso/login", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("sso login = %d, want 404", rec.Code)
	}

	// Password login is unaffected.
	if _, err := a.CreateUser("admin", "password123", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	rec = postJSON(t, s, http.MethodPost, "/api/v1/login", "", `{"username":"admin","password":"password123"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("password login = %d %s", rec.Code, rec.Body.String())
	}

	// Ingestion is unaffected.
	p, err := ps.Create("Down", "down", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := postEnvelope(t, s, p.ID, p.PublicKey, "11111111111111111111111111111111"); code != http.StatusOK {
		t.Fatalf("envelope = %d, want 200", code)
	}
}

func TestSSOGroupAdminSync(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	// Keep a separate break-glass admin so the SSO user is not the
	// protected primary account and can be demoted again.
	breakglass, err := a.CreateUser("breakglass", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, breakglass.ID)
	f := newFakeOIDC(t)
	attachSSOWithGroups(t, f, s, []string{"splat-admins"}, "")

	// First login: matching group promotes the auto-provisioned member.
	f.claims["groups"] = []string{"developers", "splat-admins"}
	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("login = %q cookie=%v", location, cookie != "")
	}
	if role := ssoRole(t, s, cookie); role != auth.RoleAdmin {
		t.Fatalf("role = %q, want admin", role)
	}
	total, entries := auditEntries(t, s, adminCookie, "?action=users.role_changed")
	if total != 1 || entries[0]["detail"] != `{"via":"sso","role":"admin"}` {
		t.Fatalf("role audit = %d %+v", total, entries)
	}

	// Next login without the group demotes back to member.
	f.claims["groups"] = []string{"developers"}
	cookie2, _ := ssoLogin(t, s, f)
	if role := ssoRole(t, s, cookie2); role != auth.RoleMember {
		t.Fatalf("role after group removal = %q, want member", role)
	}
	total, _ = auditEntries(t, s, adminCookie, "?action=users.role_changed")
	if total != 2 {
		t.Fatalf("role audit after demotion = %d, want 2", total)
	}
}

func TestSSOGroupAdminSyncKeepsBreakGlassAdmin(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	// The first user is the break-glass admin and cannot be demoted.
	first, err := a.CreateUser("breakglass", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.LinkSSO(first.ID, "sso@example.com", "other-issuer", "other-sub"); err != nil {
		t.Fatal(err)
	}
	f := newFakeOIDC(t)
	f.claims["groups"] = []string{"developers"}
	attachSSOWithGroups(t, f, s, []string{"splat-admins"}, "")

	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("login = %q cookie=%v", location, cookie != "")
	}
	if role := ssoRole(t, s, cookie); role != auth.RoleAdmin {
		t.Fatalf("break-glass role = %q, want admin", role)
	}
	if role := a.RoleOf(first.ID); role != auth.RoleAdmin {
		t.Fatalf("stored break-glass role = %q, want admin", role)
	}
}

func TestSSOGroupAdminSyncUnsetLeavesRoles(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	first, err := a.CreateUser("breakglass", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.LinkSSO(first.ID, "sso@example.com", "other-issuer", "other-sub"); err != nil {
		t.Fatal(err)
	}
	f := newFakeOIDC(t)
	f.claims["groups"] = []string{"developers"} // would demote if mapping were on
	attachSSO(t, f, s)                          // no admin groups configured

	cookie, _ := ssoLogin(t, s, f)
	if role := ssoRole(t, s, cookie); role != auth.RoleAdmin {
		t.Fatalf("role = %q, want untouched admin", role)
	}
	total, _ := auditEntries(t, s, cookie, "?action=users.role_changed")
	if total != 0 {
		t.Fatalf("unexpected role audit = %d", total)
	}
}

func TestSSOGroupAdminSyncCustomClaim(t *testing.T) {
	s, _, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	f.claims["realm_groups"] = []string{"splat-admins"}
	f.claims["groups"] = []string{"unrelated"}
	attachSSOWithGroups(t, f, s, []string{"splat-admins"}, "realm_groups")

	cookie, _ := ssoLogin(t, s, f)
	if role := ssoRole(t, s, cookie); role != auth.RoleAdmin {
		t.Fatalf("role = %q, want admin from custom claim", role)
	}
}

func TestSSOAutoProvisionDisabledAllowlist(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	s.OIDCDisableAutoProvision = true
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)

	// Unknown identity: refused, and no account is created.
	cookie, location := ssoLogin(t, s, f)
	if cookie != "" || !strings.Contains(location, "ssoError=notprovisioned") {
		t.Fatalf("login = cookie %q location %q, want notprovisioned refusal", cookie, location)
	}
	if _, err := a.FindBySSO(f.issuer, "sso-sub-1"); err == nil {
		t.Fatal("account was auto-provisioned while disabled")
	}

	// Pre-create the passwordless account with its identity linked.
	rec := postJSON(t, s, http.MethodPost, "/api/v1/users/sso", adminCookie,
		`{"username":"precreated","email":"sso@example.com","role":"member","subject":"sso-sub-1"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create sso user = %d %s", rec.Code, rec.Body.String())
	}
	cookie, location = ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("precreated login = %q cookie=%v", location, cookie != "")
	}
	rec = get(t, s, "/api/v1/me", cookie)
	if !strings.Contains(rec.Body.String(), `"username":"precreated"`) {
		t.Fatalf("me = %s, want the pre-created account", rec.Body.String())
	}

	// A different identity presenting the same email is refused: the
	// passwordless account belongs to the identity it linked to.
	f.claims["sub"] = "someone-else"
	cookie, location = ssoLogin(t, s, f)
	if cookie != "" || !strings.Contains(location, "ssoError=conflict") {
		t.Fatalf("conflicting login = cookie %q location %q, want conflict refusal", cookie, location)
	}
	delete(f.claims, "sub")

	// Config advertises auto-provisioning off.
	rec = get(t, s, "/api/v1/sso/config", "")
	if !strings.Contains(rec.Body.String(), `"autoProvision":false`) {
		t.Fatalf("sso config = %s", rec.Body.String())
	}
}

func TestSSOGroupProjectGrantsSync(t *testing.T) {
	s, a, teamsStore, ps := fullTestServer(t)
	storeProj, err := ps.Create("Store", "store", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	otherProj, err := ps.Create("Other", "other", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeOIDC(t)
	attachSSO(t, f, s)
	s.OIDCGroupProjects = []config.GroupProjectMapping{
		{Group: "shop-team", Projects: []string{"store", "other"}},
		{Group: "platform", Projects: []string{"store"}},
	}
	has := func(projectID, userID int64) bool {
		members, err := teamsStore.ProjectMembers(projectID)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range members {
			if id == userID {
				return true
			}
		}
		return false
	}

	f.claims["groups"] = []string{"shop-team"}
	cookie, location := ssoLogin(t, s, f)
	if location != "/" || cookie == "" {
		t.Fatalf("login = %q cookie=%v", location, cookie != "")
	}
	u, err := a.FindBySSO(f.issuer, "sso-sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if !has(storeProj.ID, u.ID) || !has(otherProj.ID, u.ID) {
		t.Fatal("shop-team login must grant both mapped projects")
	}

	// Losing shop-team but keeping platform keeps store, drops other.
	f.claims["groups"] = []string{"platform"}
	if _, location := ssoLogin(t, s, f); location != "/" {
		t.Fatalf("second login = %q", location)
	}
	if !has(storeProj.ID, u.ID) {
		t.Fatal("platform group must keep the store grant")
	}
	if has(otherProj.ID, u.ID) {
		t.Fatal("unmapped-group project grant must be revoked on sync")
	}
}
