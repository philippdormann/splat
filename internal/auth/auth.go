// Package auth implements multi-user login with instance roles, session
// cookies, and CSRF protection - enough for a private dashboard on a VPS,
// not an identity provider. Project-level access (direct membership or via
// teams) lives in internal/teams; this package owns identity.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"golang.org/x/crypto/bcrypt"
)

var ErrInvalidCredentials = errors.New("invalid username or password")

// dummyPasswordHash is a real cost-10 bcrypt hash. A lookup miss compares
// against it so an unknown username costs the same as a wrong password;
// an invalid hash would return from CompareHashAndPassword before hashing
// and leak which accounts exist through response timing.
const dummyPasswordHash = "$2a$10$3bNLFgmnJzMZsETX3BY.0u0nAW3gc2c2c5.RkfMQj0WnKCGSMXx7m"

// Instance roles: admins bypass every access check; members only see
// projects granted to them directly or through a team.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
	RoleViewer = "viewer"
)

func validRole(r string) bool { return r == RoleAdmin || r == RoleMember || r == RoleViewer }

// CanWrite reports whether the role may perform triage/write actions on
// granted projects. Viewers are read-only.
func CanWrite(role string) bool { return role == RoleAdmin || role == RoleMember }

const sessionCookieName = "splat_session"
const sessionDuration = 30 * 24 * time.Hour

type Store struct {
	db *database.DB
	// sessionSecret signs login challenges and encrypts TOTP secrets
	// at rest (see totp.go). Empty fails 2FA operations closed.
	sessionSecret string
}

func NewStore(db *database.DB, sessionSecret string) *Store {
	return &Store{db: db, sessionSecret: sessionSecret}
}

// EnsureAdmin creates the admin user from env-provided credentials if no
// users exist yet. Safe to call on every startup.
func (s *Store) EnsureAdmin(username, password string) error {
	return s.EnsureAdminWithEmail(username, password, "")
}

// EnsureAdminWithEmail is EnsureAdmin plus an optional email for the admin
// account, used by the JSON bootstrap file (SPLAT_BOOTSTRAP_FILE). When no
// users exist the admin is created with the email. When users already exist
// (an admin created from SPLAT_ADMIN_* on a previous startup, or a restart
// re-applying the same file) the email is applied to the existing account
// with the same username,
// if any; the existing password is never changed, and a bootstrap username
// that matches no account changes nothing, mirroring EnsureAdmin's
// first-admin-only rule. Email failures (e.g. the address belongs to another
// user) are returned to the caller instead of being discarded.
func (s *Store) EnsureAdminWithEmail(username, password, email string) error {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		if strings.TrimSpace(email) == "" {
			return nil
		}
		var id int64
		err := s.db.QueryRow(`SELECT id FROM users WHERE username = ?`, strings.TrimSpace(username)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.SetEmail(id, email); err != nil {
			return fmt.Errorf("apply bootstrap admin email: %w", err)
		}
		return nil
	}
	if username == "" || password == "" {
		return errors.New("no users exist and SPLAT_ADMIN_USERNAME/SPLAT_ADMIN_PASSWORD are not set")
	}
	if isBootstrapWeakPassword(password) {
		return errors.New("refusing to bootstrap admin with weak password: use a strong, unique password (16+ chars, not a placeholder like change-me)")
	}
	u, err := s.CreateUser(username, password, RoleAdmin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(email) != "" {
		// No users existed a moment ago, so the email cannot conflict; a
		// failure here is transient and the next startup retries via the
		// existing-account path above.
		if err := s.SetEmail(u.ID, email); err != nil {
			return fmt.Errorf("apply bootstrap admin email: %w", err)
		}
	}
	return nil
}

// isBootstrapWeakPassword rejects placeholders and short secrets for the
// first-boot admin. Regular user passwords keep the 8-char minimum in
// CreateUser; the initial admin is internet-exposed by definition.
func isBootstrapWeakPassword(password string) bool {
	if len([]byte(password)) < 16 {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(password)) {
	case "change-me", "changeme", "change_me", "password", "password123",
		"admin", "administrator", "splat", "letmein", "qwerty", "123456", "12345678":
		return true
	}
	return false
}

func (s *Store) Authenticate(username, password string) (int64, error) {
	var id int64
	var hash string
	err := s.db.QueryRow(`SELECT id, password_hash FROM users WHERE username = ?`, username).Scan(&id, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
		return 0, ErrInvalidCredentials
	}
	if err != nil {
		return 0, err
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return 0, ErrInvalidCredentials
	}
	return id, nil
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// hashSessionToken stores only the SHA-256 of session tokens, so a
// database backup or file read does not yield usable sessions.
func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreateSession(userID int64) (token string, expires time.Time, err error) {
	token, err = randomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expires = time.Now().Add(sessionDuration)
	_, err = s.db.Exec(`INSERT INTO sessions (token, user_id, expires_at) VALUES (?, ?, ?)`,
		hashSessionToken(token), userID, expires.UTC().Format(time.RFC3339))
	return token, expires, err
}

func (s *Store) ValidateSession(token string) (userID int64, ok bool) {
	if token == "" {
		return 0, false
	}
	var expiresAt string
	err := s.db.QueryRow(`SELECT user_id, expires_at FROM sessions WHERE token = ?`, hashSessionToken(token)).Scan(&userID, &expiresAt)
	if err != nil {
		return 0, false
	}
	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil || time.Now().After(exp) {
		return 0, false
	}
	return userID, true
}

func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token = ?`, hashSessionToken(token))
	return err
}

// DeleteSessionsForUser revokes every session of a user - used on
// password change so a stolen session does not survive a reset.
func (s *Store) DeleteSessionsForUser(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// --- user management (admin callers only; enforced in httpserver) ---

type User struct {
	ID           int64
	Username     string
	Role         string
	CreatedAt    string
	TOTPEnabled  bool
	Email        string
	SSO          bool
	LastLogin    string
	IsPrimary    bool
	PasskeyCount int
	Passwordless bool
}

// RoleOf returns the instance role for a user id ("admin"/"member").
// Unknown users report member so callers fail closed.
func (s *Store) RoleOf(userID int64) string {
	var role string
	if err := s.db.QueryRow(`SELECT role FROM users WHERE id = ?`, userID).Scan(&role); err != nil {
		return RoleMember
	}
	if !validRole(role) {
		return RoleMember
	}
	return role
}

func (s *Store) UsernameOf(userID int64) string {
	var username string
	if err := s.db.QueryRow(`SELECT username FROM users WHERE id = ?`, userID).Scan(&username); err != nil {
		return ""
	}
	return username
}

// EmailOf returns the user's address for security notices. Unset email and
// unknown users both read as empty, and callers skip the send.
func (s *Store) EmailOf(userID int64) string {
	var email sql.NullString
	if err := s.db.QueryRow(`SELECT email FROM users WHERE id = ?`, userID).Scan(&email); err != nil {
		return ""
	}
	return email.String
}

// Clock24h returns the user's explicit clock-format preference. nil means
// unset: the viewer's language/locale decides 12h vs 24h. Missing users and
// query errors fail closed to the locale default, like the other accessors.
func (s *Store) Clock24h(userID int64) *bool {
	if s.db.IsPostgres() {
		var v sql.NullBool
		if err := s.db.QueryRow(`SELECT clock_24h FROM users WHERE id = ?`, userID).Scan(&v); err != nil || !v.Valid {
			return nil
		}
		return &v.Bool
	}
	// SQLite stores BOOLEAN as INTEGER.
	var v sql.NullInt64
	if err := s.db.QueryRow(`SELECT clock_24h FROM users WHERE id = ?`, userID).Scan(&v); err != nil || !v.Valid {
		return nil
	}
	b := v.Int64 != 0
	return &b
}

// SetClock24h pins the user's clock format; nil clears it back to the
// language default. SQLite needs 0/1 rather than a raw bool for an INTEGER
// column, while pgx wants a real bool for a BOOLEAN column.
func (s *Store) SetClock24h(userID int64, value *bool) error {
	var v any
	if value != nil {
		if s.db.IsPostgres() {
			v = *value
		} else if *value {
			v = 1
		} else {
			v = 0
		}
	}
	_, err := s.db.Exec(`UPDATE users SET clock_24h = ? WHERE id = ?`, v, userID)
	return err
}

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT id, username, role, created_at, email, last_login, (sso_subject IS NOT NULL),
		EXISTS(SELECT 1 FROM user_totp WHERE user_id = users.id AND enabled) AS totp_enabled,
		(SELECT COUNT(*) FROM passkeys WHERE user_id = users.id) AS passkey_count,
		password_disabled
		FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// First user is the primary admin: cannot be demoted or deleted.
	var primaryID int64
	_ = s.db.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&primaryID)
	out := []User{}
	for rows.Next() {
		var u User
		var email, lastLogin sql.NullString
		if s.db.IsPostgres() {
			var sso, totp, passwordless bool
			if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt, &email, &lastLogin, &sso, &totp, &u.PasskeyCount, &passwordless); err != nil {
				return nil, err
			}
			u.SSO, u.TOTPEnabled, u.Passwordless = sso, totp, passwordless
		} else {
			var sso, enabled, passwordless int
			if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt, &email, &lastLogin, &sso, &enabled, &u.PasskeyCount, &passwordless); err != nil {
				return nil, err
			}
			u.SSO, u.TOTPEnabled, u.Passwordless = sso != 0, enabled != 0, passwordless != 0
		}
		u.Email = email.String
		u.LastLogin = lastLogin.String
		u.IsPrimary = primaryID != 0 && u.ID == primaryID
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateUser(username, password, role string) (User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return User{}, errors.New("username is required")
	}
	if len(password) < 8 {
		return User{}, errors.New("password must be at least 8 characters")
	}
	if !validRole(role) {
		return User{}, errors.New("role must be admin, member or viewer")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	if s.db.IsPostgres() {
		var u User
		err := s.db.QueryRow(
			`INSERT INTO users (username, password_hash, role) VALUES (?, ?, ?) RETURNING id, username, role, created_at`,
			username, string(hash), role).Scan(&u.ID, &u.Username, &u.Role, &u.CreatedAt)
		if err != nil {
			return User{}, userCreateErr(err)
		}
		return u, nil
	}
	res, err := s.db.Exec(`INSERT INTO users (username, password_hash, role) VALUES (?, ?, ?)`,
		username, string(hash), role)
	if err != nil {
		return User{}, userCreateErr(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	return User{ID: id, Username: username, Role: role}, nil
}

func userCreateErr(err error) error {
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique") {
		return errors.New("username already taken")
	}
	return err
}

func (s *Store) DeleteUser(id int64) error {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return errors.New("cannot delete the last user")
	}
	// Primary account can never be deleted.
	var primaryID int64
	if err := s.db.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&primaryID); err == nil && primaryID == id {
		return errors.New("the primary admin cannot be deleted")
	}
	// Never delete the last remaining admin.
	var role string
	_ = s.db.QueryRow(`SELECT role FROM users WHERE id = ?`, id).Scan(&role)
	if role == RoleAdmin {
		var admins int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&admins); err == nil && admins <= 1 {
			return errors.New("cannot delete the last admin")
		}
	}
	_, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, id)
	return err
}

func (s *Store) AdminCount() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&n)
	return n
}

func (s *Store) PrimaryUserID() int64 {
	var id int64
	_ = s.db.QueryRow(`SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&id)
	return id
}

// TouchLastLogin stamps the login time for the team roster.
func (s *Store) TouchLastLogin(id int64) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(`UPDATE users SET last_login = ? WHERE id = ?`, now, id)
	return err
}

func (s *Store) SetRole(id int64, role string) error {
	if !validRole(role) {
		return errors.New("role must be admin, member or viewer")
	}
	// Primary account must stay admin.
	if role != RoleAdmin && id == s.PrimaryUserID() {
		return errors.New("the primary admin's role cannot be changed")
	}
	// Never demote the last remaining admin.
	if role != RoleAdmin {
		var current string
		if err := s.db.QueryRow(`SELECT role FROM users WHERE id = ?`, id).Scan(&current); err != nil {
			return err
		}
		if current == RoleAdmin && s.AdminCount() <= 1 {
			return errors.New("cannot demote the last admin")
		}
	}
	_, err := s.db.Exec(`UPDATE users SET role = ? WHERE id = ?`, role, id)
	return err
}

func (s *Store) SetPassword(id int64, password string) error {
	if len(password) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if _, err = s.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, string(hash), id); err != nil {
		return err
	}
	// A password reset must evict attacker sessions.
	return s.DeleteSessionsForUser(id)
}

func SetSessionCookie(w http.ResponseWriter, token string, expires time.Time, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func ClearSessionCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
}

func SessionTokenFromRequest(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// CSRF: a double-submit token stored in a non-HttpOnly cookie and echoed
// back in a hidden form field / HTMX header on state-changing requests.
const csrfCookieName = "splat_csrf"

func EnsureCSRFCookie(w http.ResponseWriter, r *http.Request, secure bool) string {
	if c, err := r.Cookie(csrfCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	token, err := randomToken()
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name:  csrfCookieName,
		Value: token,
		Path:  "/",
		// The token reaches forms via server-rendered hidden inputs, never
		// via JS reading document.cookie, so HttpOnly costs nothing here
		// and denies an XSS payload one more way to read application state.
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
	})
	return token
}

func ValidCSRF(r *http.Request, submitted string) bool {
	c, err := r.Cookie(csrfCookieName)
	if err != nil || c.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(submitted)) == 1
}
