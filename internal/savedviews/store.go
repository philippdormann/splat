// Package savedviews stores named filter/search/sort presets for the list
// pages. A view is owned by one user; marking it shared makes it readable by
// everyone who can reach its scope, but only the owner may change or delete
// it. The chosen default is deliberately not stored here — it is a browser
// preference kept in localStorage by the frontend.
package savedviews

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

const (
	ScopeIssues = "issues"
	ScopeLogs   = "logs"

	maxNameLen       = 80
	maxFiltersLength = 8 << 10
)

var (
	ErrNotFound     = errors.New("saved view not found")
	ErrInvalidScope = errors.New("scope must be issues or logs")
	ErrInvalidName  = errors.New("name must be 1-80 characters")
	ErrFiltersLarge = errors.New("filters too large")
)

// View is one saved preset. ProjectID is 0 for list-wide views (Issues) and
// the owning project for Logs views. Filters is a flat map of query params.
type View struct {
	ID        int64
	UserID    int64
	Username  string
	Scope     string
	ProjectID int64
	Name      string
	Filters   map[string]string
	Shared    bool
	IsDefault bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

func ValidScope(scope string) bool { return scope == ScopeIssues || scope == ScopeLogs }

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

const selectCols = `v.id, v.user_id, u.username, v.scope, COALESCE(v.project_id, 0), v.name, v.filters_json, v.shared, v.is_default, v.created_at, v.updated_at`
const fromJoin = ` FROM saved_views v JOIN users u ON u.id = v.user_id `

// parseTime tolerates the timestamp shapes the created_at/updated_at columns
// can hold (Go RFC3339Nano and Postgres now()::text).
func parseTime(s string) time.Time {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999-07",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func scanView(row interface{ Scan(...any) error }) (*View, error) {
	var v View
	var shared, isDefault int
	var filtersJSON, createdAt, updatedAt string
	if err := row.Scan(&v.ID, &v.UserID, &v.Username, &v.Scope, &v.ProjectID, &v.Name, &filtersJSON, &shared, &isDefault, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	v.Shared = shared != 0
	v.IsDefault = isDefault != 0
	v.Filters = map[string]string{}
	if err := json.Unmarshal([]byte(filtersJSON), &v.Filters); err != nil || v.Filters == nil {
		v.Filters = map[string]string{}
	}
	v.CreatedAt = parseTime(createdAt)
	v.UpdatedAt = parseTime(updatedAt)
	return &v, nil
}

// List returns the caller's own views plus shared ones for the scope/project.
func (s *Store) List(userID int64, scope string, projectID int64) ([]View, error) {
	rows, err := s.db.Query(`SELECT `+selectCols+fromJoin+
		`WHERE v.scope = ? AND COALESCE(v.project_id, 0) = ? AND (v.user_id = ? OR v.shared = 1)
		 ORDER BY v.shared ASC, LOWER(v.name) ASC, v.id ASC`, scope, projectID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]View, 0)
	for rows.Next() {
		v, err := scanView(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, rows.Err()
}

// Get looks up a view regardless of owner; callers enforce scope access.
func (s *Store) Get(id int64) (*View, error) {
	v, err := scanView(s.db.QueryRow(`SELECT `+selectCols+fromJoin+`WHERE v.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

func validate(name string, filters map[string]string) (string, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > maxNameLen {
		return "", "", ErrInvalidName
	}
	if filters == nil {
		filters = map[string]string{}
	}
	raw, err := json.Marshal(filters)
	if err != nil {
		return "", "", err
	}
	if len(raw) > maxFiltersLength {
		return "", "", ErrFiltersLarge
	}
	return name, string(raw), nil
}

func nullProject(projectID int64) any {
	if projectID == 0 {
		return nil
	}
	return projectID
}

// The shared flag is an INTEGER column on both backends, so pass 0/1 rather
// than a bool (pgx types parameters from the column, not the Go value).
func sharedInt(shared bool) int {
	if shared {
		return 1
	}
	return 0
}

// Create stores a new view owned by userID.
func (s *Store) Create(userID int64, scope string, projectID int64, name string, filters map[string]string, shared bool) (*View, error) {
	if !ValidScope(scope) {
		return nil, ErrInvalidScope
	}
	cleanName, filtersJSON, err := validate(name, filters)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sharedValue := sharedInt(shared)
	var id int64
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`INSERT INTO saved_views (user_id, scope, project_id, name, filters_json, shared, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			userID, scope, nullProject(projectID), cleanName, filtersJSON, sharedValue, now, now).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.Exec(`INSERT INTO saved_views (user_id, scope, project_id, name, filters_json, shared, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, scope, nullProject(projectID), cleanName, filtersJSON, sharedValue, now, now)
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Update changes a view's name, filters and sharing flag. Ownership is part
// of the WHERE clause, so another user's view is indistinguishable from a
// missing one. Scope and project are immutable.
func (s *Store) Update(id, userID int64, name string, filters map[string]string, shared bool) (*View, error) {
	cleanName, filtersJSON, err := validate(name, filters)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`UPDATE saved_views SET name = ?, filters_json = ?, shared = ?, updated_at = ? WHERE id = ? AND user_id = ?`,
		cleanName, filtersJSON, sharedInt(shared), time.Now().UTC().Format(time.RFC3339Nano), id, userID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return nil, ErrNotFound
	}
	return s.Get(id)
}

// SetDefault marks view id as the default landing view for its scope/project,
// clearing any previous default in the same scope/project. Only the owner may
// change it. Returns ErrNotFound if the view is missing or not owned.
func (s *Store) SetDefault(id, userID int64) error {
	v, err := s.Get(id)
	if err != nil {
		return err
	}
	if v.UserID != userID {
		return ErrNotFound
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE saved_views SET is_default = 0 WHERE scope = ? AND COALESCE(project_id, 0) = ?`,
		v.Scope, v.ProjectID); err != nil {
		tx.Rollback()
		return err
	}
	res, err := tx.Exec(`UPDATE saved_views SET is_default = 1, updated_at = ? WHERE id = ? AND user_id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), id, userID)
	if err != nil {
		tx.Rollback()
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		tx.Rollback()
		return ErrNotFound
	}
	return tx.Commit()
}

// ClearDefault unmarks any default view for the scope/project.
func (s *Store) ClearDefault(scope string, projectID int64) error {
	_, err := s.db.Exec(`UPDATE saved_views SET is_default = 0 WHERE scope = ? AND COALESCE(project_id, 0) = ?`,
		scope, projectID)
	return err
}

// Default returns the shared default view for a scope/project, if any.
func (s *Store) Default(scope string, projectID int64) (*View, error) {
	v, err := scanView(s.db.QueryRow(`SELECT `+selectCols+fromJoin+
		`WHERE v.scope = ? AND COALESCE(v.project_id, 0) = ? AND v.is_default = 1
		 ORDER BY v.id ASC LIMIT 1`, scope, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

// Delete removes a view the caller owns.
func (s *Store) Delete(id, userID int64) error {
	res, err := s.db.Exec(`DELETE FROM saved_views WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return ErrNotFound
	}
	return nil
}
