package httpserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"
	"github.com/philippdormann/splat/internal/auth"
)

const (
	testRPID   = "localhost"
	testOrigin = "http://localhost:8080"
)

func passkeyTestServer(t *testing.T) (*Server, *auth.Store) {
	t.Helper()
	s, a, _, _ := fullTestServer(t)
	pk, err := auth.NewPasskeyStore(s.DB, "test-session-secret-for-2fa-tests", testRPID, []string{testOrigin})
	if err != nil {
		t.Fatalf("passkey store: %v", err)
	}
	s.Passkeys = pk
	return s, a
}

// syntheticPasskey is a tiny software authenticator: it produces a real
// ES256 attestation and assertions, so the full ceremony is exercised
// through the library's verification code rather than stubbed out.
type syntheticPasskey struct {
	key     *ecdsa.PrivateKey
	id      []byte
	counter uint32
	rpID    string
	origin  string
}

func newSyntheticPasskey(t *testing.T) *syntheticPasskey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		t.Fatal(err)
	}
	return &syntheticPasskey{key: key, id: id, rpID: testRPID, origin: testOrigin}
}

func (a *syntheticPasskey) rpHash() []byte {
	sum := sha256.Sum256([]byte(a.rpID))
	return sum[:]
}

func (a *syntheticPasskey) clientData(kind, challenge string) []byte {
	return []byte(fmt.Sprintf(`{"type":"%s","challenge":"%s","origin":"%s","crossOrigin":false}`,
		kind, challenge, a.origin))
}

func (a *syntheticPasskey) registration(challenge string) []byte {
	pub := map[int]any{
		1:  2,  // key type: EC2
		3:  -7, // algorithm: ES256
		-1: 1,  // curve: P-256
		-2: a.key.PublicKey.X.FillBytes(make([]byte, 32)),
		-3: a.key.PublicKey.Y.FillBytes(make([]byte, 32)),
	}
	cose, err := cbor.Marshal(pub)
	if err != nil {
		panic(err)
	}
	flags := byte(0x45) // UP | UV | AT
	authData := append([]byte{}, a.rpHash()...)
	authData = append(authData, flags)
	counter := make([]byte, 4)
	binary.BigEndian.PutUint32(counter, a.counter)
	authData = append(authData, counter...)
	authData = append(authData, make([]byte, 16)...)
	idLen := make([]byte, 2)
	binary.BigEndian.PutUint16(idLen, uint16(len(a.id)))
	authData = append(authData, idLen...)
	authData = append(authData, a.id...)
	authData = append(authData, cose...)
	attestation, err := cbor.Marshal(map[string]any{
		"fmt":      "none",
		"attStmt":  map[string]any{},
		"authData": authData,
	})
	if err != nil {
		panic(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	return []byte(fmt.Sprintf(`{"id":"%s","rawId":"%s","type":"public-key","response":{"attestationObject":"%s","clientDataJSON":"%s"}}`,
		b64(a.id), b64(a.id), b64(attestation), b64(a.clientData("webauthn.create", challenge))))
}

func (a *syntheticPasskey) assertion(challenge, userHandle string) []byte {
	a.counter++
	flags := byte(0x05) // UP | UV
	authData := append([]byte{}, a.rpHash()...)
	authData = append(authData, flags)
	counter := make([]byte, 4)
	binary.BigEndian.PutUint32(counter, a.counter)
	authData = append(authData, counter...)
	clientData := a.clientData("webauthn.get", challenge)
	hash := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), hash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		panic(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	return []byte(fmt.Sprintf(`{"id":"%s","rawId":"%s","type":"public-key","response":{"authenticatorData":"%s","clientDataJSON":"%s","signature":"%s","userHandle":"%s"}}`,
		b64(a.id), b64(a.id), b64(authData), b64(clientData), b64(sig), userHandle))
}

var ipCounter int

func postPasskey(t *testing.T, s *Server, method, path, cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	ipCounter++
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1234", (ipCounter/250)%250, ipCounter%250)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func parseCeremony(t *testing.T, rec *httptest.ResponseRecorder) (challenge, userHandle, ceremony string) {
	t.Helper()
	var body struct {
		Ceremony  string `json:"ceremony"`
		PublicKey struct {
			Challenge string `json:"challenge"`
			User      struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"publicKey"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode begin response %s: %v", rec.Body.String(), err)
	}
	return body.PublicKey.Challenge, body.PublicKey.User.ID, body.Ceremony
}

func sessionToken(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "splat_session" && c.Value != "" {
			return c.Value
		}
	}
	t.Fatalf("no session cookie in response: %v", rec.Result().Cookies())
	return ""
}

func TestPasskeyRegistrationLoginAndRecovery(t *testing.T) {
	s, a := passkeyTestServer(t)
	u, err := a.CreateUser("alice", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, u.ID)

	if rec := get(t, s, "/api/v1/passkeys/config", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Fatalf("passkey config: %d %s", rec.Code, rec.Body.String())
	}

	// Register via a real attestation.
	begin := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/register/begin", cookie, "{}")
	if begin.Code != http.StatusOK {
		t.Fatalf("register begin: %d %s", begin.Code, begin.Body.String())
	}
	challenge, handle, ceremony := parseCeremony(t, begin)
	authenticator := newSyntheticPasskey(t)
	finishBody, _ := json.Marshal(map[string]any{
		"ceremony": ceremony, "name": "MacBook", "credential": json.RawMessage(authenticator.registration(challenge)),
	})
	finish := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/register/finish", cookie, string(finishBody))
	if finish.Code != http.StatusOK {
		t.Fatalf("register finish: %d %s", finish.Code, finish.Body.String())
	}
	if n := s.Passkeys.Count(u.ID); n != 1 {
		t.Fatalf("passkey count = %d, want 1", n)
	}

	status := get(t, s, "/api/v1/passkeys/status", cookie)
	if status.Code != http.StatusOK || !strings.Contains(status.Body.String(), "MacBook") {
		t.Fatalf("status: %d %s", status.Code, status.Body.String())
	}

	// Discoverable login: no username, no cookie, no password.
	loginBegin := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/begin", "", `{}`)
	if loginBegin.Code != http.StatusOK {
		t.Fatalf("login begin: %d %s", loginBegin.Code, loginBegin.Body.String())
	}
	challenge, _, loginCeremony := parseCeremony(t, loginBegin)
	assertionBody, _ := json.Marshal(map[string]any{
		"ceremony": loginCeremony, "credential": json.RawMessage(authenticator.assertion(challenge, handle)),
	})
	loginFinish := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/finish", "", string(assertionBody))
	if loginFinish.Code != http.StatusOK {
		t.Fatalf("login finish: %d %s", loginFinish.Code, loginFinish.Body.String())
	}
	token := sessionToken(t, loginFinish)
	if id, ok := a.ValidateSession(token); !ok || id != u.ID {
		t.Fatalf("session user = %d, ok = %v, want %d", id, ok, u.ID)
	}

	// The ceremony nonce is burned: replaying the assertion cannot mint a
	// second session.
	replay := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/finish", "", string(assertionBody))
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed assertion: %d %s", replay.Code, replay.Body.String())
	}

	// Passwordless opt-in swaps in a separate set of recovery codes and
	// disables password login for the account.
	enable := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/passwordless/enable", cookie, `{"password":"password123"}`)
	if enable.Code != http.StatusOK {
		t.Fatalf("enable passwordless: %d %s", enable.Code, enable.Body.String())
	}
	var codes struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	if err := json.Unmarshal(enable.Body.Bytes(), &codes); err != nil || len(codes.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %v %s", err, enable.Body.String())
	}
	if pw := postPasskey(t, s, http.MethodPost, "/api/v1/login", "", `{"username":"alice","password":"password123"}`); pw.Code != http.StatusUnauthorized {
		t.Fatalf("password login after passwordless: %d %s", pw.Code, pw.Body.String())
	}

	// Last passkey cannot be deleted while passwordless is on.
	listBody := get(t, s, "/api/v1/passkeys/status", cookie)
	var list struct {
		Passkeys []struct {
			ID int64 `json:"id"`
		} `json:"passkeys"`
	}
	_ = json.Unmarshal(listBody.Body.Bytes(), &list)
	del := postPasskey(t, s, http.MethodDelete, fmt.Sprintf("/api/v1/passkeys/%d", list.Passkeys[0].ID), cookie, "")
	if del.Code != http.StatusBadRequest {
		t.Fatalf("delete last passkey: %d %s", del.Code, del.Body.String())
	}

	// Recovery code signs in once; the same code cannot be reused.
	recoverBody := fmt.Sprintf(`{"username":"alice","code":"%s"}`, codes.RecoveryCodes[0])
	recover := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/recovery", "", recoverBody)
	if recover.Code != http.StatusOK {
		t.Fatalf("recovery login: %d %s", recover.Code, recover.Body.String())
	}
	reuse := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/recovery", "", recoverBody)
	if reuse.Code != http.StatusUnauthorized {
		t.Fatalf("reused recovery code: %d %s", reuse.Code, reuse.Body.String())
	}

	// An admin reset restores password sign-in and clears all passkeys.
	adm, err := a.CreateUser("root", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, adm.ID)
	reset := postPasskey(t, s, http.MethodPost, fmt.Sprintf("/api/v1/users/%d/passkeys/reset", u.ID), adminCookie, "")
	if reset.Code != http.StatusOK {
		t.Fatalf("admin reset: %d %s", reset.Code, reset.Body.String())
	}
	if s.Passkeys.Count(u.ID) != 0 || s.Passkeys.Passwordless(u.ID) {
		t.Fatal("admin reset left passkeys or passwordless mode behind")
	}
	if _, ok := a.ValidateSession(token); ok {
		t.Fatal("admin reset left a pre-reset session valid")
	}
	if pw := postPasskey(t, s, http.MethodPost, "/api/v1/login", "", `{"username":"alice","password":"password123"}`); pw.Code != http.StatusOK {
		t.Fatalf("password login after admin reset: %d %s", pw.Code, pw.Body.String())
	}
}

func TestPasskeyCeremonyTokensAreTamperEvidence(t *testing.T) {
	s, a := passkeyTestServer(t)
	u, err := a.CreateUser("bob", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, u.ID)
	begin := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/register/begin", cookie, "")
	var body struct {
		Ceremony string `json:"ceremony"`
	}
	if err := json.Unmarshal(begin.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(body.Ceremony, ".")
	if len(parts) != 2 {
		t.Fatalf("unexpected token shape: %q", body.Ceremony)
	}
	raw, err := hex.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	raw[0] ^= 0xff
	tampered := parts[0] + "." + hex.EncodeToString(raw)
	finish := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/register/finish", cookie,
		fmt.Sprintf(`{"ceremony":%q,"credential":{}}`, tampered))
	if finish.Code != http.StatusBadRequest {
		t.Fatalf("tampered ceremony: %d %s", finish.Code, finish.Body.String())
	}

	// A ceremony token minted for registration cannot be spent at login.
	cross := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/finish", "",
		fmt.Sprintf(`{"ceremony":%q,"credential":{}}`, body.Ceremony))
	if cross.Code != http.StatusUnauthorized {
		t.Fatalf("cross-purpose ceremony: %d %s", cross.Code, cross.Body.String())
	}
}

func TestPasskeysDisabledEndpoints(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	u, err := a.CreateUser("carol", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	cfg := get(t, s, "/api/v1/passkeys/config", "")
	if cfg.Code != http.StatusOK || !strings.Contains(cfg.Body.String(), `"enabled":false`) {
		t.Fatalf("config: %d %s", cfg.Code, cfg.Body.String())
	}
	if rec := get(t, s, "/api/v1/passkeys/status", sessionCookie(t, a, u.ID)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("status with passkeys disabled: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postPasskey(t, s, http.MethodPost, "/api/v1/passkeys/login/begin", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("disabled login begin: %d %s", rec.Code, rec.Body.String())
	}
}
