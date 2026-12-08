// Package releases owns the release registry used by release automation:
// creation, finalization, commits, deploys and guarded deletion. Event and
// session health rollups stay in internal/sessions - this package manages the
// registry rows, their lifecycle metadata, and the records attached to them.
//
// A version is global to the instance but stored per project, mirroring the
// registry ingestion already maintains. Operations take a list of project IDs
// so one CLI call can register a version for several projects at once; an
// empty list means "every project" and is only used for instance-wide reads.
package releases

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

var (
	// ErrIssueFirstRelease mirrors the server-side guard that keeps issue
	// history intact: an issue's first release may not be deleted.
	ErrIssueFirstRelease = errors.New("release is the first release of an issue")
	// ErrReleaseHasHealth blocks deleting a release that still has session
	// health data attached to it.
	ErrReleaseHasHealth = errors.New("release has session health data")
	ErrNotFound         = errors.New("release not found")
)

type Ref struct {
	CommitID   string `json:"commit_id,omitempty"`
	Repository string `json:"repository,omitempty"`
}

type Commit struct {
	ID          string `json:"id"`
	Message     string `json:"message,omitempty"`
	AuthorName  string `json:"authorName,omitempty"`
	AuthorEmail string `json:"authorEmail,omitempty"`
	Timestamp   string `json:"timestamp,omitempty"`
}

type Deploy struct {
	ID           string `json:"id"`
	Environment  string `json:"environment"`
	Name         string `json:"name,omitempty"`
	URL          string `json:"url,omitempty"`
	DateStarted  string `json:"dateStarted,omitempty"`
	DateFinished string `json:"dateFinished,omitempty"`
	CreatedAt    string `json:"dateCreated,omitempty"`
}

type Release struct {
	Version      string   `json:"version"`
	ShortVersion string   `json:"shortVersion"`
	Projects     []string `json:"projects"`
	DateStarted  string   `json:"dateStarted,omitempty"`
	DateReleased string   `json:"dateReleased,omitempty"`
	Refs         []Ref    `json:"refs,omitempty"`
	FirstSeen    string   `json:"firstSeen,omitempty"`
	CommitCount  int      `json:"commitCount"`
	DeployCount  int      `json:"deployCount"`
}

// shortVersion strips the package prefix, so "app@1.2.3" reads as "1.2.3"
// in release listings while version keeps the fully qualified identifier.
func shortVersion(version string) string {
	if i := strings.LastIndex(version, "@"); i >= 0 && i < len(version)-1 {
		return version[i+1:]
	}
	return version
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

// inClause builds a parameterized project filter. It returns the SQL snippet
// and its arguments; callers append their own leading AND/WHERE as needed.
func inClause(column string, projectIDs []int64) (string, []any) {
	if len(projectIDs) == 0 {
		return "", nil
	}
	parts := make([]string, len(projectIDs))
	args := make([]any, len(projectIDs))
	for i, id := range projectIDs {
		parts[i], args[i] = "?", id
	}
	return " AND " + column + " IN (" + strings.Join(parts, ",") + ")", args
}

// Create registers a version for the given projects. Repeating it is safe:
// metadata is filled in when supplied but first_seen is never pushed forward
// (ingestion may have recorded an earlier sighting).
func (s *Store) Create(projectIDs []int64, version, dateStarted, dateReleased string, refs []Ref) error {
	if len(projectIDs) == 0 || strings.TrimSpace(version) == "" {
		return errors.New("release needs a version and at least one project")
	}
	if dateStarted == "" {
		dateStarted = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if refs == nil {
		refs = []Ref{}
	}
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range projectIDs {
		_, err := tx.Exec(`
			INSERT INTO releases (project_id, release, first_seen, date_started, date_released, refs)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(project_id, release) DO UPDATE SET
				date_started = CASE WHEN excluded.date_started <> '' THEN excluded.date_started ELSE releases.date_started END,
				date_released = CASE WHEN excluded.date_released <> '' THEN excluded.date_released ELSE releases.date_released END,
				refs = CASE WHEN excluded.refs <> '[]' THEN excluded.refs ELSE releases.refs END`,
			id, version, dateStarted, dateStarted, dateReleased, string(refsJSON))
		if err != nil {
			return fmt.Errorf("create release: %w", err)
		}
	}
	return tx.Commit()
}

// Finalize marks a draft release as shipped. An empty dateReleased means now.
func (s *Store) Finalize(projectIDs []int64, version, dateReleased string) error {
	if dateReleased == "" {
		dateReleased = time.Now().UTC().Format(time.RFC3339Nano)
	}
	clause, args := inClause("project_id", projectIDs)
	q := `UPDATE releases SET date_released = ? WHERE release = ?` + clause
	res, err := s.db.Exec(q, append([]any{dateReleased, version}, args...)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return ErrNotFound
	}
	return nil
}

// List returns all known releases with their associated project slugs and
// commit/deploy counts. projectIDs, when set, restricts the view.
func (s *Store) List(projectIDs []int64) ([]Release, error) {
	clause, args := inClause("r.project_id", projectIDs)
	rows, err := s.db.Query(`
		SELECT r.release, r.date_started, r.date_released, r.refs, r.first_seen, p.slug
		FROM releases r JOIN projects p ON p.id = r.project_id
		WHERE 1 = 1`+clause+` ORDER BY r.first_seen DESC, r.release`, args...)
	if err != nil {
		return nil, err
	}
	byVersion := map[string]*Release{}
	var order []string
	for rows.Next() {
		var version, started, released, refsJSON, first, slug string
		if err := rows.Scan(&version, &started, &released, &refsJSON, &first, &slug); err != nil {
			rows.Close()
			return nil, err
		}
		r, ok := byVersion[version]
		if !ok {
			r = &Release{Version: version, ShortVersion: shortVersion(version), FirstSeen: first,
				DateStarted: started, DateReleased: released, Projects: []string{}}
			if refsJSON != "" && refsJSON != "[]" {
				_ = json.Unmarshal([]byte(refsJSON), &r.Refs)
			}
			byVersion[version] = r
			order = append(order, version)
		}
		r.Projects = append(r.Projects, slug)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	counts := func(table, expr string) (map[string]int, error) {
		clause, args := inClause("project_id", projectIDs)
		rs, err := s.db.Query(`SELECT release, `+expr+` FROM `+table+` WHERE 1 = 1`+clause+` GROUP BY release`, args...)
		if err != nil {
			return nil, err
		}
		defer rs.Close()
		out := map[string]int{}
		for rs.Next() {
			var version string
			var n int
			if err := rs.Scan(&version, &n); err != nil {
				return nil, err
			}
			out[version] = n
		}
		return out, rs.Err()
	}
	// A commit is registered once per project, but clients count distinct
	// commit ids; deploys are genuinely per-project events.
	commitCounts, err := counts("release_commits", "COUNT(DISTINCT commit_id)")
	if err != nil {
		return nil, err
	}
	deployCounts, err := counts("release_deploys", "COUNT(*)")
	if err != nil {
		return nil, err
	}
	for version, n := range commitCounts {
		if r, ok := byVersion[version]; ok {
			r.CommitCount = n
		}
	}
	for version, n := range deployCounts {
		if r, ok := byVersion[version]; ok {
			r.DeployCount = n
		}
	}

	out := make([]Release, 0, len(order))
	for _, version := range order {
		r := byVersion[version]
		sortStrings(r.Projects)
		out = append(out, *r)
	}
	return out, nil
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// Get returns one release, or ErrNotFound when the version is unknown to the
// caller's project scope.
func (s *Store) Get(version string, projectIDs []int64) (*Release, error) {
	all, err := s.List(projectIDs)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Version == version {
			return &all[i], nil
		}
	}
	return nil, ErrNotFound
}

// Projects resolves the project IDs a version is registered for.
func (s *Store) Projects(version string, projectIDs []int64) ([]int64, error) {
	clause, args := inClause("project_id", projectIDs)
	rows, err := s.db.Query(`SELECT project_id FROM releases WHERE release = ?`+clause+` ORDER BY project_id`,
		append([]any{version}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetCommits replaces the commit list of a release for the selected projects.
func (s *Store) SetCommits(projectIDs []int64, version string, commits []Commit) error {
	clause, args := inClause("project_id", projectIDs)
	q := `DELETE FROM release_commits WHERE release = ?` + clause
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(q, append([]any{version}, args...)...); err != nil {
		return fmt.Errorf("clear release commits: %w", err)
	}
	for _, c := range commits {
		if strings.TrimSpace(c.ID) == "" {
			continue
		}
		for _, projectID := range projectIDs {
			_, err := tx.Exec(`
				INSERT INTO release_commits (project_id, release, commit_id, message, author_name, author_email, timestamp)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (project_id, release, commit_id) DO UPDATE SET
					message = EXCLUDED.message, author_name = EXCLUDED.author_name,
					author_email = EXCLUDED.author_email, timestamp = EXCLUDED.timestamp`,
				projectID, version, c.ID, c.Message, c.AuthorName, c.AuthorEmail, c.Timestamp)
			if err != nil {
				return fmt.Errorf("set release commits: %w", err)
			}
		}
	}
	return tx.Commit()
}

// Commits lists the commits attached to a release, deduplicated by id because
// the same commit is usually registered for several projects.
func (s *Store) Commits(version string, projectIDs []int64) ([]Commit, error) {
	clause, args := inClause("project_id", projectIDs)
	rows, err := s.db.Query(`
		SELECT commit_id, message, author_name, author_email, timestamp
		FROM release_commits WHERE release = ?`+clause+` ORDER BY id`, append([]any{version}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	out := []Commit{}
	for rows.Next() {
		var c Commit
		if err := rows.Scan(&c.ID, &c.Message, &c.AuthorName, &c.AuthorEmail, &c.Timestamp); err != nil {
			return nil, err
		}
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out, rows.Err()
}

// CreateDeploy records a deployment for a release, one row per project.
func (s *Store) CreateDeploy(projectIDs []int64, version string, d Deploy) (*Deploy, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var first *Deploy
	for _, id := range projectIDs {
		var deployID int64
		if s.db.IsPostgres() {
			err := s.db.QueryRow(`
				INSERT INTO release_deploys (project_id, release, environment, name, url, date_started, date_finished, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
				id, version, d.Environment, d.Name, d.URL, d.DateStarted, d.DateFinished, now).Scan(&deployID)
			if err != nil {
				return nil, err
			}
		} else {
			res, err := s.db.Exec(`
				INSERT INTO release_deploys (project_id, release, environment, name, url, date_started, date_finished, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
				id, version, d.Environment, d.Name, d.URL, d.DateStarted, d.DateFinished, now)
			if err != nil {
				return nil, err
			}
			deployID, _ = res.LastInsertId()
		}
		if first == nil {
			copy := d
			copy.ID = fmt.Sprint(deployID)
			copy.CreatedAt = now
			first = &copy
		}
	}
	if first == nil {
		return nil, errors.New("deploy needs at least one project")
	}
	return first, nil
}

// Deploys lists a release's deployments, newest first.
func (s *Store) Deploys(version string, projectIDs []int64) ([]Deploy, error) {
	clause, args := inClause("project_id", projectIDs)
	rows, err := s.db.Query(`
		SELECT id, environment, name, url, date_started, date_finished, created_at
		FROM release_deploys WHERE release = ?`+clause+` ORDER BY id DESC`, append([]any{version}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Deploy{}
	for rows.Next() {
		var d Deploy
		var id int64
		if err := rows.Scan(&id, &d.Environment, &d.Name, &d.URL, &d.DateStarted, &d.DateFinished, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.ID = fmt.Sprint(id)
		out = append(out, d)
	}
	return out, rows.Err()
}

// Delete removes a release and everything attached to it. It refuses while
// the version is the first release of an issue or still has session health
// data, so deleting a version never leaves issue history or health charts
// pointing at metadata that no longer exists.
func (s *Store) Delete(version string, projectIDs []int64) error {
	clause, args := inClause("project_id", projectIDs)
	count := func(table string) (int64, error) {
		var n int64
		err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE release = ?`+clause,
			append([]any{version}, args...)...).Scan(&n)
		return n, err
	}
	n, err := count("issues")
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrIssueFirstRelease
	}
	for _, table := range []string{"sdk_sessions", "sdk_session_buckets"} {
		n, err := count(table)
		if err != nil {
			return err
		}
		if n > 0 {
			return ErrReleaseHasHealth
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"release_commits", "release_deploys", "source_maps", "releases"} {
		if _, err := tx.Exec(`DELETE FROM `+table+` WHERE release = ?`+clause,
			append([]any{version}, args...)...); err != nil {
			return fmt.Errorf("delete release %s: %w", table, err)
		}
	}
	return tx.Commit()
}

// PutChunk stores one part of a chunked bundle upload. Re-uploading the same
// part replaces it, so a retried build never leaves stale bytes behind.
func (s *Store) PutChunk(checksum, uuid, content string) error {
	_, err := s.db.Exec(`
		INSERT INTO chunk_uploads (checksum, chunk_uuid, content)
		VALUES (?, ?, ?)
		ON CONFLICT(checksum, chunk_uuid) DO UPDATE SET content = excluded.content`,
		checksum, uuid, content)
	return err
}

// Chunks returns the stored content of the named chunks in the given order.
func (s *Store) Chunks(checksum string, uuids []string) ([]string, error) {
	out := make([]string, 0, len(uuids))
	for _, uuid := range uuids {
		var content string
		err := s.db.QueryRow(`SELECT content FROM chunk_uploads WHERE checksum = ? AND chunk_uuid = ?`, checksum, uuid).Scan(&content)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("missing chunk %s", uuid)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, content)
	}
	return out, nil
}

// DeleteChunks drops the assembled upload's parts.
func (s *Store) DeleteChunks(checksum string) error {
	_, err := s.db.Exec(`DELETE FROM chunk_uploads WHERE checksum = ?`, checksum)
	return err
}
