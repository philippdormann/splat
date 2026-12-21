// Package issues implements issue grouping: turning a stream of events into
// deduplicated, trackable issues.
package issues

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/philippdormann/splat/internal/database"
	"regexp"
	"strings"
	"time"
)

type Status string

const (
	StatusUnresolved Status = "unresolved"
	StatusResolved   Status = "resolved"
	StatusIgnored    Status = "ignored"
	StatusMuted      Status = "muted"
)

type Issue struct {
	ID             int64
	ProjectID      int64
	Fingerprint    string
	Title          string
	ExceptionType  string
	ExceptionValue string
	Culprit        string
	Level          string
	Status         Status
	EventCount     int64
	UserCount      int64
	FirstSeen      time.Time
	LastSeen       time.Time
	Environment    string
	Release        string
	// MutedUntil is set only while Status is muted; zero means an
	// indefinite mute. A new event past the timestamp unmutes the issue.
	MutedUntil time.Time
	// MutedCount holds the remaining suppressed occurrences of a
	// count-based mute ("mute the next N appearances"); 0 means no
	// countdown. Each new event decrements it, and the event reaching 0
	// unmutes the issue (reported as reopened, like a lapsed timed mute).
	MutedCount int64
	// ResolvedInRelease pins a resolve to the issue's release at resolve
	// time (see ResolveInNextRelease). Empty means a plain manual resolve.
	ResolvedInRelease string
	// ResolvedInNextRelease reports whether the pin came from a
	// resolve-in-next-release (pinned to the issue's then-current
	// release) as opposed to a named-release pin. It is the persisted
	// half of StatusDetails.InNextRelease; the pin string alone cannot
	// distinguish the two (and is empty when the issue had no release).
	ResolvedInNextRelease bool
	// ResolvedAt/ResolvedBy record when the issue entered its current
	// resolved state and who resolved it (a username, "api-key:<name>",
	// or "system"; empty when unknown or resolved before tracking). Both
	// clear whenever the issue leaves resolved (reopen, ignore, mute, or
	// a regressing occurrence).
	ResolvedAt time.Time
	ResolvedBy string
	// ReopenedCount tracks how many times a new occurrence flipped the
	// issue back to unresolved (regressions, lapsed mutes) - the
	// chronic-regressor signal shown during triage.
	ReopenedCount int64
	// LatestTraceID is the most recent trace id seen for this issue: the
	// trace context of the latest ingested event, the originating trace
	// of a detector-created issue (e.g. N+1), or a "Trace: <id>" suffix
	// parsed from the exception value at upsert time. Empty when none is
	// known. Exposed structurally so clients can call get_trace without
	// regexing ExceptionValue.
	LatestTraceID string
}

// traceIDInValueRE matches the "Trace: <id>" suffix the N+1 detector
// embeds in its issue message. The token must be at least 8 characters so
// ordinary prose ("Trace: not found") does not register as a trace id.
var traceIDInValueRE = regexp.MustCompile(`Trace:\s*([A-Za-z0-9][A-Za-z0-9_-]{7,127})`)

// TraceIDFromExceptionValue extracts a structured trace id from a
// free-text exception value, or "" when it carries none. The exception
// value itself is left unchanged for compatibility.
func TraceIDFromExceptionValue(value string) string {
	m := traceIDInValueRE.FindStringSubmatch(value)
	if m == nil {
		return ""
	}
	return strings.TrimRight(m[1], "-_")
}

// StatusDetails carries the Sentry-style resolution details used by the
// issue status and bulk endpoints. InNextRelease pins the resolve to the
// issue's current release; InRelease pins it to the named release. Both
// keys stay camelCase in JSON so Sentry clients can use them unchanged.
type StatusDetails struct {
	InNextRelease bool   `json:"inNextRelease"`
	InRelease     string `json:"inRelease"`
}

var ErrNotFound = errors.New("issue not found")

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

// UpsertResult tells the caller whether this event started a new issue or
// reopened a previously-resolved one, so the notification layer can decide
// whether to alert.
type UpsertResult struct {
	Issue    *Issue
	IsNew    bool
	Reopened bool
}

// Upsert groups one incoming event into an issue: creates a new issue on
// first occurrence of a fingerprint, otherwise bumps the existing issue's
// counters. A resolved issue that sees a new occurrence is reopened; an
// ignored issue stays ignored (that's the point of ignoring it). A muted
// issue stays muted - unless its mute expired, in which case the event
// unmutes it back to unresolved (reported as reopened so alert rules can
// fire on the renewed activity).
//
// On SQLite runs under BEGIN IMMEDIATE so concurrent ingestion requests
// serialize on SQLite's single writer instead of racing a read-then-write.
// On Postgres it uses a regular transaction with SELECT ... FOR UPDATE,
// letting Postgres row locking serialize the same race.
func (s *Store) Upsert(ctx context.Context, projectID int64, fingerprint string, title, excType, excValue, culprit, level, environment, release string, seenAt time.Time) (*UpsertResult, error) {
	s.registerRelease(ctx, projectID, release, seenAt)
	traceID := TraceIDFromExceptionValue(excValue)
	if s.db.IsPostgres() {
		return s.upsertPostgres(ctx, projectID, fingerprint, title, excType, excValue, culprit, level, environment, release, seenAt, traceID)
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	issue, err := s.upsertTx(ctx, conn, projectID, fingerprint, title, excType, excValue, culprit, level, environment, release, seenAt, traceID)
	if err != nil {
		conn.ExecContext(ctx, "ROLLBACK")
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	return issue, nil
}

// SetLatestTraceID records traceID as the issue's most recent trace id.
// Ingestion (from the event's trace context) and detectors (from the
// originating transaction) call it explicitly; Upsert additionally parses
// a "Trace: <id>" suffix from the exception value. An empty traceID is a
// no-op so a trace-less occurrence never erases a known one.
func (s *Store) SetLatestTraceID(issueID int64, traceID string) error {
	traceID = strings.TrimSpace(traceID)
	if traceID == "" || traceID == "-" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE issues SET latest_trace_id = ? WHERE id = ?`, traceID, issueID)
	return err
}

// muteExpired reports whether a mute timestamp has lapsed as of now. Empty
// or unparseable means an indefinite (or corrupt, fail-quiet) mute: never
// expires, the safe direction for a silencing feature.
func muteExpired(mutedUntil string, now time.Time) bool {
	if mutedUntil == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339Nano, mutedUntil)
	if err != nil {
		return false
	}
	return !until.After(now)
}

// nextStatus resolves the status transition for a new occurrence of an
// existing issue, shared by both upsert paths. laterRelease says whether the
// incoming event's release was registered after the release the issue was
// resolved in (and is false for an event with no release).
func nextStatus(status, mutedUntil string, mutedCount int64, resolvedInRelease string, resolvedInNextRelease bool, resolvedAt, resolvedBy string, seenAt time.Time, laterRelease bool) (newStatus string, mutedOut string, mutedCountOut int64, resolvedOut string, resolvedNextOut bool, resolvedAtOut, resolvedByOut string, reopened bool) {
	newStatus, mutedOut, mutedCountOut, resolvedOut, resolvedNextOut, resolvedAtOut, resolvedByOut = status, mutedUntil, mutedCount, resolvedInRelease, resolvedInNextRelease, resolvedAt, resolvedBy
	switch Status(status) {
	case StatusResolved:
		// Pinned resolve: only a later release reopens the issue. Events
		// from the same or an older release belong to a staggered rollout
		// and must not undo the fix. An event without a release never
		// reopens a pinned issue. Plain resolves (empty pin) keep the old
		// behavior and reopen on any occurrence.
		if resolvedInRelease == "" || laterRelease {
			newStatus = string(StatusUnresolved)
			resolvedOut = ""
			resolvedNextOut = false
			reopened = true
		}
	case StatusMuted:
		if muteExpired(mutedUntil, seenAt) {
			newStatus = string(StatusUnresolved)
			mutedOut = ""
			mutedCountOut = 0
			reopened = true
		} else if mutedCount > 0 {
			// Count-based mute: this appearance is still suppressed,
			// but the countdown reaching zero resurfaces the issue on
			// the crossing event itself.
			mutedCountOut = mutedCount - 1
			if mutedCountOut == 0 {
				newStatus = string(StatusUnresolved)
				reopened = true
			}
		}
	}
	// The next-release flag, resolved-at and resolved-by only describe a
	// resolved issue; any transition away from resolved clears them (the
	// pin string itself keeps its existing lifecycle).
	if newStatus != string(StatusResolved) {
		resolvedNextOut = false
		resolvedAtOut, resolvedByOut = "", ""
	}
	return newStatus, mutedOut, mutedCountOut, resolvedOut, resolvedNextOut, resolvedAtOut, resolvedByOut, reopened
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// registerRelease records when a release was first seen so later resolves
// can tell a staggered old build from a genuinely newer one. A failed
// registration must never fail ingestion.
func (s *Store) registerRelease(ctx context.Context, projectID int64, release string, seenAt time.Time) {
	if release == "" {
		return
	}
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO releases (project_id, release, first_seen) VALUES (?, ?, ?)
		ON CONFLICT(project_id, release) DO UPDATE SET first_seen = excluded.first_seen
		WHERE excluded.first_seen < releases.first_seen`,
		projectID, release, seenAt.UTC().Format(time.RFC3339Nano))
}

// laterRelease reports whether an occurrence in release should reopen an
// issue pinned to pinned. An event without a release never reopens a pinned
// issue, and an ordering failure keeps it resolved.
func (s *Store) laterRelease(projectID int64, pinned, release string, seenAt time.Time) bool {
	if pinned == "" || release == "" || release == pinned {
		return false
	}
	order, err := s.loadReleaseOrder(projectID)
	if err != nil {
		return false
	}
	return order.after(pinned, release, seenAt)
}

// upsertPostgres is the Postgres variant of Upsert: one transaction, row
// lock on the matching issue when it exists, INSERT ... RETURNING id when
// it does not.
func (s *Store) upsertPostgres(ctx context.Context, projectID int64, fingerprint, title, excType, excValue, culprit, level, environment, release string, seenAt time.Time, traceID string) (*UpsertResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	seenStr := seenAt.UTC().Format(time.RFC3339Nano)
	var id int64
	var status string
	var mutedUntil string
	var mutedCount int64
	var resolvedInRelease, resolvedAt, resolvedBy string
	var resolvedInNext int64
	err = tx.QueryRowContext(ctx, `SELECT id, status, muted_until, muted_until_count, resolved_in_release, resolved_in_next_release, resolved_at, resolved_by FROM issues WHERE project_id = ? AND fingerprint = ? FOR UPDATE`, projectID, fingerprint).Scan(&id, &status, &mutedUntil, &mutedCount, &resolvedInRelease, &resolvedInNext, &resolvedAt, &resolvedBy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var newID int64
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO issues (project_id, fingerprint, title, exception_type, exception_value, culprit, level, status, event_count, user_count, first_seen, last_seen, environment, release, latest_trace_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'unresolved', 1, 0, ?, ?, ?, ?, ?) RETURNING id`,
			projectID, fingerprint, title, excType, excValue, culprit, level, seenStr, seenStr, environment, release, traceID).Scan(&newID); err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("insert issue: %w", err)
		}
		row := tx.QueryRowContext(ctx, `SELECT `+selectCols+` FROM issues WHERE id = ?`, newID)
		issue, err := scan(row)
		if err != nil {
			tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return &UpsertResult{Issue: issue, IsNew: true}, nil
	case err != nil:
		tx.Rollback()
		return nil, fmt.Errorf("lookup issue: %w", err)
	}
	newStatus, mutedOut, mutedCountOut, resolvedOut, resolvedNextOut, resolvedAtOut, resolvedByOut, reopened := nextStatus(status, mutedUntil, mutedCount, resolvedInRelease, resolvedInNext != 0, resolvedAt, resolvedBy, seenAt, s.laterRelease(projectID, resolvedInRelease, release, seenAt))
	reopenedN := 0
	if reopened {
		reopenedN = 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE issues SET
			event_count = event_count + 1,
			last_seen = ?,
			status = ?,
			manually_reopened_at = '',
			muted_until = ?,
			muted_until_count = ?,
			resolved_in_release = ?,
			resolved_in_next_release = ?,
			resolved_at = ?,
			resolved_by = ?,
			reopened_count = reopened_count + ?,
			title = ?,
			exception_value = ?,
			culprit = ?,
			environment = ?,
			release = ?,
			latest_trace_id = CASE WHEN ? <> '' THEN ? ELSE latest_trace_id END
		WHERE id = ?`,
		seenStr, newStatus, mutedOut, mutedCountOut, resolvedOut, boolInt(resolvedNextOut), resolvedAtOut, resolvedByOut, reopenedN, title, excValue, culprit, environment, release, traceID, traceID, id); err != nil {
		tx.Rollback()
		return nil, fmt.Errorf("update issue: %w", err)
	}
	row := tx.QueryRowContext(ctx, `SELECT `+selectCols+` FROM issues WHERE id = ?`, id)
	issue, err := scan(row)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &UpsertResult{Issue: issue, IsNew: false, Reopened: reopened}, nil
}

func (s *Store) upsertTx(ctx context.Context, conn *database.Conn, projectID int64, fingerprint string, title, excType, excValue, culprit, level, environment, release string, seenAt time.Time, traceID string) (*UpsertResult, error) {
	var id int64
	var status string
	var mutedUntil string
	var mutedCount int64
	var resolvedInRelease, resolvedAt, resolvedBy string
	seenStr := seenAt.UTC().Format(time.RFC3339Nano)

	var resolvedInNext int64
	err := conn.QueryRowContext(ctx, `SELECT id, status, muted_until, muted_until_count, resolved_in_release, resolved_in_next_release, resolved_at, resolved_by FROM issues WHERE project_id = ? AND fingerprint = ?`, projectID, fingerprint).Scan(&id, &status, &mutedUntil, &mutedCount, &resolvedInRelease, &resolvedInNext, &resolvedAt, &resolvedBy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := conn.ExecContext(ctx, `
			INSERT INTO issues (project_id, fingerprint, title, exception_type, exception_value, culprit, level, status, event_count, user_count, first_seen, last_seen, environment, release, latest_trace_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'unresolved', 1, 0, ?, ?, ?, ?, ?)`,
			projectID, fingerprint, title, excType, excValue, culprit, level, seenStr, seenStr, environment, release, traceID)
		if err != nil {
			return nil, fmt.Errorf("insert issue: %w", err)
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return nil, err
		}
		issue, err := s.getTx(ctx, conn, newID)
		if err != nil {
			return nil, err
		}
		return &UpsertResult{Issue: issue, IsNew: true}, nil

	case err != nil:
		return nil, fmt.Errorf("lookup issue: %w", err)
	}

	newStatus, mutedOut, mutedCountOut, resolvedOut, resolvedNextOut, resolvedAtOut, resolvedByOut, reopened := nextStatus(status, mutedUntil, mutedCount, resolvedInRelease, resolvedInNext != 0, resolvedAt, resolvedBy, seenAt, s.laterRelease(projectID, resolvedInRelease, release, seenAt))

	reopenedN := 0
	if reopened {
		reopenedN = 1
	}
	_, err = conn.ExecContext(ctx, `
		UPDATE issues SET
			event_count = event_count + 1,
			last_seen = ?,
			status = ?,
			manually_reopened_at = '',
			muted_until = ?,
			muted_until_count = ?,
			resolved_in_release = ?,
			resolved_in_next_release = ?,
			resolved_at = ?,
			resolved_by = ?,
			reopened_count = reopened_count + ?,
			title = ?,
			exception_value = ?,
			culprit = ?,
			environment = ?,
			release = ?,
			latest_trace_id = CASE WHEN ? <> '' THEN ? ELSE latest_trace_id END
		WHERE id = ?`,
		seenStr, newStatus, mutedOut, mutedCountOut, resolvedOut, boolInt(resolvedNextOut), resolvedAtOut, resolvedByOut, reopenedN, title, excValue, culprit, environment, release, traceID, traceID, id)
	if err != nil {
		return nil, fmt.Errorf("update issue: %w", err)
	}

	issue, err := s.getTx(ctx, conn, id)
	if err != nil {
		return nil, err
	}
	return &UpsertResult{Issue: issue, IsNew: false, Reopened: reopened}, nil
}

const selectCols = `id, project_id, fingerprint, title, exception_type, exception_value, culprit, level, status, event_count, user_count, first_seen, last_seen, environment, release, muted_until, muted_until_count, resolved_in_release, reopened_count, resolved_in_next_release, latest_trace_id, resolved_at, resolved_by`

func scan(row interface{ Scan(...any) error }) (*Issue, error) {
	var iss Issue
	var firstSeen, lastSeen, status, mutedUntil, resolvedAt string
	var resolvedInNext int64
	if err := row.Scan(&iss.ID, &iss.ProjectID, &iss.Fingerprint, &iss.Title, &iss.ExceptionType, &iss.ExceptionValue,
		&iss.Culprit, &iss.Level, &status, &iss.EventCount, &iss.UserCount, &firstSeen, &lastSeen, &iss.Environment, &iss.Release, &mutedUntil, &iss.MutedCount, &iss.ResolvedInRelease, &iss.ReopenedCount, &resolvedInNext, &iss.LatestTraceID, &resolvedAt, &iss.ResolvedBy); err != nil {
		return nil, err
	}
	iss.ResolvedInNextRelease = resolvedInNext != 0
	iss.Status = Status(status)
	iss.FirstSeen, _ = time.Parse(time.RFC3339Nano, firstSeen)
	iss.LastSeen, _ = time.Parse(time.RFC3339Nano, lastSeen)
	if mutedUntil != "" {
		iss.MutedUntil, _ = time.Parse(time.RFC3339Nano, mutedUntil)
	}
	if resolvedAt != "" {
		iss.ResolvedAt, _ = time.Parse(time.RFC3339Nano, resolvedAt)
	}
	return &iss, nil
}

func (s *Store) getTx(ctx context.Context, conn *database.Conn, id int64) (*Issue, error) {
	row := conn.QueryRowContext(ctx, `SELECT `+selectCols+` FROM issues WHERE id = ?`, id)
	return scan(row)
}

func (s *Store) Get(id int64) (*Issue, error) {
	row := s.db.QueryRow(`SELECT `+selectCols+` FROM issues WHERE id = ?`, id)
	iss, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return iss, err
}

type ListFilter struct {
	ProjectID   int64   // 0 = all projects (or all of ProjectIDs when set)
	ProjectIDs  []int64 // optional scope: member sessions pass their grants
	Environment string
	Status      Status // "" = any
	// Release filters on the issue's last-seen release: the release column
	// is rewritten by every occurrence, so this is the release of the most
	// recent event (the same value Get returns as Issue.Release), not any
	// release the issue was ever seen in. "" = any.
	Release string
	Query   string // substring match against title/exception_type
	Limit   int
	Offset  int
	OrderBy string // "last_seen" (default), "event_count", "first_seen"
}

func (s *Store) List(f ListFilter) ([]*Issue, int, error) {
	where := "WHERE 1=1"
	var args []any
	if f.ProjectID != 0 {
		where += " AND project_id = ?"
		args = append(args, f.ProjectID)
	} else if len(f.ProjectIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(f.ProjectIDs)), ",")
		where += " AND project_id IN (" + placeholders + ")"
		for _, id := range f.ProjectIDs {
			args = append(args, id)
		}
	}
	if f.Environment != "" {
		where += " AND environment = ?"
		args = append(args, f.Environment)
	}
	if f.Status != "" {
		where += " AND status = ?"
		args = append(args, f.Status)
	}
	if f.Release != "" {
		where += " AND release = ?"
		args = append(args, f.Release)
	}
	if f.Query != "" {
		where += " AND (title LIKE ? OR exception_type LIKE ?)"
		like := "%" + f.Query + "%"
		args = append(args, like, like)
	}

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM issues `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	order := "last_seen DESC"
	switch f.OrderBy {
	case "event_count":
		order = "event_count DESC"
	case "first_seen":
		order = "first_seen DESC"
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	query := fmt.Sprintf(`SELECT %s FROM issues %s ORDER BY %s LIMIT ? OFFSET ?`, selectCols, where, order)
	args = append(args, limit, f.Offset)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := []*Issue{}
	for rows.Next() {
		iss, err := scan(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, iss)
	}
	return out, total, rows.Err()
}

// NewSince lists issues first seen at or after `since` (and before `until`
// when non-nil), biggest by lifetime event count first. Release pages use
// it to answer "what broke in this release": the window runs from the
// release's first sighting until the next-newer release appears.
func (s *Store) NewSince(projectID int64, since time.Time, until *time.Time, limit int) ([]*Issue, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	where := "WHERE project_id = ? AND first_seen >= ?"
	args := []any{projectID, since.UTC().Format(time.RFC3339Nano)}
	if until != nil {
		where += " AND first_seen < ?"
		args = append(args, until.UTC().Format(time.RFC3339Nano))
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT `+selectCols+` FROM issues `+where+` ORDER BY event_count DESC, last_seen DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Issue{}
	for rows.Next() {
		iss, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, iss)
	}
	return out, rows.Err()
}

// sparklineBucketIndex maps an epoch hour to a sparkline slot: index 23 is
// the current (partial) hour, index 0 is 23 hours ago. Hours outside the
// last 24 clock hours (older events, or future-dated ones from skewed
// client clocks) report ok=false so the caller drops them.
func sparklineBucketIndex(bucketHour, currentHour int64) (int, bool) {
	idx := 23 - (currentHour - bucketHour)
	if idx < 0 || idx > 23 {
		return 0, false
	}
	return int(idx), true
}

// Sparkline24h returns, per issue id, 24 hourly event counts covering the
// last 24 clock hours (oldest hour first, zero-filled where an hour had no
// events) - one batched query for however many issues are on the current
// page, rather than one query per row.
//
// Buckets are epoch hours (Unix seconds / 3600), computed in SQL and mapped
// to slots in Go. The previous version compared hour-label strings produced
// by the database against labels formatted from time.Now().UTC() in Go; on
// Postgres, to_char on a timestamptz renders in the session timezone, so
// with a non-UTC database timezone the current hour's label fell outside
// the Go map and every just-seen issue rendered as 24 zero buckets. Epoch
// hours are absolute on both backends, so no label formatting is involved.
func (s *Store) Sparkline24h(ids []int64) (map[int64][]int64, error) {
	out := make(map[int64][]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	for _, id := range ids {
		out[id] = make([]int64, 24)
	}

	now := time.Now().UTC()
	currentHour := now.Unix() / 3600
	// Query a little wider than the visible window (and absorb any
	// text-comparison fuzz at the boundary); sparklineBucketIndex drops
	// buckets outside the last 24 clock hours.
	since := now.Add(-25 * time.Hour)

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, since.Format(time.RFC3339Nano))

	bucketExpr := `CAST(strftime('%s', timestamp) AS INTEGER) / 3600`
	if s.db.IsPostgres() {
		bucketExpr = `CAST(FLOOR(EXTRACT(EPOCH FROM timestamp::timestamptz) / 3600) AS BIGINT)`
	}
	query := fmt.Sprintf(`
		SELECT issue_id, %s AS bucket, COUNT(*)
		FROM events WHERE issue_id IN (%s) AND timestamp >= ?
		GROUP BY issue_id, bucket`, bucketExpr, placeholders)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var issueID int64
		var bucketHour sql.NullInt64
		var count int64
		if err := rows.Scan(&issueID, &bucketHour, &count); err != nil {
			return nil, err
		}
		if !bucketHour.Valid {
			continue
		}
		if idx, ok := sparklineBucketIndex(bucketHour.Int64, currentHour); ok {
			if counts, ok := out[issueID]; ok {
				counts[idx] = count
			}
		}
	}
	return out, rows.Err()
}

func (s *Store) SetStatus(id int64, status Status) error {
	return s.SetStatusBy(id, status, "")
}

// SetStatusBy is SetStatus with the resolver recorded on a resolve:
// resolvedBy is a denormalized display name (username, "api-key:<name>",
// "system", or "" when unknown). Any transition out of resolved clears
// resolved_at/resolved_by along with the release pin.
func (s *Store) SetStatusBy(id int64, status Status, resolvedBy string) error {
	if status == StatusMuted {
		return s.SetMuted(id, time.Time{}, 0)
	}
	// Leaving muted clears the mute timestamp and any countdown; resolving
	// plainly clears any release pin (see ResolveInNextRelease). Any other
	// transition leaves the rest alone. A manual reopen is timestamped so
	// the auto-resolver can leave a freshly triaged issue alone for one
	// inactivity window; ingested events clear the marker instead.
	q := `UPDATE issues SET status = ?, muted_until = '', muted_until_count = 0, resolved_in_release = '', resolved_in_next_release = 0`
	args := []any{status}
	if status == StatusResolved {
		q += `, resolved_at = ?, resolved_by = ?`
		args = append(args, time.Now().UTC().Format(time.RFC3339Nano), strings.TrimSpace(resolvedBy))
	} else {
		q += `, resolved_at = '', resolved_by = ''`
	}
	if status == StatusUnresolved {
		q += `, manually_reopened_at = ?`
		args = append(args, time.Now().UTC().Format(time.RFC3339Nano))
	}
	_, err := s.db.Exec(q+` WHERE id = ?`, append(args, id)...)
	return err
}

// ResolveInRelease resolves an issue pinned to release. An empty release
// pins it to the issue's current release (resolve in next release). Only a
// later release reopens it; issues with no release recorded behave like a
// plain resolve.
func (s *Store) ResolveInRelease(id int64, release string) error {
	return s.ResolveInReleaseBy(id, release, "")
}

// ResolveInReleaseBy is ResolveInRelease with the resolver recorded, see
// SetStatusBy.
func (s *Store) ResolveInReleaseBy(id int64, release, resolvedBy string) error {
	issue, err := s.Get(id)
	if err != nil {
		return err
	}
	// An empty release is the resolve-in-next-release form: pin to the
	// issue's current release and remember that it came from
	// inNextRelease, so the pin kind survives even when the issue has
	// no release recorded (pin string empty, indistinguishable otherwise).
	inNextRelease := release == ""
	if inNextRelease {
		release = issue.Release
	}
	_, err = s.db.Exec(`UPDATE issues SET status = 'resolved', muted_until = '', muted_until_count = 0, resolved_in_release = ?, resolved_in_next_release = ?, resolved_at = ?, resolved_by = ? WHERE id = ?`,
		release, boolInt(inNextRelease), time.Now().UTC().Format(time.RFC3339Nano), strings.TrimSpace(resolvedBy), id)
	return err
}

func (s *Store) ResolveInNextRelease(id int64) error { return s.ResolveInRelease(id, "") }

// SetMuted mutes an issue: either until a timestamp (zero = forever),
// for the next count appearances (count > 0, timestamp ignored), or
// forever when both are zero.
func (s *Store) SetMuted(id int64, until time.Time, count int64) error {
	mutedUntil := ""
	if !until.IsZero() {
		mutedUntil = until.UTC().Format(time.RFC3339Nano)
	}
	if count < 0 {
		count = 0
	}
	_, err := s.db.Exec(`UPDATE issues SET status = 'muted', muted_until = ?, muted_until_count = ?, resolved_in_next_release = 0, resolved_at = '', resolved_by = '' WHERE id = ?`, mutedUntil, count, id)
	return err
}

func (s *Store) BulkSetStatus(ids []int64, status Status) error {
	return s.BulkSetStatusBy(ids, status, "")
}

// BulkSetStatusBy is BulkSetStatus with the resolver recorded on a
// resolve, see SetStatusBy.
func (s *Store) BulkSetStatusBy(ids []int64, status Status, resolvedBy string) error {
	return s.bulkSet(ids, status, "", 0, resolvedBy)
}

// BulkSetMuted mutes every issue, optionally until a timestamp (zero =
// forever) or for the next count appearances (timestamp ignored).
func (s *Store) BulkSetMuted(ids []int64, until time.Time, count int64) error {
	mutedUntil := ""
	if !until.IsZero() {
		mutedUntil = until.UTC().Format(time.RFC3339Nano)
	}
	if count < 0 {
		count = 0
	}
	return s.bulkSet(ids, StatusMuted, mutedUntil, count, "")
}

// BulkResolveInRelease resolves issues pinned to release; an empty release
// pins each issue to its own current release.
func (s *Store) BulkResolveInRelease(ids []int64, release string) error {
	return s.BulkResolveInReleaseBy(ids, release, "")
}

// BulkResolveInReleaseBy is BulkResolveInRelease with the resolver
// recorded, see SetStatusBy.
func (s *Store) BulkResolveInReleaseBy(ids []int64, release, resolvedBy string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE issues SET status = 'resolved', muted_until = '', muted_until_count = 0, resolved_in_release = ?, resolved_in_next_release = ?, resolved_at = ?, resolved_by = ? WHERE id = ?`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	resolvedAt := time.Now().UTC().Format(time.RFC3339Nano)
	for _, id := range ids {
		pin := release
		if pin == "" {
			if err := tx.QueryRow(`SELECT release FROM issues WHERE id = ?`, id).Scan(&pin); err != nil {
				tx.Rollback()
				return err
			}
		}
		if _, err := stmt.Exec(pin, boolInt(release == ""), resolvedAt, strings.TrimSpace(resolvedBy), id); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) bulkSet(ids []int64, status Status, mutedUntil string, mutedCount int64, resolvedBy string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	// Any bulk transition clears a possibly lingering mute timestamp,
	// countdown, or release pin, then applies the new mute parameters.
	q := `UPDATE issues SET status = ?, muted_until = ?, muted_until_count = ?, resolved_in_release = '', resolved_in_next_release = 0`
	args := []any{status, mutedUntil, mutedCount}
	if status == StatusResolved {
		q += `, resolved_at = ?, resolved_by = ?`
		args = append(args, time.Now().UTC().Format(time.RFC3339Nano), strings.TrimSpace(resolvedBy))
	} else {
		q += `, resolved_at = '', resolved_by = ''`
	}
	if status == StatusUnresolved {
		q += `, manually_reopened_at = ?`
		args = append(args, time.Now().UTC().Format(time.RFC3339Nano))
	}
	stmt, err := tx.Prepare(q + ` WHERE id = ?`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, id := range ids {
		if _, err := stmt.Exec(append(args, id)...); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// Merge folds loserIDs into winnerID: events, notes and external links
// move over, counters are recomputed from the moved events, then the
// losers are deleted (cascades clean up anything left behind). All IDs
// must belong to one project; the winner's status, title and
// mute/resolve state are kept. Fingerprints are NOT merged, so a future
// event matching a loser's fingerprint opens a fresh issue.
func (s *Store) Merge(winnerID int64, loserIDs []int64) (*Issue, error) {
	if len(loserIDs) == 0 || len(loserIDs) > 20 {
		return nil, fmt.Errorf("merge needs 1-20 losers")
	}
	winner, err := s.Get(winnerID)
	if err != nil {
		return nil, err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(loserIDs)), ",")
	loserArgs := make([]any, 0, len(loserIDs))
	for _, id := range loserIDs {
		if id == winnerID {
			return nil, fmt.Errorf("cannot merge an issue into itself")
		}
		loserArgs = append(loserArgs, id)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	rollback := func(err error) (*Issue, error) {
		tx.Rollback()
		return nil, err
	}
	var userBump int64
	for _, id := range loserIDs {
		var projectID int64
		var userCount int64
		if err := tx.QueryRow(`SELECT project_id, user_count FROM issues WHERE id = ?`, id).Scan(&projectID, &userCount); err != nil {
			return rollback(ErrNotFound)
		}
		if projectID != winner.ProjectID {
			return rollback(fmt.Errorf("cross-project merge"))
		}
		userBump += userCount
	}
	move := func(table string) error {
		q := fmt.Sprintf(`UPDATE %s SET issue_id = ? WHERE issue_id IN (%s)`, table, placeholders)
		_, err := tx.Exec(q, append([]any{winnerID}, loserArgs...)...)
		return err
	}
	for _, table := range []string{"events", "issue_notes", "issue_links"} {
		if err := move(table); err != nil {
			return rollback(err)
		}
	}
	if _, err := tx.Exec(`
		UPDATE issues SET
			event_count = (SELECT COUNT(*) FROM events WHERE issue_id = ?),
			user_count = user_count + ?,
			first_seen = COALESCE((SELECT MIN(timestamp) FROM events WHERE issue_id = ?), first_seen),
			last_seen = COALESCE((SELECT MAX(timestamp) FROM events WHERE issue_id = ?), last_seen)
		WHERE id = ?`,
		winnerID, userBump, winnerID, winnerID, winnerID); err != nil {
		return rollback(err)
	}
	q := fmt.Sprintf(`DELETE FROM issues WHERE id IN (%s)`, placeholders)
	if _, err := tx.Exec(q, loserArgs...); err != nil {
		return rollback(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(winnerID)
}

// MaxNoteBytes caps a note at 10 KiB of text - generous for an operator
// memo, small enough that notes can't bloat the database.
const MaxNoteBytes = 10 << 10

type Note struct {
	ID        int64
	IssueID   int64
	Body      string
	CreatedAt time.Time
}

var ErrEmptyNote = errors.New("note body is required")
var ErrNoteTooLarge = errors.New("note exceeds 10 KiB")

func (s *Store) Notes(issueID int64) ([]Note, error) {
	rows, err := s.db.Query(`SELECT id, issue_id, body, created_at FROM issue_notes WHERE issue_id = ? ORDER BY id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Note{}
	for rows.Next() {
		var n Note
		var created string
		if err := rows.Scan(&n.ID, &n.IssueID, &n.Body, &created); err != nil {
			return nil, err
		}
		n.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) AddNote(issueID int64, body string) (Note, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return Note{}, ErrEmptyNote
	}
	if len(body) > MaxNoteBytes {
		return Note{}, ErrNoteTooLarge
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if s.db.IsPostgres() {
		var n Note
		var created string
		err := s.db.QueryRow(`INSERT INTO issue_notes (issue_id, body, created_at) VALUES (?, ?, ?) RETURNING id, issue_id, body, created_at`,
			issueID, body, now).Scan(&n.ID, &n.IssueID, &n.Body, &created)
		if err != nil {
			return Note{}, err
		}
		n.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		return n, nil
	}
	res, err := s.db.Exec(`INSERT INTO issue_notes (issue_id, body, created_at) VALUES (?, ?, ?)`, issueID, body, now)
	if err != nil {
		return Note{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Note{}, err
	}
	return Note{ID: id, IssueID: issueID, Body: body, CreatedAt: time.Now().UTC()}, nil
}

func (s *Store) DeleteNote(issueID, noteID int64) error {
	_, err := s.db.Exec(`DELETE FROM issue_notes WHERE id = ? AND issue_id = ?`, noteID, issueID)
	return err
}
