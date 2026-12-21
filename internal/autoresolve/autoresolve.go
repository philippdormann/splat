// Package autoresolve resolves issues that have gone quiet. It is opt-in per
// project (auto_resolve_after_seconds, 0 = off) and runs alongside the other
// periodic sweepers in cmd/server. A plain resolve is used, so the next
// event regresses the issue just like a manual resolve without a release pin.
package autoresolve

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/database"
)

const schedulerKey = "auto_resolve"

// IssueCloser queues closure of external issue links after a resolve. The
// sweeper only enqueues: a forge failure is logged and never turns a
// successful local resolve into a failed sweep.
type IssueCloser interface {
	EnqueueIssue(ctx context.Context, issueID int64) error
}

type Sweeper struct {
	db     *database.DB
	logger *slog.Logger
	Closer IssueCloser // nil disables automatic external issue closure
}

func NewSweeper(db *database.DB, logger *slog.Logger) *Sweeper {
	return &Sweeper{db: db, logger: logger}
}

// Run sweeps once at startup and then on every tick, mirroring the retention
// sweeper. The interval controls how promptly a quiet issue is noticed, not
// the inactivity window itself (which is per project).
func (s *Sweeper) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	s.sweepOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sweepOnce(ctx)
		}
	}
}

func (s *Sweeper) sweepOnce(ctx context.Context) {
	started := time.Now().UTC()
	startedStr := started.Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO scheduler_state (key, last_started_at, last_status) VALUES (?, ?, 'running')
		ON CONFLICT(key) DO UPDATE SET last_started_at = excluded.last_started_at,
			last_status = 'running', last_finished_at = NULL, last_error = NULL`, schedulerKey, startedStr); err != nil {
		s.logger.Warn("auto-resolve: record sweep start", "error", err)
	}

	resolved, err := s.SweepNow(ctx, started)
	finished := time.Now().UTC().Format(time.RFC3339Nano)
	if err != nil {
		s.logger.Error("auto-resolve sweep", "error", err)
		_, _ = s.db.ExecContext(ctx, `UPDATE scheduler_state SET last_finished_at = ?, last_status = 'error', last_error = ? WHERE key = ?`,
			finished, err.Error(), schedulerKey)
		return
	}
	result, _ := json.Marshal(map[string]int64{"resolved": resolved})
	if _, err := s.db.ExecContext(ctx, `UPDATE scheduler_state SET last_finished_at = ?, last_status = 'ok', last_result_json = ?, last_error = NULL WHERE key = ?`,
		finished, string(result), schedulerKey); err != nil {
		s.logger.Warn("auto-resolve: record sweep result", "error", err)
	}
	if resolved > 0 {
		s.logger.Info("auto-resolved quiet issues", "count", resolved)
	}
}

// SweepNow resolves every unresolved issue whose project has a window
// configured and whose last event (and last manual reopen) is older than
// that window. now is injectable so the behavior is testable without
// sleeping for hours. One project's failure never aborts the whole sweep.
func (s *Sweeper) SweepNow(ctx context.Context, now time.Time) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, auto_resolve_after_seconds FROM projects WHERE auto_resolve_after_seconds > 0`)
	if err != nil {
		return 0, err
	}
	type project struct {
		id      int64
		seconds int
	}
	var projects []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.id, &p.seconds); err == nil {
			projects = append(projects, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	nowUTC := now.UTC()
	nowStr := nowUTC.Format(time.RFC3339Nano)
	var resolved int64
	var firstErr error
	for _, p := range projects {
		cutoff := nowUTC.Add(-time.Duration(p.seconds) * time.Second).Format(time.RFC3339Nano)
		candidates, err := s.candidates(ctx, p.id, cutoff)
		if err != nil {
			s.logger.Error("auto-resolve: list issues", "error", err, "project_id", p.id)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for _, id := range candidates {
			changed, err := s.resolveIssue(ctx, id, p.id, p.seconds, nowStr)
			if err != nil {
				s.logger.Error("auto-resolve: resolve issue", "error", err, "issue_id", id)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if changed {
				resolved++
				if s.Closer != nil {
					if err := s.Closer.EnqueueIssue(ctx, id); err != nil {
						s.logger.Warn("auto-resolve: queue external issue close", "error", err, "issue_id", id)
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return resolved, ctx.Err()
		default:
		}
	}
	return resolved, firstErr
}

// candidates picks issues with no recent activity. A manual reopen within
// the window is a deliberate human decision, so it suppresses resolution
// even though last_seen may be old. New events clear that marker in the
// ingest upsert, so real regressions are not blocked by a stale reopen.
func (s *Sweeper) candidates(ctx context.Context, projectID int64, cutoff string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM issues
		WHERE project_id = ? AND status = 'unresolved' AND last_seen < ?
		  AND (manually_reopened_at = '' OR manually_reopened_at < ?)
		ORDER BY id`, projectID, cutoff, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// resolveIssue applies a plain resolve plus its activity trail in one
// transaction. The status guard keeps a concurrent manual change from being
// overwritten; callers count only actual transitions.
func (s *Sweeper) resolveIssue(ctx context.Context, issueID, projectID int64, seconds int, nowStr string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	rollback := func(err error) (bool, error) {
		tx.Rollback()
		return false, err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE issues SET status = 'resolved', resolved_in_release = '', resolved_in_next_release = 0,
			resolved_at = ?, resolved_by = 'system',
			muted_until = '', muted_until_count = 0
		WHERE id = ? AND status = 'unresolved'`, nowStr, issueID)
	if err != nil {
		return rollback(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return rollback(nil)
	}

	body := fmt.Sprintf("Automatically resolved after %s without new events.", humanDuration(seconds))
	if _, err := tx.ExecContext(ctx, `INSERT INTO issue_notes (issue_id, body, created_at) VALUES (?, ?, ?)`, issueID, body, nowStr); err != nil {
		return rollback(err)
	}
	detail := fmt.Sprintf(`{"project_id":%d,"inactive_seconds":%d}`, projectID, seconds)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO audit_log (actor_user_id, actor_username, action, entity_type, entity_id, detail, ip)
		VALUES (0, 'system', ?, 'issue', ?, ?, '')`, audit.IssueAutoResolved, strconv.FormatInt(issueID, 10), detail); err != nil {
		return rollback(err)
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// humanDuration renders the window for the issue note. Configured values
// are whole minutes, so anything not a whole day reads naturally in hours.
func humanDuration(seconds int) string {
	if seconds >= 24*60*60 && seconds%(24*60*60) == 0 {
		return fmt.Sprintf("%dd", seconds/(24*60*60))
	}
	return fmt.Sprintf("%dh", seconds/(60*60))
}
