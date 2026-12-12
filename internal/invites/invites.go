// Package invites implements token invitations for team onboarding.
//
// Flow (mirrors rustrak v1): an admin creates a pending invite with an
// email + username + role; the frontend builds /invite/<token> and copies
// it to the clipboard (manual share, plus optional SMTP email). The
// invitee opens the link and sets a password, which creates the user with
// the invite's email/role and marks the invite accepted. 48h TTL,
// single-use, fail-closed on unknown status.
package invites

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/strutil"
)

const TTL = 48 * time.Hour

type Invitation struct {
	Token      string `json:"token"`
	Email      string `json:"email"`
	Username   string `json:"username"`
	Role       string `json:"role"`
	Status     string `json:"status"`
	ExpiresAt  string `json:"expiresAt"`
	CreatedAt  string `json:"createdAt"`
	AcceptedAt string `json:"acceptedAt,omitempty"`
	InvitedBy  int64  `json:"invitedBy,omitempty"`
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

func normalizeUsername(username string) string {
	return strings.TrimSpace(username)
}

func generateToken() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// TokenHash is the stored form of an invite token: only its SHA256 hex
// touches the database, so a database leak does not hand out redeemable
// links. The plaintext is shown to the inviter exactly once at creation.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// isTokenHash reports whether s looks like a stored SHA256 hex digest.
// Generated plaintext tokens are 40 hex chars, so a 64-char hex presented
// token can only be a stored hash being replayed, never a legacy token.
func isTokenHash(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validRole(role string) bool { return role == "admin" || role == "member" || role == "viewer" }

func isValidEmail(email string) bool {
	email = strings.TrimSpace(email)
	at := strings.Index(email, "@")
	return at > 0 && strings.Contains(email[at:], ".")
}

// IsAcceptable reports whether an invite can still be redeemed.
func IsAcceptable(status, expiresAt string, now time.Time) bool {
	if status != "pending" {
		return false
	}
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		if exp, err = time.Parse(time.RFC3339, expiresAt); err != nil {
			return false
		}
	}
	return exp.After(now)
}

func (s *Store) Create(email, username, role string, invitedBy int64) (Invitation, error) {
	email = strutil.NormalizeEmail(email)
	username = normalizeUsername(username)
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "member"
	}
	if !validRole(role) {
		return Invitation{}, errors.New("role must be admin or member")
	}
	if !isValidEmail(email) {
		return Invitation{}, errors.New("invalid email format")
	}
	if username == "" {
		return Invitation{}, errors.New("username is required")
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = ?`, username).Scan(&n); err == nil && n > 0 {
		return Invitation{}, errors.New("username already taken")
	}
	var em string
	if err := s.db.QueryRow(`SELECT email FROM users WHERE email = ?`, email).Scan(&em); err == nil && em != "" {
		return Invitation{}, errors.New("a user with that email already exists")
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, err
	}
	var existing string
	if err := s.db.QueryRow(`SELECT token FROM invitations WHERE email = ? AND status = 'pending'`, email).Scan(&existing); err == nil {
		return Invitation{}, errors.New("a pending invitation for that email already exists")
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, err
	}
	if err := s.db.QueryRow(`SELECT token FROM invitations WHERE username = ? AND status = 'pending'`, username).Scan(&existing); err == nil {
		return Invitation{}, errors.New("a pending invitation for that username already exists")
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Invitation{}, err
	}
	token, err := generateToken()
	if err != nil {
		return Invitation{}, err
	}
	expiresAt := time.Now().Add(TTL).UTC().Format(time.RFC3339Nano)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var createdAt string
	storedToken := TokenHash(token)
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`INSERT INTO invitations (token, email, username, role, status, expires_at, invited_by, created_at)
			VALUES (?, ?, ?, ?, 'pending', ?, ?, ?) RETURNING created_at`,
			storedToken, email, username, role, expiresAt, invitedBy, now).Scan(&createdAt)
	} else {
		_, err = s.db.Exec(`INSERT INTO invitations (token, email, username, role, status, expires_at, invited_by, created_at)
			VALUES (?, ?, ?, ?, 'pending', ?, ?, ?)`,
			storedToken, email, username, role, expiresAt, invitedBy, now)
		createdAt = now
	}
	if err != nil {
		return Invitation{}, err
	}
	return Invitation{Token: token, Email: email, Username: username, Role: role, Status: "pending", ExpiresAt: expiresAt, CreatedAt: createdAt, InvitedBy: invitedBy}, nil
}

func scanInvitation(row interface {
	Scan(dest ...any) error
}) (Invitation, error) {
	var inv Invitation
	var invitedBy sql.NullInt64
	var acceptedAt sql.NullString
	if err := row.Scan(&inv.Token, &inv.Email, &inv.Username, &inv.Role, &inv.Status, &inv.ExpiresAt, &invitedBy, &inv.CreatedAt, &acceptedAt); err != nil {
		return Invitation{}, err
	}
	if invitedBy.Valid {
		inv.InvitedBy = invitedBy.Int64
	}
	if acceptedAt.Valid {
		inv.AcceptedAt = acceptedAt.String
	}
	return inv, nil
}

const invitationCols = `token, email, username, role, status, expires_at, invited_by, created_at, accepted_at`

// Get looks an invite up by its presented token. New rows store only the
// token hash, so lookup hashes first; rows created before hashing stored
// the plaintext and are still found by direct equality (they expire
// within the 48h TTL). A stored hash presented as a token does not match:
// the guarded fallback only applies to values that cannot be a digest.
func (s *Store) Get(token string) (Invitation, error) {
	inv, err := scanInvitation(s.db.QueryRow(`SELECT `+invitationCols+` FROM invitations WHERE token = ?`, TokenHash(token)))
	if err == nil {
		return inv, nil
	}
	if !errors.Is(err, sql.ErrNoRows) || isTokenHash(token) {
		return Invitation{}, err
	}
	return scanInvitation(s.db.QueryRow(`SELECT `+invitationCols+` FROM invitations WHERE token = ?`, token))
}

func (s *Store) List() ([]Invitation, error) {
	rows, err := s.db.Query(`SELECT token, email, username, role, status, expires_at, invited_by, created_at, accepted_at FROM invitations ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invitation{}
	for rows.Next() {
		var inv Invitation
		var invitedBy sql.NullInt64
		var acceptedAt sql.NullString
		if err := rows.Scan(&inv.Token, &inv.Email, &inv.Username, &inv.Role, &inv.Status, &inv.ExpiresAt, &invitedBy, &inv.CreatedAt, &acceptedAt); err != nil {
			return nil, err
		}
		if invitedBy.Valid {
			inv.InvitedBy = invitedBy.Int64
		}
		if acceptedAt.Valid {
			inv.AcceptedAt = acceptedAt.String
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) Revoke(token string) error {
	// Accept the presented plaintext token (matched by hash), a legacy
	// plaintext row, or the stored value itself as shown in listings.
	for _, stored := range []string{TokenHash(token), token} {
		res, err := s.db.Exec(`UPDATE invitations SET status = 'revoked' WHERE token = ? AND status = 'pending'`, stored)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	}
	return sql.ErrNoRows
}
