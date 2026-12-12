// Package apikeys manages Bearer tokens for automation: SDK ingestion
// without embedding a DSN key, and management-API access without a session
// cookie. Only the SHA256 hash ever touches the database - the secret is
// shown once at creation (and again at rotation) and then unrecoverable.
//
// Scopes are deliberately coarse: ingest (event ingestion), read (GET API),
// write (mutating API), releases (release automation on the org-level route),
// and tokens:create (mint narrower child keys). A key is optionally bound to
// one project; a bound key is refused anywhere outside that project's
// ingestion path and project-scoped reads.
//
// A key holding tokens:create can mint children that never exceed it:
// scopes, plugin permissions and project binding must be subsets, expiry
// is a ceiling, and revoking a parent revokes its whole subtree.
package apikeys

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/strutil"
)

const (
	ScopeIngest       = "ingest"
	ScopeRead         = "read"
	ScopeWrite        = "write"
	ScopeReleases     = "releases"
	ScopeCreateTokens = "tokens:create"
)

// Prefix identifies the secret to its owner in listings ("egt_a1b2c3d4").
const secretPrefix = "egt_"

var validScopes = map[string]string{
	ScopeIngest:        ScopeIngest,
	ScopeRead:          ScopeRead,
	ScopeWrite:         ScopeWrite,
	ScopeReleases:      ScopeReleases,
	"release":          ScopeReleases,
	"ci":               ScopeReleases,
	"org:ci":           ScopeReleases,
	"org:releases":     ScopeReleases,
	"project:releases": ScopeReleases,
	"release:admin":    ScopeReleases,
	"releases:write":   ScopeReleases,
	"releases:read":    ScopeReleases,
	ScopeCreateTokens:  ScopeCreateTokens,
}

type Key struct {
	ID                int64         `json:"id"`
	Name              string        `json:"name"`
	Prefix            string        `json:"prefix"`
	ProjectID         sql.NullInt64 `json:"-"`
	Scopes            []string      `json:"scopes"`
	PluginPermissions []string      `json:"pluginPermissions"`
	ExpiresAt         string        `json:"expiresAt"`
	Revoked           bool          `json:"revoked"`
	LastUsed          string        `json:"lastUsedAt"`
	CreatedAt         time.Time     `json:"createdAt"`
	CreatedBy         sql.NullInt64 `json:"-"`
	// CreatedByName/Prefix are enriched on read so the dashboard can show
	// which key minted a child without a second API call.
	CreatedByName   string `json:"createdByName,omitempty"`
	CreatedByPrefix string `json:"createdByPrefix,omitempty"`
	// Secret is populated only at creation/rotation time, never on read.
	Secret string `json:"secret,omitempty"`
}

// ProjectIDJSON renders project_id as null-or-int for the API.
func (k Key) ProjectIDJSON() any {
	if k.ProjectID.Valid {
		return k.ProjectID.Int64
	}
	return nil
}

// CreatedByJSON renders created_by as null-or-int for the API.
func (k Key) CreatedByJSON() any {
	if k.CreatedBy.Valid {
		return k.CreatedBy.Int64
	}
	return nil
}

func (k Key) HasScope(scope string) bool {
	for _, s := range k.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// Expired reports whether the key is past its expiry ("" = never).
func (k Key) Expired() bool {
	if k.ExpiresAt == "" {
		return false
	}
	exp, err := time.Parse(time.RFC3339, k.ExpiresAt)
	if err != nil {
		return true
	}
	return time.Now().After(exp)
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

func newSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return secretPrefix + hex.EncodeToString(buf), nil
}

func cleanScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{ScopeRead}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		canonical, ok := validScopes[s]
		if !ok {
			return nil, fmt.Errorf("unknown scope %q (want ingest, read, write, releases, tokens:create)", s)
		}
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	return out, nil
}

// cleanPermissions normalizes the opaque capability keys used by plugin and
// extension integrations. Splat has no bundled plugin host, so the values
// are application-defined; they are only ever compared for containment.
func cleanPermissions(perms []string) ([]string, error) {
	if len(perms) == 0 {
		return []string{}, nil
	}
	if len(perms) > 64 {
		return nil, fmt.Errorf("too many plugin permissions (max 64)")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(perms))
	for _, p := range perms {
		p = strings.TrimSpace(p)
		if p == "" || len(p) > 128 {
			return nil, fmt.Errorf("invalid plugin permission %q", p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out, nil
}

func isSubset(sub, super []string) bool {
	set := make(map[string]bool, len(super))
	for _, v := range super {
		set[v] = true
	}
	for _, v := range sub {
		if !set[v] {
			return false
		}
	}
	return true
}

// CreateOptions describes a key to mint. Parent nil creates a root key;
// otherwise every requested capability must be a subset of the parent's.
type CreateOptions struct {
	Name              string
	ProjectID         sql.NullInt64
	Scopes            []string
	PluginPermissions []string
	ExpiresAt         string
	Parent            *Key
	// Secret presets the key material instead of generating it. Only
	// the bootstrap file loader sets this (operator-declared tokens
	// from a secret file); request-driven creation never passes one
	// through. Must be at least 16 characters.
	Secret string
}

// Create mints a key. expiresAt "" means never expires. The returned Key
// carries Secret exactly once - callers must show it now or lose it.
func (s *Store) Create(name string, projectID sql.NullInt64, scopes []string, expiresAt string) (Key, error) {
	return s.CreateWith(CreateOptions{Name: name, ProjectID: projectID, Scopes: scopes, ExpiresAt: expiresAt})
}

// CreateWith mints a key, enforcing the parent constraints when one is
// supplied. It is the single entry point used by both admin-issued keys
// and tokens minted by another token.
func (s *Store) CreateWith(opts CreateOptions) (Key, error) {
	var createdBy sql.NullInt64
	if opts.Parent != nil {
		if err := checkChild(opts, *opts.Parent); err != nil {
			return Key{}, err
		}
		createdBy = sql.NullInt64{Int64: opts.Parent.ID, Valid: true}
	}
	return s.create(opts, createdBy)
}

// checkChild is the security boundary: a child may only narrow what its
// parent can already do.
func checkChild(opts CreateOptions, parent Key) error {
	if parent.Revoked {
		return errors.New("parent key is revoked")
	}
	if parent.Expired() {
		return errors.New("parent key has expired")
	}
	if !parent.HasScope(ScopeCreateTokens) {
		return errors.New("parent key lacks tokens:create scope")
	}
	scopes, err := cleanScopes(opts.Scopes)
	if err != nil {
		return err
	}
	if !isSubset(scopes, parent.Scopes) {
		return errors.New("child scopes must be a subset of the parent's scopes")
	}
	perms, err := cleanPermissions(opts.PluginPermissions)
	if err != nil {
		return err
	}
	if !isSubset(perms, parent.PluginPermissions) {
		return errors.New("child plugin permissions must be a subset of the parent's")
	}
	// An unbound parent covers every project; a bound parent covers one,
	// so a child must name that same project (null would widen it).
	if parent.ProjectID.Valid {
		if !opts.ProjectID.Valid || opts.ProjectID.Int64 != parent.ProjectID.Int64 {
			return errors.New("child project binding must be a subset of the parent's")
		}
	}
	if opts.ExpiresAt == "" {
		if parent.ExpiresAt != "" {
			return errors.New("child token cannot outlive its parent")
		}
	} else {
		childExp, err := time.Parse(time.RFC3339, opts.ExpiresAt)
		if err != nil {
			return fmt.Errorf("expiresAt must be RFC3339 (or empty for never): %w", err)
		}
		if parent.ExpiresAt != "" {
			parentExp, err := time.Parse(time.RFC3339, parent.ExpiresAt)
			if err == nil && childExp.After(parentExp) {
				return errors.New("child token cannot outlive its parent")
			}
		}
	}
	return nil
}

// create inserts a key with an explicit lineage. Callers must have already
// checked parent constraints (CreateWith) or be re-creating a key whose
// attributes were validated when it was first minted (Rotate).
func (s *Store) create(opts CreateOptions, createdBy sql.NullInt64) (Key, error) {
	clean, err := cleanScopes(opts.Scopes)
	if err != nil {
		return Key{}, err
	}
	perms, err := cleanPermissions(opts.PluginPermissions)
	if err != nil {
		return Key{}, err
	}
	if opts.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, opts.ExpiresAt); err != nil {
			return Key{}, fmt.Errorf("expiresAt must be RFC3339 (or empty for never): %w", err)
		}
	}
	secret := opts.Secret
	if secret != "" {
		if err := validatePresetSecret(secret); err != nil {
			return Key{}, err
		}
	} else {
		var err error
		secret, err = newSecret()
		if err != nil {
			return Key{}, err
		}
	}
	var project, parent any
	if opts.ProjectID.Valid {
		project = opts.ProjectID.Int64
	}
	if createdBy.Valid {
		parent = createdBy.Int64
	}
	var id int64
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`
			INSERT INTO api_keys (name, key_hash, key_prefix, project_id, scopes, plugin_permissions, expires_at, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			opts.Name, strutil.HashSecret(secret), secret[:12], project, strutil.EncodeScopes(clean), strutil.EncodeScopes(perms), opts.ExpiresAt, parent,
			time.Now().UTC().Format(time.RFC3339Nano)).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.Exec(`
			INSERT INTO api_keys (name, key_hash, key_prefix, project_id, scopes, plugin_permissions, expires_at, created_by, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			opts.Name, strutil.HashSecret(secret), secret[:12], project, strutil.EncodeScopes(clean), strutil.EncodeScopes(perms), opts.ExpiresAt, parent,
			time.Now().UTC().Format(time.RFC3339Nano))
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return Key{}, err
	}
	k, err := s.get(id)
	k = s.withParent(k)
	k.Secret = secret
	return k, err
}

func scanKey(row interface{ Scan(...any) error }) (Key, error) {
	var k Key
	var scopes, perms, created string
	var revoked int
	err := row.Scan(&k.ID, &k.Name, &k.Prefix, &k.ProjectID, &scopes, &perms, &k.ExpiresAt, &revoked, &k.LastUsed, &created, &k.CreatedBy)
	if err != nil {
		return k, err
	}
	k.Revoked = revoked != 0
	if scopes != "" {
		_ = json.Unmarshal([]byte(scopes), &k.Scopes)
	}
	if perms != "" {
		_ = json.Unmarshal([]byte(perms), &k.PluginPermissions)
	}
	if k.PluginPermissions == nil {
		k.PluginPermissions = []string{}
	}
	k.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return k, nil
}

const keyCols = `id, name, key_prefix, project_id, scopes, plugin_permissions, expires_at, revoked, last_used_at, created_at, created_by`

// withParent fills in the creating key's name and prefix for one key.
func (s *Store) withParent(k Key) Key {
	if !k.CreatedBy.Valid {
		return k
	}
	_ = s.db.QueryRow(`SELECT name, key_prefix FROM api_keys WHERE id = ?`, k.CreatedBy.Int64).
		Scan(&k.CreatedByName, &k.CreatedByPrefix)
	return k
}

func (s *Store) get(id int64) (Key, error) {
	k, err := scanKey(s.db.QueryRow(`SELECT `+keyCols+` FROM api_keys WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, sql.ErrNoRows
	}
	return k, err
}

func (s *Store) List() ([]Key, error) {
	rows, err := s.db.Query(`SELECT ` + keyCols + ` FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Resolve parent labels in one pass; key lists are small and this keeps
	// the query portable across both backends.
	parents := map[int64]Key{}
	for _, k := range out {
		if k.CreatedBy.Valid {
			parents[k.CreatedBy.Int64] = Key{}
		}
	}
	for id := range parents {
		p, err := s.get(id)
		if err == nil {
			parents[id] = p
		}
	}
	for i := range out {
		if out[i].CreatedBy.Valid {
			if p, ok := parents[out[i].CreatedBy.Int64]; ok {
				out[i].CreatedByName = p.Name
				out[i].CreatedByPrefix = p.Prefix
			}
		}
	}
	return out, nil
}

// Validate checks a presented secret and returns its key if live
// (exists, not revoked, not expired). The hash comparison is constant-time
// so a wrong secret costs the same as a right one.
func (s *Store) Validate(secret string) (Key, error) {
	if secret == "" {
		return Key{}, errors.New("empty secret")
	}
	want := strutil.HashSecret(secret)
	rows, err := s.db.Query(`SELECT ` + keyCols + `, key_hash FROM api_keys WHERE revoked = 0`)
	if err != nil {
		return Key{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var k Key
		var scopes, perms, created, gotHash string
		var revoked int
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &k.ProjectID, &scopes, &perms, &k.ExpiresAt, &revoked, &k.LastUsed, &created, &k.CreatedBy, &gotHash); err != nil {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(gotHash), []byte(want)) != 1 {
			continue
		}
		k.Revoked = revoked != 0
		if scopes != "" {
			_ = json.Unmarshal([]byte(scopes), &k.Scopes)
		}
		if perms != "" {
			_ = json.Unmarshal([]byte(perms), &k.PluginPermissions)
		}
		if k.PluginPermissions == nil {
			k.PluginPermissions = []string{}
		}
		k.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		if k.Expired() {
			return Key{}, errors.New("key expired")
		}
		// A child dies with its parent even if a legacy row escaped the
		// cascade (e.g. a parent revoked before lineage was recorded).
		if !s.lineageOK(k.CreatedBy) {
			return Key{}, errors.New("parent key is no longer valid")
		}
		return k, rows.Err()
	}
	return Key{}, errors.New("invalid key")
}

// lineageOK walks up the parent chain, refusing a revoked or expired
// ancestor. The depth cap also contains hand-edited cycles.
func (s *Store) lineageOK(id sql.NullInt64) bool {
	for depth := 0; id.Valid && depth < 64; depth++ {
		var expires string
		var revoked int
		var parent sql.NullInt64
		err := s.db.QueryRow(`SELECT expires_at, revoked, created_by FROM api_keys WHERE id = ?`, id.Int64).
			Scan(&expires, &revoked, &parent)
		if err != nil || revoked != 0 {
			return false
		}
		if expires != "" {
			exp, err := time.Parse(time.RFC3339, expires)
			if err != nil || time.Now().After(exp) {
				return false
			}
		}
		id = parent
	}
	return true
}

// descendants returns id plus every key below it, breadth-first. Seen
// guards against a hand-edited cycle.
func (s *Store) descendants(id int64) ([]int64, error) {
	out := []int64{id}
	seen := map[int64]bool{id: true}
	queue := []int64{id}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		rows, err := s.db.Query(`SELECT id FROM api_keys WHERE created_by = ?`, current)
		if err != nil {
			return nil, err
		}
		children := []int64{}
		for rows.Next() {
			var child int64
			if err := rows.Scan(&child); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[child] {
				seen[child] = true
				children = append(children, child)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			out = append(out, child)
			queue = append(queue, child)
		}
	}
	return out, nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// Revoke kills a key and its whole subtree: a parent must never leave a
// live child behind.
func (s *Store) Revoke(id int64) error {
	ids, err := s.descendants(id)
	if err != nil {
		return err
	}
	args := make([]any, len(ids))
	for i, v := range ids {
		args[i] = v
	}
	_, err = s.db.Exec(`UPDATE api_keys SET revoked = 1 WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	return err
}

// Delete removes a key and its subtree so no token keeps a dangling
// reference to a deleted creator.
func (s *Store) Delete(id int64) error {
	ids, err := s.descendants(id)
	if err != nil {
		return err
	}
	args := make([]any, len(ids))
	for i, v := range ids {
		args[i] = v
	}
	_, err = s.db.Exec(`DELETE FROM api_keys WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	return err
}

// Rotate revokes the old key (and, with it, its children) and mints a
// replacement with identical attributes, including its place in the tree.
func (s *Store) Rotate(id int64) (Key, error) {
	old, err := s.get(id)
	if err != nil {
		return Key{}, err
	}
	k, err := s.create(CreateOptions{
		Name:              old.Name,
		ProjectID:         old.ProjectID,
		Scopes:            old.Scopes,
		PluginPermissions: old.PluginPermissions,
		ExpiresAt:         old.ExpiresAt,
	}, old.CreatedBy)
	if err != nil {
		return Key{}, err
	}
	if err := s.Revoke(id); err != nil {
		return Key{}, err
	}
	return k, nil
}

// validatePresetSecret guards operator-declared bootstrap secrets: long
// enough that the stored 12-character display prefix is not a usable
// credential on its own. Errors never echo the secret.
func validatePresetSecret(secret string) error {
	if len(secret) < 16 {
		return errors.New("token secret must be at least 16 characters")
	}
	return nil
}

// FindByName returns the first key with exactly this name, revoked or
// not. Used by the bootstrap loader to reconcile declared tokens.
func (s *Store) FindByName(name string) (Key, bool) {
	keys, err := s.List()
	if err != nil {
		return Key{}, false
	}
	for _, k := range keys {
		if k.Name == name {
			return k, true
		}
	}
	return Key{}, false
}

// ApplyPreset rewrites a key in place to match a declared secret and
// attributes, clearing revocation, while keeping its id (and therefore
// its children's lineage). The bootstrap loader uses it to rotate a
// declared token when its secret file changes value.
func (s *Store) ApplyPreset(id int64, secret string, projectID sql.NullInt64, scopes []string, expiresAt string) error {
	if err := validatePresetSecret(secret); err != nil {
		return err
	}
	clean, err := cleanScopes(scopes)
	if err != nil {
		return err
	}
	if expiresAt != "" {
		if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
			return fmt.Errorf("expiresAt must be RFC3339 (or empty for never): %w", err)
		}
	}
	var project any
	if projectID.Valid {
		project = projectID.Int64
	}
	_, err = s.db.Exec(`UPDATE api_keys SET key_hash = ?, key_prefix = ?, project_id = ?, scopes = ?, expires_at = ?, revoked = 0 WHERE id = ?`,
		strutil.HashSecret(secret), secret[:12], project, strutil.EncodeScopes(clean), expiresAt, id)
	return err
}

// BearerToken extracts a "Bearer <secret>" API key from the request, or ""
// when absent.
func BearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if h == "" {
		return ""
	}
	rest, ok := strings.CutPrefix(h, "Bearer ")
	if !ok || strings.TrimSpace(rest) == "" {
		return ""
	}
	return strings.TrimSpace(rest)
}

// TouchLastUsed records use in RFC3339 (second precision is plenty for a
// "last seen" column and keeps the value fixed-width).
func (s *Store) TouchLastUsed(id int64) {
	_, _ = s.db.Exec(`UPDATE api_keys SET last_used_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), id)
}
