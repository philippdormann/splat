// Package projects manages ingestion projects: creation, lookup by key, and
// DSN/credential rotation.
package projects

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/platforms"
)

type Project struct {
	ID                 int64
	Name               string
	Slug               string
	PublicKey          string
	Enabled            bool
	DefaultEnvironment string
	RetentionDays      int
	Platform           string
	Logo               string
	CreatedAt          time.Time
	// AutoResolveAfterSeconds is the inactivity window for automatic issue
	// resolution. 0 (default) leaves the feature off; non-zero values are
	// clamped to the supported 1h-30d range.
	AutoResolveAfterSeconds int
}

// Automatic resolution is deliberately opt-in and bounded: an hour is the
// shortest useful quiet period, thirty days the longest before a stale
// issue is better left to a human.
const (
	MinAutoResolveAfterSeconds = 60 * 60
	MaxAutoResolveAfterSeconds = 30 * 24 * 60 * 60
)

var ErrNotFound = errors.New("project not found")

// normalizeAutoResolveAfter keeps direct store callers (and old rows) inside
// the supported range. 0 always means off; a positive value below the floor
// becomes an hour, one above the ceiling thirty days.
func normalizeAutoResolveAfter(seconds int) int {
	if seconds <= 0 {
		return 0
	}
	if seconds < MinAutoResolveAfterSeconds {
		return MinAutoResolveAfterSeconds
	}
	if seconds > MaxAutoResolveAfterSeconds {
		return MaxAutoResolveAfterSeconds
	}
	return seconds
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

func generateKey() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (s *Store) Create(name, slug, defaultEnv, platform string, retentionDays int) (*Project, error) {
	key, err := generateKey()
	if err != nil {
		return nil, err
	}
	if defaultEnv == "" {
		defaultEnv = "production"
	}
	// retentionDays <= 0 means infinite: the sweeper only touches projects
	// with retention_days > 0, so clamp negatives to 0 (keep forever).
	if retentionDays < 0 {
		retentionDays = 0
	}
	if !platforms.Valid(platform) {
		platform = platforms.DefaultID
	}
	if s.db.IsPostgres() {
		var id int64
		err := s.db.QueryRow(`INSERT INTO projects (name, slug, public_key, default_environment, retention_days, platform, created_at) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			name, slug, key, defaultEnv, retentionDays, platform, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&id)
		if err != nil {
			return nil, err
		}
		return s.Get(id)
	}
	res, err := s.db.Exec(`INSERT INTO projects (name, slug, public_key, default_environment, retention_days, platform, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		name, slug, key, defaultEnv, retentionDays, platform, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}

func scanProject(row interface{ Scan(...any) error }) (*Project, error) {
	var p Project
	var enabled int
	var createdAt string
	if err := row.Scan(&p.ID, &p.Name, &p.Slug, &p.PublicKey, &enabled, &p.DefaultEnvironment, &p.RetentionDays, &p.Platform, &createdAt, &p.AutoResolveAfterSeconds, &p.Logo); err != nil {
		return nil, err
	}
	p.Enabled = enabled != 0
	p.CreatedAt = parseCreatedAt(createdAt)
	return &p, nil
}

// parseCreatedAt tolerates every timestamp shape this column can hold:
// RFC3339Nano written by Go, and Postgres now()::text ("2006-01-02
// 15:04:05.999999+00") left behind by the column default on rows created
// before inserts set created_at explicitly. A strict RFC3339 parse
// silently zeroed those rows, showing up as "739917d ago" in the UI.
func parseCreatedAt(s string) time.Time {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02T15:04:05.999999999-07",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

const selectCols = `id, name, slug, public_key, enabled, default_environment, retention_days, platform, created_at, auto_resolve_after_seconds, logo`

func (s *Store) Get(id int64) (*Project, error) {
	row := s.db.QueryRow(`SELECT `+selectCols+` FROM projects WHERE id = ? AND deleting = 0`, id)
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func (s *Store) GetBySlug(slug string) (*Project, error) {
	row := s.db.QueryRow(`SELECT `+selectCols+` FROM projects WHERE slug = ? AND deleting = 0`, slug)
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// GetByPublicKey resolves the project a Sentry client is authenticating as.
// Projects pending deletion are hidden here so their DSN stops accepting
// events the moment the delete request is answered.
func (s *Store) GetByPublicKey(key string) (*Project, error) {
	row := s.db.QueryRow(`SELECT `+selectCols+` FROM projects WHERE public_key = ? AND deleting = 0`, key)
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func (s *Store) List() ([]*Project, error) {
	rows, err := s.db.Query(`SELECT ` + selectCols + ` FROM projects WHERE deleting = 0 ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) SetEnabled(id int64, enabled bool) error {
	// INTEGER column: pass 0/1, a raw bool trips pgx with
	// "unable to encode ... into binary format for int4".
	flag := 0
	if enabled {
		flag = 1
	}
	_, err := s.db.Exec(`UPDATE projects SET enabled = ? WHERE id = ?`, flag, id)
	return err
}

// SetLogo replaces the project's logo. An empty string clears it. Values are
// expected to have gone through NormalizeLogo at the API boundary.
func (s *Store) SetLogo(id int64, logo string) error {
	_, err := s.db.Exec(`UPDATE projects SET logo = ? WHERE id = ?`, logo, id)
	return err
}

func (s *Store) UpdateSettings(id int64, name, defaultEnvironment, platform string, retentionDays, autoResolveAfterSeconds int) error {
	if defaultEnvironment == "" {
		defaultEnvironment = "production"
	}
	if retentionDays < 0 {
		retentionDays = 0
	}
	autoResolveAfterSeconds = normalizeAutoResolveAfter(autoResolveAfterSeconds)
	if !platforms.Valid(platform) {
		platform = platforms.DefaultID
	}
	if name == "" {
		// Blank submissions (shouldn't normally happen, the field is
		// required client-side) keep the existing name rather than
		// clearing it - a project with no name is worse than a no-op.
		_, err := s.db.Exec(`UPDATE projects SET default_environment = ?, retention_days = ?, platform = ?, auto_resolve_after_seconds = ? WHERE id = ?`,
			defaultEnvironment, retentionDays, platform, autoResolveAfterSeconds, id)
		return err
	}
	_, err := s.db.Exec(`UPDATE projects SET name = ?, default_environment = ?, retention_days = ?, platform = ?, auto_resolve_after_seconds = ? WHERE id = ?`,
		name, defaultEnvironment, retentionDays, platform, autoResolveAfterSeconds, id)
	return err
}

// Delete starts an asynchronous removal: the project is tombstoned in one
// small UPDATE (freeing its unique name, slug and DSN key immediately) and the
// Cleaner drains its rows in the background. A second call sees no live row
// and returns ErrNotFound.
func (s *Store) Delete(id int64) error {
	res, err := s.db.Exec(`UPDATE projects SET deleting = 1, enabled = 0, name = ?, slug = ?, public_key = ? WHERE id = ? AND deleting = 0`,
		deletedName(id), deletedSlug(id), deletedKey(id), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func deletedName(id int64) string { return "deleted-project-" + strconv.FormatInt(id, 10) }
func deletedSlug(id int64) string { return "__deleted_project_" + strconv.FormatInt(id, 10) }
func deletedKey(id int64) string  { return "__deleted_key_" + strconv.FormatInt(id, 10) }

// RotateKey replaces the project's public key, immediately invalidating any
// client still configured with the old DSN.
func (s *Store) RotateKey(id int64) (string, error) {
	key, err := generateKey()
	if err != nil {
		return "", err
	}
	if _, err := s.db.Exec(`UPDATE projects SET public_key = ? WHERE id = ?`, key, id); err != nil {
		return "", err
	}
	return key, nil
}

// DSN builds the Sentry-compatible DSN clients configure via SENTRY_DSN.
// baseURL must be the externally reachable scheme+host, e.g. https://errors.example.com.
//
// The DSN's path is just the project id - sentry-sdk's transport treats
// everything in the DSN path as a prefix before "api/<project_id>/envelope/"
// that it builds itself, so a DSN path of "/api/1" would make the SDK
// request "/api/api/1/envelope/" (confirmed against the real Python SDK).
func DSN(baseURL string, p *Project) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse base url: %w", err)
	}
	u.User = url.User(p.PublicKey)
	u.Path = fmt.Sprintf("/%d", p.ID)
	return u.String(), nil
}
