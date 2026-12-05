// Package repolink persists the repository integration: one linked forge
// repository per project plus the external issues created from (or
// tracked against) Splat issues. The forge APIs themselves live in
// internal/forge; this package is storage only.
package repolink

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/forge"
	"github.com/philippdormann/splat/internal/secretbox"
)

// templateKey is the instance_settings row holding the instance-wide issue
// template. One JSON blob keeps the four related values atomic on save.
const templateKey = "forge_issue_template"

// IssueTemplate is the instance-wide prefill for forge issues. AssigneeMap
// resolves a Splat username to a forge login when the mapping is known; an
// unknown username simply leaves the created issue unassigned.
type IssueTemplate struct {
	Labels      []string          `json:"labels"`
	TitlePrefix string            `json:"titlePrefix"`
	Footer      string            `json:"footer"`
	AssigneeMap map[string]string `json:"assigneeMap"`
}

// Normalize trims and deduplicates the template before it is stored or sent
// to a forge, so a stray space never creates a phantom label.
func (t IssueTemplate) Normalize() IssueTemplate {
	t.Labels = forge.NormalizeLabels(t.Labels)
	t.TitlePrefix = strings.TrimSpace(t.TitlePrefix)
	t.Footer = strings.TrimSpace(t.Footer)
	m := make(map[string]string, len(t.AssigneeMap))
	for splat, login := range t.AssigneeMap {
		splat, login = strings.TrimSpace(splat), strings.TrimSpace(login)
		if splat != "" && login != "" {
			m[splat] = login
		}
	}
	t.AssigneeMap = m
	return t
}

// GetTemplate returns the instance-wide template, with zero values when it
// has never been configured.
func (s *Store) GetTemplate() IssueTemplate {
	var raw string
	if err := s.db.QueryRow(`SELECT value FROM instance_settings WHERE key = ?`, templateKey).Scan(&raw); err != nil {
		return IssueTemplate{}.Normalize()
	}
	var t IssueTemplate
	if err := json.Unmarshal([]byte(raw), &t); err != nil {
		return IssueTemplate{}.Normalize()
	}
	return t.Normalize()
}

// SaveTemplate stores the instance-wide template.
func (s *Store) SaveTemplate(t IssueTemplate) error {
	raw, err := json.Marshal(t.Normalize())
	if err != nil {
		return err
	}
	if s.db.IsPostgres() {
		_, err = s.db.Exec(`INSERT INTO instance_settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, templateKey, string(raw))
	} else {
		_, err = s.db.Exec(`INSERT INTO instance_settings (key, value) VALUES (?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, templateKey, string(raw))
	}
	return err
}

type Store struct {
	db     *database.DB
	secret string // SPLAT_SESSION_SECRET; seals forge tokens at rest
}

func NewStore(db *database.DB, sessionSecret string) *Store {
	return &Store{db: db, secret: sessionSecret}
}

type Repo struct {
	ProjectID int64
	Provider  string
	BaseURL   string
	Owner     string
	Repo      string
	Branch    string
	HasToken  bool
	UpdatedAt string

	// Per-project template overrides. Blank prefix/footer inherit the
	// instance values; labels are appended to the instance labels.
	Labels      []string
	TitlePrefix string
	Footer      string
}

// RepoInput is the writable part of a linked repository, including its
// per-project template overrides. A blank Token keeps the stored secret.
type RepoInput struct {
	Provider    string
	BaseURL     string
	Owner       string
	Repo        string
	Branch      string
	Token       string
	Labels      []string
	TitlePrefix string
	Footer      string
}

// Get returns the linked repo, or nil when the project has none.
func (s *Store) Get(projectID int64) (*Repo, error) {
	var r Repo
	var token string
	var labelsJSON string
	err := s.db.QueryRow(`SELECT project_id, provider, base_url, owner, repo, branch, token, updated_at, labels, title_prefix, footer
		FROM project_repos WHERE project_id = ?`, projectID).
		Scan(&r.ProjectID, &r.Provider, &r.BaseURL, &r.Owner, &r.Repo, &r.Branch, &token, &r.UpdatedAt,
			&labelsJSON, &r.TitlePrefix, &r.Footer)
	if err != nil {
		if isNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	r.HasToken = token != ""
	if r.Branch == "" {
		r.Branch = "main"
	}
	_ = json.Unmarshal([]byte(labelsJSON), &r.Labels)
	return &r, nil
}

// Token returns the stored secret for API calls. Empty Token in input
// keeps the existing secret (lets the UI send "leave blank to keep").
func (s *Store) Token(projectID int64) (string, error) {
	var stored string
	if err := s.db.QueryRow(`SELECT token FROM project_repos WHERE project_id = ?`, projectID).Scan(&stored); err != nil {
		return "", err
	}
	return secretbox.Decrypt(s.secret, stored)
}

// Save upserts the linked repo. Validation (provider, owner/repo, token
// presence, base URL) mirrors forge.Config so bad configs fail fast here
// instead of at first use.
func (s *Store) Save(projectID int64, in RepoInput) (*Repo, error) {
	provider := strings.TrimSpace(in.Provider)
	owner := strings.TrimSpace(in.Owner)
	repo := strings.TrimSpace(in.Repo)
	token := in.Token
	if keep, err := s.keepToken(projectID, token); err != nil {
		return nil, err
	} else {
		token = keep
	}
	cfg := forge.Config{Provider: provider, BaseURL: in.BaseURL, Owner: owner, Repo: repo, Token: token}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	sealed, err := secretbox.Encrypt(s.secret, token)
	if err != nil {
		return nil, err
	}
	labels, _ := json.Marshal(forge.NormalizeLabels(in.Labels))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if s.db.IsPostgres() {
		branch := strings.TrimSpace(in.Branch)
		if branch == "" {
			branch = "main"
		}
		_, err := s.db.Exec(`INSERT INTO project_repos
			(project_id, provider, base_url, owner, repo, branch, token, updated_at, labels, title_prefix, footer)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id) DO UPDATE SET
				provider = EXCLUDED.provider, base_url = EXCLUDED.base_url,
				owner = EXCLUDED.owner, repo = EXCLUDED.repo, branch = EXCLUDED.branch,
				token = EXCLUDED.token, updated_at = EXCLUDED.updated_at,
				labels = EXCLUDED.labels, title_prefix = EXCLUDED.title_prefix, footer = EXCLUDED.footer`,
			projectID, provider, strings.TrimSpace(in.BaseURL), owner, repo, branch, sealed, now,
			string(labels), strings.TrimSpace(in.TitlePrefix), strings.TrimSpace(in.Footer))
		if err != nil {
			return nil, err
		}
	} else {
		branch := strings.TrimSpace(in.Branch)
		if branch == "" {
			branch = "main"
		}
		_, err := s.db.Exec(`INSERT INTO project_repos
			(project_id, provider, base_url, owner, repo, branch, token, updated_at, labels, title_prefix, footer)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id) DO UPDATE SET
				provider = excluded.provider, base_url = excluded.base_url,
				owner = excluded.owner, repo = excluded.repo, branch = excluded.branch,
				token = excluded.token, updated_at = excluded.updated_at,
				labels = excluded.labels, title_prefix = excluded.title_prefix, footer = excluded.footer`,
			projectID, provider, strings.TrimSpace(in.BaseURL), owner, repo, branch, sealed, now,
			string(labels), strings.TrimSpace(in.TitlePrefix), strings.TrimSpace(in.Footer))
		if err != nil {
			return nil, err
		}
	}
	return s.Get(projectID)
}

// keepToken resolves "blank means keep the stored secret" for updates.
func (s *Store) keepToken(projectID int64, token string) (string, error) {
	if strings.TrimSpace(token) != "" {
		return token, nil
	}
	existing, err := s.Token(projectID)
	if err != nil {
		if isNoRows(err) {
			return "", nil // Validate will reject the missing token
		}
		return "", err
	}
	return existing, nil
}

// Delete unlinks the repository. Issue links are kept: they are history,
// and the external issues still exist.
func (s *Store) Delete(projectID int64) error {
	_, err := s.db.Exec(`DELETE FROM project_repos WHERE project_id = ?`, projectID)
	return err
}

// Config hydrates a forge.Config for API calls (token included), merging the
// instance template with the project's overrides: labels join (instance
// first), while prefix and footer are replaced by a non-blank project value.
// assignee is a Splat username; it is mapped to a forge login through the
// instance template when one is configured, and ignored otherwise.
func (s *Store) Config(projectID int64, assignee string) (forge.Config, error) {
	var provider, baseURL, owner, repo, stored, labelsJSON, prefix, footer string
	if err := s.db.QueryRow(`SELECT provider, base_url, owner, repo, token, labels, title_prefix, footer
		FROM project_repos WHERE project_id = ?`, projectID).
		Scan(&provider, &baseURL, &owner, &repo, &stored, &labelsJSON, &prefix, &footer); err != nil {
		if isNoRows(err) {
			return forge.Config{}, errNoRepo
		}
		return forge.Config{}, err
	}
	token, err := secretbox.Decrypt(s.secret, stored)
	if err != nil {
		return forge.Config{}, err
	}
	var projectLabels []string
	_ = json.Unmarshal([]byte(labelsJSON), &projectLabels)
	tpl := s.GetTemplate()
	labels := forge.NormalizeLabels(append(append([]string{}, tpl.Labels...), projectLabels...))
	if strings.TrimSpace(prefix) == "" {
		prefix = tpl.TitlePrefix
	}
	if strings.TrimSpace(footer) == "" {
		footer = tpl.Footer
	}
	return forge.Config{
		Provider: provider, BaseURL: baseURL, Owner: owner, Repo: repo, Token: token,
		Labels: labels, TitlePrefix: prefix, Footer: footer,
		Assignee: tpl.AssigneeMap[strings.TrimSpace(assignee)],
	}, nil
}

// MigratePlaintextSecrets re-encrypts legacy plaintext forge tokens.
// Safe to run on every startup; returns rows sealed.
func (s *Store) MigratePlaintextSecrets() (int, error) {
	if s.secret == "" {
		return 0, errNoSecret()
	}
	rows, err := s.db.Query(`SELECT project_id, token FROM project_repos`)
	if err != nil {
		return 0, err
	}
	type pending struct {
		projectID int64
		token     string
	}
	var work []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.projectID, &p.token); err != nil {
			continue
		}
		work = append(work, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	sealed := 0
	for _, p := range work {
		if p.token == "" || secretbox.IsEncrypted(p.token) {
			continue
		}
		enc, err := secretbox.Encrypt(s.secret, p.token)
		if err != nil {
			return sealed, err
		}
		if _, err := s.db.Exec(`UPDATE project_repos SET token = ? WHERE project_id = ?`, enc, p.projectID); err != nil {
			return sealed, err
		}
		sealed++
	}
	return sealed, nil
}

type Link struct {
	ID        int64
	IssueID   int64
	Provider  string
	Repo      string
	Number    int64
	URL       string
	Title     string
	CreatedAt string
}

// Links lists a issue's external issues, oldest first.
func (s *Store) Links(issueID int64) ([]Link, error) {
	rows, err := s.db.Query(`SELECT id, issue_id, provider, repo, number, url, title, created_at
		FROM issue_links WHERE issue_id = ? ORDER BY id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		var l Link
		if err := rows.Scan(&l.ID, &l.IssueID, &l.Provider, &l.Repo, &l.Number, &l.URL, &l.Title, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AddLink records an external issue. Duplicates (same repo + number) are
// ignored so double-clicks and retries stay idempotent.
func (s *Store) AddLink(issueID int64, provider, repo string, number int64, url, title string) (Link, error) {
	var existing Link
	err := s.db.QueryRow(`SELECT id, issue_id, provider, repo, number, url, title, created_at
		FROM issue_links WHERE issue_id = ? AND provider = ? AND repo = ? AND number = ?`,
		issueID, provider, repo, number).
		Scan(&existing.ID, &existing.IssueID, &existing.Provider, &existing.Repo,
			&existing.Number, &existing.URL, &existing.Title, &existing.CreatedAt)
	if err == nil {
		return existing, nil
	}
	if !isNoRows(err) {
		return Link{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if s.db.IsPostgres() {
		var l Link
		err := s.db.QueryRow(`INSERT INTO issue_links
			(issue_id, provider, repo, number, url, title, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id, issue_id, provider, repo, number, url, title, created_at`,
			issueID, provider, repo, number, url, title, now).
			Scan(&l.ID, &l.IssueID, &l.Provider, &l.Repo, &l.Number, &l.URL, &l.Title, &l.CreatedAt)
		return l, err
	}
	res, err := s.db.Exec(`INSERT INTO issue_links
		(issue_id, provider, repo, number, url, title, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, issueID, provider, repo, number, url, title, now)
	if err != nil {
		return Link{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Link{}, err
	}
	return Link{ID: id, IssueID: issueID, Provider: provider, Repo: repo, Number: number, URL: url, Title: title, CreatedAt: now}, nil
}

// RemoveLink unlinks an external issue (scoped to the issue: one issue
// cannot unlink another's links). The external issue itself is untouched.
func (s *Store) RemoveLink(issueID, linkID int64) error {
	_, err := s.db.Exec(`DELETE FROM issue_links WHERE id = ? AND issue_id = ?`, linkID, issueID)
	return err
}
