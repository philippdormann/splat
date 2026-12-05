// Package mcp persists browser-approved assistant connections and the
// instance-wide MCP switch. Like API keys, only a SHA256 hash of each
// bearer token is stored: the secret is shown to the user exactly once.
package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

// ScopeRead allows read-only tools, ScopeWrite adds mutating ones.
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

const tokenPrefix = "mcp_"

// Connection is the row shown on the Assistants page. Token is populated
// only by Create, so listings never expose a secret.
type Connection struct {
	ID         int64     `json:"id"`
	UserID     int64     `json:"-"`
	Name       string    `json:"name"`
	Prefix     string    `json:"prefix"`
	Scopes     []string  `json:"scopes"`
	ProjectIDs []int64   `json:"projectIds"`
	// ProjectID mirrors ProjectIDs for clients that expect the single-project
	// shape used by API keys (null when unrestricted or multi-project).
	ProjectID *int64    `json:"projectId"`
	CreatedAt  string   `json:"createdAt"`
	LastUsedAt string   `json:"lastUsedAt"`
	Token      string   `json:"token,omitempty"`
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func cleanScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{ScopeRead}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if s != ScopeRead && s != ScopeWrite {
			return nil, fmt.Errorf("unknown scope %q (want read, write)", s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// Create mints a token for a signed-in user. The plaintext lives only in
// the returned Connection; callers must display it before discarding it.
// projectIDs nil/empty means "all projects the user may access".
func (s *Store) Create(userID int64, name string, scopes []string, projectIDs []int64) (Connection, error) {
	clean, err := cleanScopes(scopes)
	if err != nil {
		return Connection{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return Connection{}, errors.New("name is required")
	}
	projectIDs = normalizeProjectIDs(projectIDs)
	var projectArg any
	if len(projectIDs) > 0 {
		b, _ := json.Marshal(projectIDs)
		projectArg = string(b)
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return Connection{}, err
	}
	secret := tokenPrefix + hex.EncodeToString(buf)
	var id int64
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`
			INSERT INTO mcp_connections (user_id, name, token_hash, token_prefix, scopes, project_ids)
			VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
			userID, name, hashSecret(secret), secret[:12], encodeScopes(clean), projectArg).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.Exec(`
			INSERT INTO mcp_connections (user_id, name, token_hash, token_prefix, scopes, project_ids)
			VALUES (?, ?, ?, ?, ?, ?)`,
			userID, name, hashSecret(secret), secret[:12], encodeScopes(clean), projectArg)
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return Connection{}, err
	}
	c, err := s.get(id)
	c.Token = secret
	c.ProjectIDs = projectIDs
	c = withProjectID(c)
	return c, err
}

func normalizeProjectIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	seen := map[int64]bool{}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodeScopes(scopes []string) string {
	b, _ := json.Marshal(scopes)
	return string(b)
}

const connectionCols = `id, user_id, name, token_prefix, scopes, project_ids, created_at, last_used_at`

func parseProjectIDs(raw sql.NullString) []int64 {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" {
		return nil
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw.String), &ids); err != nil {
		return nil
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}

func withProjectID(c Connection) Connection {
	if len(c.ProjectIDs) == 1 {
		id := c.ProjectIDs[0]
		c.ProjectID = &id
	}
	return c
}

func scanConnection(row interface{ Scan(...any) error }) (Connection, error) {
	var c Connection
	var scopes string
	var projectIDs sql.NullString
	var lastUsed sql.NullString
	if err := row.Scan(&c.ID, &c.UserID, &c.Name, &c.Prefix, &scopes, &projectIDs, &c.CreatedAt, &lastUsed); err != nil {
		return c, err
	}
	c.LastUsedAt = lastUsed.String
	_ = json.Unmarshal([]byte(scopes), &c.Scopes)
	c.ProjectIDs = parseProjectIDs(projectIDs)
	c = withProjectID(c)
	return c, nil
}

func (s *Store) get(id int64) (Connection, error) {
	return scanConnection(s.db.QueryRow(`SELECT `+connectionCols+` FROM mcp_connections WHERE id = ?`, id))
}

// List returns the connections approved by one user, oldest first.
func (s *Store) List(userID int64) ([]Connection, error) {
	rows, err := s.db.Query(`SELECT `+connectionCols+` FROM mcp_connections WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Validate resolves a presented token to its approving user and scopes.
// The hash comparison is constant-time, matching apikeys.Store.Validate.
func (s *Store) Validate(secret string) (Connection, error) {
	if secret == "" {
		return Connection{}, errors.New("empty token")
	}
	want := hashSecret(secret)
	rows, err := s.db.Query(`SELECT ` + connectionCols + `, token_hash FROM mcp_connections`)
	if err != nil {
		return Connection{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c Connection
		var scopes, gotHash string
		var projectIDs sql.NullString
		var lastUsed sql.NullString
		if err := rows.Scan(&c.ID, &c.UserID, &c.Name, &c.Prefix, &scopes, &projectIDs, &c.CreatedAt, &lastUsed, &gotHash); err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(gotHash), []byte(want)) != 1 {
			continue
		}
		c.LastUsedAt = lastUsed.String
		_ = json.Unmarshal([]byte(scopes), &c.Scopes)
		c.ProjectIDs = parseProjectIDs(projectIDs)
		c = withProjectID(c)
		return c, rows.Err()
	}
	return Connection{}, errors.New("invalid token")
}

// Delete revokes a connection. The user_id guard prevents one user from
// disconnecting another user's assistant by guessing an id.
func (s *Store) Delete(id, userID int64) error {
	res, err := s.db.Exec(`DELETE FROM mcp_connections WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) TouchLastUsed(id int64) {
	_, _ = s.db.Exec(`UPDATE mcp_connections SET last_used_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
}

// Enabled reads the instance switch. A missing key means disabled, so an
// older database without the migration never exposes the endpoint.
func (s *Store) Enabled() bool {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM instance_settings WHERE key = 'mcp_enabled'`).Scan(&v); err != nil {
		return false
	}
	return v == "1" || strings.EqualFold(v, "true")
}

// SetEnabled persists the instance switch using the same driver-dependent
// upsert as the other instance settings.
func (s *Store) SetEnabled(enabled bool) error {
	v := "0"
	if enabled {
		v = "1"
	}
	if s.db.IsPostgres() {
		_, err := s.db.Exec(`INSERT INTO instance_settings (key, value) VALUES ('mcp_enabled', ?)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, v)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO instance_settings (key, value) VALUES ('mcp_enabled', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, v)
	return err
}
