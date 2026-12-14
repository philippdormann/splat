package feedback

import (
	"database/sql"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

type Entry struct {
	ID                int64
	ProjectID         int64
	EventID           string
	AssociatedIssueID int64
	Name              string
	Email             string
	Message           string
	URL               string
	Environment       string
	CreatedAt         time.Time
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

func (s *Store) Insert(projectID int64, defaultEnv string, eventID, name, email, message, url, environment string, associatedIssueID int64) (int64, error) {
	if environment == "" {
		environment = defaultEnv
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	var err error
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`INSERT INTO feedback (project_id, event_id, associated_issue_id, name, email, message, url, environment, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			projectID, eventID, nullInt(associatedIssueID), name, email, message, url, environment, now).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.Exec(`INSERT INTO feedback (project_id, event_id, associated_issue_id, name, email, message, url, environment, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, eventID, nullInt(associatedIssueID), name, email, message, url, environment, now)
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	return id, err
}

func nullInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func (s *Store) List(projectID int64, limit int) ([]Entry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, project_id, event_id, COALESCE(associated_issue_id,0), name, email, message, url, environment, created_at
		FROM feedback WHERE project_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var created string
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.EventID, &e.AssociatedIssueID, &e.Name, &e.Email, &e.Message, &e.URL, &e.Environment, &created); err != nil {
			return nil, err
		}
		e.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, e)
	}
	return out, rows.Err()
}
