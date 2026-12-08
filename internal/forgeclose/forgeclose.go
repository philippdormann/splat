// Package forgeclose closes linked external issues after a Splat issue is
// resolved. Resolution writes a small durable job row (one per external
// link) and returns immediately; a single background worker then delivers
// the closures in bounded batches with a pause between calls. A forge being
// down, slow or refusing a request therefore never blocks the local status
// change, and a large backlog cannot flood the forge API.
package forgeclose

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/forge"
	"github.com/philippdormann/splat/internal/repolink"
)

const (
	defaultBatchSize   = 20
	defaultThrottle    = 200 * time.Millisecond
	defaultMaxAttempts = 3
	defaultRetryDelay  = 5 * time.Minute
	requestTimeout     = 15 * time.Second
	maxErrorChars      = 500
)

// errLinkMismatch means the project's repo no longer matches the stored
// link, so there is no credential pair that can close it. Retrying would
// never help; the job is failed immediately instead.
var errLinkMismatch = errors.New("linked repository changed")

// Queue stores pending closures and delivers them. The tunable fields are
// set to safe defaults by NewQueue and may be lowered in tests.
type Queue struct {
	db     *database.DB
	links  *repolink.Store
	client *forge.Client
	logger *slog.Logger
	audit  *audit.Store

	BatchSize   int
	Throttle    time.Duration
	MaxAttempts int
	RetryDelay  time.Duration
}

func NewQueue(db *database.DB, links *repolink.Store, logger *slog.Logger) *Queue {
	if logger == nil {
		logger = slog.Default()
	}
	return &Queue{
		db: db, links: links, client: forge.NewClient(), logger: logger, audit: audit.NewStore(db),
		BatchSize: defaultBatchSize, Throttle: defaultThrottle,
		MaxAttempts: defaultMaxAttempts, RetryDelay: defaultRetryDelay,
	}
}

// EnqueueIssue queues a closure for every external link on the issue. An
// issue without links (or one already deleted) needs no work.
func (q *Queue) EnqueueIssue(ctx context.Context, issueID int64) error {
	var projectID int64
	err := q.db.QueryRowContext(ctx, `SELECT project_id FROM issues WHERE id = ?`, issueID).Scan(&projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	links, err := q.links.Links(issueID)
	if err != nil {
		return err
	}
	return q.enqueueLinks(ctx, projectID, links)
}

// EnqueueIssues queues closures for a batch of issues. One bad issue does
// not stop the rest; the first error is returned for the caller to log.
func (q *Queue) EnqueueIssues(ctx context.Context, issueIDs []int64) error {
	var firstErr error
	for _, id := range issueIDs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := q.EnqueueIssue(ctx, id); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// enqueueLinks replaces any still-pending job for the same external issue,
// so double resolves and retries leave exactly one job. A later resolve
// after a reopen queues a fresh job because the earlier one is done.
func (q *Queue) enqueueLinks(ctx context.Context, projectID int64, links []repolink.Link) error {
	if len(links) == 0 {
		return nil
	}
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	for _, l := range links {
		if _, err := tx.ExecContext(ctx, `DELETE FROM forge_close_queue
			WHERE issue_id = ? AND provider = ? AND repo = ? AND number = ? AND status = 'pending'`,
			l.IssueID, l.Provider, l.Repo, l.Number); err != nil {
			tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO forge_close_queue
			(issue_id, project_id, provider, repo, number, status) VALUES (?, ?, ?, ?, ?, 'pending')`,
			l.IssueID, projectID, l.Provider, l.Repo, l.Number); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

type job struct {
	id        int64
	issueID   int64
	projectID int64
	number    int64
	provider  string
	repo      string
	attempts  int
}

// DrainOnce delivers at most BatchSize due jobs, with a pause between
// calls. Failures are recorded and retried with backoff; none are returned
// to the caller because forge errors must not affect issue state.
func (q *Queue) DrainOnce(ctx context.Context) (int, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT id, issue_id, project_id, provider, repo, number, attempts
		FROM forge_close_queue WHERE status = 'pending' AND next_attempt_at <= ? ORDER BY id LIMIT ?`,
		sortableNow(), q.batchSize())
	if err != nil {
		return 0, err
	}
	var jobs []job
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.id, &j.issueID, &j.projectID, &j.provider, &j.repo, &j.number, &j.attempts); err != nil {
			rows.Close()
			return 0, err
		}
		jobs = append(jobs, j)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}

	for i, j := range jobs {
		if i > 0 && q.Throttle > 0 {
			timer := time.NewTimer(q.Throttle)
			select {
			case <-ctx.Done():
				timer.Stop()
				return i, ctx.Err()
			case <-timer.C:
			}
		}
		if err := q.deliver(ctx, j); err != nil {
			q.retry(ctx, j, err)
			continue
		}
		q.done(ctx, j)
	}
	return len(jobs), nil
}

// Run drains the queue until ctx is cancelled. Pending jobs survive a
// restart, so an unclean shutdown cannot strand a closure forever.
func (q *Queue) Run(ctx context.Context, interval time.Duration) {
	if _, err := q.DrainOnce(ctx); err != nil {
		q.logger.Warn("forge close: initial drain", "error", err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := q.DrainOnce(ctx); err != nil {
				q.logger.Warn("forge close: drain queue", "error", err)
			}
		}
	}
}

func (q *Queue) deliver(ctx context.Context, j job) error {
	cfg, err := q.links.Config(j.projectID, "")
	if err != nil {
		return err
	}
	// A repo can be relinked between resolution and delivery. The stored
	// credentials are for a different repository now: do not close an
	// unrelated external issue with them.
	if cfg.Provider != j.provider || cfg.RepoSlug() != j.repo {
		return errLinkMismatch
	}
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return q.client.CloseIssue(callCtx, cfg, j.number)
}

func (q *Queue) done(ctx context.Context, j job) {
	if _, err := q.db.ExecContext(ctx, `UPDATE forge_close_queue SET status = 'done', updated_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339Nano), j.id); err != nil {
		q.logger.Warn("forge close: mark done", "error", err)
	}
	detail, _ := json.Marshal(map[string]any{
		"issue_id": j.issueID, "provider": j.provider, "repo": j.repo, "number": j.number,
	})
	if err := q.audit.Record(0, "system", audit.IssueForgeClosed, "issue",
		strconv.FormatInt(j.issueID, 10), string(detail), ""); err != nil {
		q.logger.Warn("forge close: audit", "error", err)
	}
}

func (q *Queue) retry(ctx context.Context, j job, cause error) {
	attempts := j.attempts + 1
	message := truncateError(cause.Error())
	now := time.Now().UTC()
	if attempts >= q.maxAttempts() || errors.Is(cause, errLinkMismatch) {
		if _, err := q.db.ExecContext(ctx, `UPDATE forge_close_queue
			SET status = 'failed', attempts = ?, last_error = ?, updated_at = ? WHERE id = ?`,
			attempts, message, now.Format(time.RFC3339Nano), j.id); err != nil {
			q.logger.Warn("forge close: mark failed", "error", err)
		}
		q.logger.Warn("forge close: giving up", "error", cause, "issue_id", j.issueID, "number", j.number)
		return
	}
	// RFC3339 (seconds) matches the sortable format used by the pending
	// query and the notification queue; a fractional suffix would sort
	// after a bare "Z" at the same second.
	next := now.Add(q.retryDelay() * time.Duration(attempts)).UTC().Format(time.RFC3339)
	if _, err := q.db.ExecContext(ctx, `UPDATE forge_close_queue
		SET attempts = ?, next_attempt_at = ?, last_error = ?, updated_at = ? WHERE id = ?`,
		attempts, next, message, now.Format(time.RFC3339Nano), j.id); err != nil {
		q.logger.Warn("forge close: schedule retry", "error", err)
	}
	q.logger.Warn("forge close: will retry", "error", cause, "issue_id", j.issueID, "attempt", attempts)
}

func (q *Queue) batchSize() int {
	if q.BatchSize <= 0 {
		return defaultBatchSize
	}
	return q.BatchSize
}

func (q *Queue) maxAttempts() int {
	if q.MaxAttempts <= 0 {
		return defaultMaxAttempts
	}
	return q.MaxAttempts
}

func (q *Queue) retryDelay() time.Duration {
	if q.RetryDelay <= 0 {
		return defaultRetryDelay
	}
	return q.RetryDelay
}

func sortableNow() string { return time.Now().UTC().Format(time.RFC3339) }

func truncateError(s string) string {
	if len(s) > maxErrorChars {
		return s[:maxErrorChars] + "…"
	}
	return s
}
