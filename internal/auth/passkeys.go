// Passkeys (WebAuthn discoverable credentials). The library owns all
// ceremony cryptography; this file owns the durable state: a stable per-user
// handle, the credential records (JSON, so every flag the verifier needs is
// restored), single-use ceremony nonces, and recovery codes for accounts
// that opt into passwordless sign-in.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/philippdormann/splat/internal/database"
)

const (
	ceremonyRegister = "register"
	ceremonyLogin    = "login"
)

// Passkey is the safe, public view of a credential row. Raw key material
// never leaves the store.
type Passkey struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	CredentialID string `json:"credentialId"`
	CreatedAt    string `json:"createdAt"`
	LastUsedAt   string `json:"lastUsedAt"`
}

// PasskeyStore is nil-disabled: callers check Enabled before exposing the
// endpoints. Credentials are scoped to one Relying Party ID; changing it
// makes old credentials unusable but never corrupts user accounts.
type PasskeyStore struct {
	db   *database.DB
	key  []byte
	wa   *webauthn.WebAuthn
	rpID string
}

func NewPasskeyStore(db *database.DB, secret, rpID string, origins []string) (*PasskeyStore, error) {
	if db == nil {
		return nil, errors.New("passkeys require a database")
	}
	if secret == "" {
		return nil, errors.New("passkeys require a server secret")
	}
	if rpID == "" || len(origins) == 0 {
		return nil, errors.New("passkeys require a Relying Party ID and at least one origin")
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          rpID,
		RPDisplayName: "Splat",
		RPOrigins:     origins,
		// We do not consume authenticator attestation: passkeys are a
		// possession factor, and requesting attestation would leak device
		// identity for no security gain here.
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("configure passkeys: %w", err)
	}
	sum := sha256.Sum256([]byte(secret))
	return &PasskeyStore{db: db, key: sum[:], wa: wa, rpID: rpID}, nil
}

func (s *PasskeyStore) Enabled() bool { return s != nil }

func (s *PasskeyStore) RPID() string {
	if !s.Enabled() {
		return ""
	}
	return s.rpID
}

// --- ceremony tokens ---------------------------------------------------
//
// SessionData is kept in a signed, opaque token and its nonce is burned in
// the database, so a client cannot swap the challenge or replay an
// assertion. Domain separation from TOTP login challenges avoids cross-use.

type ceremonyToken struct {
	Purpose string               `json:"p"`
	UserID  int64                `json:"u"`
	Nonce   string               `json:"n"`
	Session webauthn.SessionData `json:"s"`
	Expires int64                `json:"e"`
}

func (s *PasskeyStore) sealCeremony(session webauthn.SessionData, purpose string, userID int64) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	// The library only sets SessionData.Expires when server-side timeout
	// enforcement is on. Give every ceremony our own short TTL regardless.
	expiresAt := session.Expires
	if expiresAt.IsZero() {
		expiresAt = time.Now().Add(challengeTTL)
	}
	payload := ceremonyToken{
		Purpose: purpose,
		UserID:  userID,
		Nonce:   base64.RawURLEncoding.EncodeToString(nonce),
		Session: session,
		Expires: expiresAt.Unix(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256(nonce)
	expires := expiresAt.UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`INSERT INTO passkey_ceremonies (nonce_hash, purpose, user_id, expires_at) VALUES (?, ?, ?, ?)`,
		hex.EncodeToString(sum[:]), purpose, userID, expires); err != nil {
		return "", err
	}
	// Opportunistic cleanup keeps the table bounded without a cron.
	_, _ = s.db.Exec(`DELETE FROM passkey_ceremonies WHERE expires_at < ?`, time.Now().UTC().Format(time.RFC3339))
	return encoded + "." + s.sign("passkey-ceremony|"+encoded), nil
}

func (s *PasskeyStore) sign(data string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *PasskeyStore) openCeremony(token, purpose string) (webauthn.SessionData, int64, error) {
	var empty webauthn.SessionData
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return empty, 0, errors.New("invalid passkey ceremony")
	}
	want, err := hex.DecodeString(s.sign("passkey-ceremony|" + parts[0]))
	if err != nil {
		return empty, 0, errors.New("invalid passkey ceremony")
	}
	got, err := hex.DecodeString(parts[1])
	if err != nil || subtle.ConstantTimeCompare(got, want) != 1 {
		return empty, 0, errors.New("invalid passkey ceremony")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return empty, 0, errors.New("invalid passkey ceremony")
	}
	var payload ceremonyToken
	if json.Unmarshal(raw, &payload) != nil || payload.Purpose != purpose || payload.Expires < time.Now().Unix() {
		return empty, 0, errors.New("passkey ceremony expired")
	}
	nonce, err := base64.RawURLEncoding.DecodeString(payload.Nonce)
	if err != nil || len(nonce) != 16 {
		return empty, 0, errors.New("invalid passkey ceremony")
	}
	sum := sha256.Sum256(nonce)
	res, err := s.db.Exec(`DELETE FROM passkey_ceremonies WHERE nonce_hash = ? AND purpose = ?`,
		hex.EncodeToString(sum[:]), purpose)
	if err != nil {
		return empty, 0, err
	}
	burned, err := res.RowsAffected()
	if err != nil || burned != 1 {
		return empty, 0, errors.New("passkey ceremony already used")
	}
	return payload.Session, payload.UserID, nil
}

// --- WebAuthn user -----------------------------------------------------

type webauthnUser struct {
	id          int64
	handle      []byte
	name        string
	credentials []webauthn.Credential
}

func (u webauthnUser) WebAuthnID() []byte                         { return u.handle }
func (u webauthnUser) WebAuthnName() string                       { return u.name }
func (u webauthnUser) WebAuthnDisplayName() string                { return u.name }
func (u webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

// userHandle returns the stable random handle for a user, creating one on
// first passkey registration. The handle is never derived from the username
// so it reveals nothing and survives renames.
func (s *PasskeyStore) userHandle(userID int64) ([]byte, error) {
	var encoded string
	err := s.db.QueryRow(`SELECT handle FROM passkey_users WHERE user_id = ?`, userID).Scan(&encoded)
	if err == nil {
		return base64.RawURLEncoding.DecodeString(encoded)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	encoded = base64.RawURLEncoding.EncodeToString(raw)
	_, err = s.db.Exec(`INSERT INTO passkey_users (user_id, rp_id, handle) VALUES (?, ?, ?)`, userID, s.rpID, encoded)
	if err != nil {
		// Another concurrent ceremony may have won the insert; read back.
		if err := s.db.QueryRow(`SELECT handle FROM passkey_users WHERE user_id = ?`, userID).Scan(&encoded); err == nil {
			return base64.RawURLEncoding.DecodeString(encoded)
		}
		return nil, err
	}
	return raw, nil
}

func (s *PasskeyStore) webauthnUser(userID int64) (webauthnUser, error) {
	handle, err := s.userHandle(userID)
	if err != nil {
		return webauthnUser{}, err
	}
	name := s.userName(userID)
	rows, err := s.db.Query(`SELECT credential FROM passkeys WHERE user_id = ? AND rp_id = ?`, userID, s.rpID)
	if err != nil {
		return webauthnUser{}, err
	}
	defer rows.Close()
	creds := make([]webauthn.Credential, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return webauthnUser{}, err
		}
		var cred webauthn.Credential
		if json.Unmarshal([]byte(raw), &cred) == nil {
			creds = append(creds, cred)
		}
	}
	if err := rows.Err(); err != nil {
		return webauthnUser{}, err
	}
	return webauthnUser{id: userID, handle: handle, name: name, credentials: creds}, nil
}

// userName is kept local so a passkey store can be built with a bare DB
// (tests do this) without changing the Store API.
func (s *PasskeyStore) userName(userID int64) string {
	var name string
	if err := s.db.QueryRow(`SELECT username FROM users WHERE id = ?`, userID).Scan(&name); err != nil {
		return strconv.FormatInt(userID, 10)
	}
	return name
}

// --- registration ------------------------------------------------------

func (s *PasskeyStore) BeginRegistration(userID int64) (*protocol.CredentialCreation, string, error) {
	if !s.Enabled() {
		return nil, "", errors.New("passkeys are not available")
	}
	u, err := s.webauthnUser(userID)
	if err != nil {
		return nil, "", err
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(u.credentials))
	for _, cred := range u.credentials {
		exclude = append(exclude, protocol.CredentialDescriptor{
			Type:         protocol.PublicKeyCredentialType,
			CredentialID: protocol.URLEncodedBase64(cred.ID),
		})
	}
	creation, session, err := s.wa.BeginRegistration(u, webauthn.WithExclusions(exclude))
	if err != nil {
		return nil, "", err
	}
	token, err := s.sealCeremony(*session, ceremonyRegister, userID)
	return creation, token, err
}

func (s *PasskeyStore) FinishRegistration(userID int64, token, name string, response []byte) (Passkey, error) {
	if !s.Enabled() {
		return Passkey{}, errors.New("passkeys are not available")
	}
	session, owner, err := s.openCeremony(token, ceremonyRegister)
	if err != nil {
		return Passkey{}, err
	}
	if owner != userID {
		return Passkey{}, errors.New("passkey ceremony belongs to another user")
	}
	u, err := s.webauthnUser(userID)
	if err != nil {
		return Passkey{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return Passkey{}, err
	}
	cred, err := s.wa.CreateCredential(u, session, parsed)
	if err != nil {
		return Passkey{}, err
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return Passkey{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	id := base64.RawURLEncoding.EncodeToString(cred.ID)
	if s.db.IsPostgres() {
		var rowID int64
		err = s.db.QueryRow(`INSERT INTO passkeys (user_id, rp_id, credential_id, credential, name)
			VALUES (?, ?, ?, ?, ?) RETURNING id`, userID, s.rpID, id, string(raw), name).Scan(&rowID)
		if err != nil {
			return Passkey{}, passkeyCreateErr(err)
		}
		return Passkey{ID: rowID, Name: name, CredentialID: id}, nil
	}
	res, err := s.db.Exec(`INSERT INTO passkeys (user_id, rp_id, credential_id, credential, name) VALUES (?, ?, ?, ?, ?)`,
		userID, s.rpID, id, string(raw), name)
	if err != nil {
		return Passkey{}, passkeyCreateErr(err)
	}
	rowID, err := res.LastInsertId()
	if err != nil {
		return Passkey{}, err
	}
	return Passkey{ID: rowID, Name: name, CredentialID: id}, nil
}

func passkeyCreateErr(err error) error {
	if strings.Contains(strings.ToLower(err.Error()), "unique") {
		return errors.New("this passkey is already registered")
	}
	return err
}

// --- login -------------------------------------------------------------

func (s *PasskeyStore) BeginLogin(conditional bool) (*protocol.CredentialAssertion, string, error) {
	if !s.Enabled() {
		return nil, "", errors.New("passkeys are not available")
	}
	mediation := protocol.MediationDefault
	if conditional {
		mediation = protocol.MediationConditional
	}
	assertion, session, err := s.wa.BeginDiscoverableMediatedLogin(mediation,
		webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, "", err
	}
	token, err := s.sealCeremony(*session, ceremonyLogin, 0)
	return assertion, token, err
}

// discoverableUser resolves a credential ID and checks the user handle
// embedded by the authenticator, so a credential can never be used to sign
// in as a different account.
func (s *PasskeyStore) discoverableUser(rawID, userHandle []byte) (webauthn.User, error) {
	id := base64.RawURLEncoding.EncodeToString(rawID)
	var userID int64
	if err := s.db.QueryRow(`SELECT user_id FROM passkeys WHERE credential_id = ? AND rp_id = ?`, id, s.rpID).Scan(&userID); err != nil {
		return nil, err
	}
	var encoded string
	if err := s.db.QueryRow(`SELECT handle FROM passkey_users WHERE user_id = ?`, userID).Scan(&encoded); err != nil {
		return nil, err
	}
	handle, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || subtle.ConstantTimeCompare(handle, userHandle) != 1 {
		return nil, errors.New("passkey user handle mismatch")
	}
	u, err := s.webauthnUser(userID)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// FinishLogin validates an assertion and returns the authenticated user and
// the credential ID (for audit details). The updated credential record is
// written back on every success, as required by the WebAuthn spec.
func (s *PasskeyStore) FinishLogin(token string, response []byte) (int64, string, error) {
	if !s.Enabled() {
		return 0, "", errors.New("passkeys are not available")
	}
	session, _, err := s.openCeremony(token, ceremonyLogin)
	if err != nil {
		return 0, "", err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return 0, "", err
	}
	u, cred, err := s.wa.ValidatePasskeyLogin(s.discoverableUser, session, parsed)
	if err != nil {
		return 0, "", err
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return 0, "", err
	}
	id := base64.RawURLEncoding.EncodeToString(cred.ID)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE passkeys SET credential = ?, last_used_at = ? WHERE credential_id = ? AND rp_id = ?`,
		string(raw), now, id, s.rpID); err != nil {
		return 0, "", err
	}
	return u.(webauthnUser).id, id, nil
}

// --- management --------------------------------------------------------

func (s *PasskeyStore) List(userID int64) ([]Passkey, error) {
	if !s.Enabled() {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id, name, credential_id, created_at, COALESCE(last_used_at, '') FROM passkeys WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		var p Passkey
		if err := rows.Scan(&p.ID, &p.Name, &p.CredentialID, &p.CreatedAt, &p.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PasskeyStore) Count(userID int64) int {
	if !s.Enabled() {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM passkeys WHERE user_id = ?`, userID).Scan(&n)
	return n
}

func (s *PasskeyStore) Delete(userID, passkeyID int64) error {
	if !s.Enabled() {
		return errors.New("passkeys are not available")
	}
	if s.Passwordless(userID) && s.Count(userID) <= 1 {
		return errors.New("disable passwordless sign-in before removing your last passkey")
	}
	res, err := s.db.Exec(`DELETE FROM passkeys WHERE id = ? AND user_id = ?`, passkeyID, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return errors.New("passkey not found")
	}
	return nil
}

// Rename updates the display name of a passkey owned by userID.
func (s *PasskeyStore) Rename(userID, passkeyID int64, name string) error {
	if !s.Enabled() {
		return errors.New("passkeys are not available")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("name is required")
	}
	res, err := s.db.Exec(`UPDATE passkeys SET name = ? WHERE id = ? AND user_id = ?`, name, passkeyID, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return errors.New("passkey not found")
	}
	return nil
}

// ResetAll removes every passkey, handle and recovery code for a user and
// restores password login. Used by admins to recover a locked-out account.
func (s *PasskeyStore) ResetAll(userID int64) error {
	if !s.Enabled() {
		return errors.New("passkeys are not available")
	}
	for _, query := range []string{
		`DELETE FROM passkeys WHERE user_id = ?`,
		`DELETE FROM passkey_recovery_codes WHERE user_id = ?`,
		`DELETE FROM passkey_users WHERE user_id = ?`,
	} {
		if _, err := s.db.Exec(query, userID); err != nil {
			return err
		}
	}
	return s.SetPasswordless(userID, false)
}

// --- passwordless accounts & recovery codes ----------------------------

func (s *PasskeyStore) Passwordless(userID int64) bool {
	if !s.Enabled() {
		return false
	}
	if s.db.IsPostgres() {
		var v bool
		if err := s.db.QueryRow(`SELECT password_disabled FROM users WHERE id = ?`, userID).Scan(&v); err != nil {
			return false
		}
		return v
	}
	var v int
	if err := s.db.QueryRow(`SELECT password_disabled FROM users WHERE id = ?`, userID).Scan(&v); err != nil {
		return false
	}
	return v != 0
}

func (s *PasskeyStore) SetPasswordless(userID int64, value bool) error {
	if !s.Enabled() {
		return errors.New("passkeys are not available")
	}
	var v any
	if s.db.IsPostgres() {
		v = value
	} else if value {
		v = 1
	} else {
		v = 0
	}
	_, err := s.db.Exec(`UPDATE users SET password_disabled = ? WHERE id = ?`, v, userID)
	return err
}

// EnablePasswordless requires at least one passkey and replaces the
// password-only recovery codes with a fresh passkey-specific set.
func (s *PasskeyStore) EnablePasswordless(userID int64) ([]string, error) {
	if !s.Enabled() {
		return nil, errors.New("passkeys are not available")
	}
	if s.Count(userID) < 1 {
		return nil, errors.New("add a passkey before disabling password sign-in")
	}
	codes, err := s.mintPasskeyRecoveryCodes(userID)
	if err != nil {
		return nil, err
	}
	if err := s.SetPasswordless(userID, true); err != nil {
		return nil, err
	}
	return codes, nil
}

func (s *PasskeyStore) DisablePasswordless(userID int64) error {
	if !s.Enabled() {
		return errors.New("passkeys are not available")
	}
	if err := s.SetPasswordless(userID, false); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM passkey_recovery_codes WHERE user_id = ?`, userID)
	return err
}

func (s *PasskeyStore) mintPasskeyRecoveryCodes(userID int64) ([]string, error) {
	codes := make([]string, 0, recoveryCodeCount)
	hashes := make([]string, 0, recoveryCodeCount)
	for range recoveryCodeCount {
		c, err := newRecoveryCode()
		if err != nil {
			return nil, err
		}
		codes = append(codes, c)
		hashes = append(hashes, recoveryHash(c))
	}
	if _, err := s.db.Exec(`DELETE FROM passkey_recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	for _, h := range hashes {
		if _, err := s.db.Exec(`INSERT INTO passkey_recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, h); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

func (s *PasskeyStore) RegeneratePasskeyRecoveryCodes(userID int64) ([]string, error) {
	if !s.Enabled() {
		return nil, errors.New("passkeys are not available")
	}
	if !s.Passwordless(userID) {
		return nil, errors.New("passwordless sign-in is not enabled")
	}
	return s.mintPasskeyRecoveryCodes(userID)
}

func (s *PasskeyStore) PasskeyRecoveryCodesRemaining(userID int64) int {
	if !s.Enabled() {
		return 0
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM passkey_recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID).Scan(&n)
	return n
}

// UsePasskeyRecoveryCode burns a single-use code for a passwordless account.
func (s *PasskeyStore) UsePasskeyRecoveryCode(userID int64, code string) bool {
	if !s.Enabled() || !s.Passwordless(userID) {
		return false
	}
	want := recoveryHash(code)
	rows, err := s.db.Query(`SELECT code_hash FROM passkey_recovery_codes WHERE user_id = ? AND used_at IS NULL`, userID)
	if err != nil {
		return false
	}
	defer rows.Close()
	match := ""
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(h), []byte(want)) == 1 {
			match = h
		}
	}
	if match == "" {
		return false
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.Exec(`UPDATE passkey_recovery_codes SET used_at = ? WHERE user_id = ? AND code_hash = ? AND used_at IS NULL`, now, userID, match)
	return err == nil
}
