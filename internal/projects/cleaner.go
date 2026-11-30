package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/philippdormann/splat/internal/database"
)

// batchedTables hold the bulk of a project's data. Each is drained with a
// bounded DELETE ... WHERE pk IN (SELECT pk ... LIMIT ?) so no single statement
// holds a write lock over millions of rows. Children of these tables (events'
// FTS rows, issue notes/links, notification queue, spans) cascade away with
// their parent.
var batchedTables = []struct{ table, pk string }{
	{"events", "pk"},
	{"logs", "id"},
	{"transactions", "id"},
	{"spans", "id"},
	{"issues", "id"},
	{"source_maps", "id"},
}

// smallTables are bounded per project (one row per grant/rule/link/config or
// a few session rows), so a single DELETE each is fine. notification_rules
// cascades to notification_rule_integrations.
var smallTables = []string{
	"sdk_sessions",
	"sdk_session_buckets",
	"notification_rules",
	"api_keys",
	"project_members",
	"project_teams",
	"project_repos",
	"project_quotas",
	"project_retention_overrides",
}

const (
	defaultBatchSize = 500
	idlePollInterval = time.Second
)

// Cleaner drains the rows of projects that have been tombstoned by Delete.
// Every batch commits on its own, so a restart simply picks up the remaining
// rows: the deleting flag is the durable resume point.
type Cleaner struct {
	db        *database.DB
	logger    *slog.Logger
	batchSize int
}

func NewCleaner(db *database.DB, logger *slog.Logger) *Cleaner {
	return &Cleaner{db: db, logger: logger, batchSize: defaultBatchSize}
}

// Run processes pending deletions back to back, then waits for the next poll
// when there is nothing left. Stopping mid-project is safe; SweepOnce resumes.
func (c *Cleaner) Run(ctx context.Context) {
	ticker := time.NewTicker(idlePollInterval)
	defer ticker.Stop()
	for {
		pending, err := c.SweepOnce(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			c.logger.Error("project deletion sweep", "error", err)
		}
		// Wait when idle or on error; a hot loop on a broken DB helps nobody.
		if pending == 0 || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
}

// SweepOnce removes one bounded batch from every project pending deletion and
// reports how many projects still need work. A project is only dropped from
// the table once all of its data tables report no rows left.
func (c *Cleaner) SweepOnce(ctx context.Context) (pending int, err error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id FROM projects WHERE deleting = 1 ORDER BY id`)
	if err != nil {
		return 0, err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return len(ids), err
	}

	var firstErr error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return len(ids), err
		}
		done, err := c.deleteBatch(ctx, id)
		if err != nil {
			c.logger.Error("delete project rows", "error", err, "project_id", id)
			if firstErr == nil {
				firstErr = err
			}
			pending++
			continue
		}
		if !done {
			pending++
		}
	}
	return pending, firstErr
}

// deleteBatch removes at most batchSize rows (from the first bulk table that
// still has any), then the small tables on a later pass, and finally the
// project row itself. Stopping at the first non-empty table matters: deleting
// a parent such as issues cascades its children, so a single sweep must not
// also batch-delete those children. It returns true when the project is gone.
func (c *Cleaner) deleteBatch(ctx context.Context, id int64) (bool, error) {
	for _, t := range batchedTables {
		query := fmt.Sprintf(`DELETE FROM %s WHERE %s IN (SELECT %s FROM %s WHERE project_id = ? LIMIT ?)`, t.table, t.pk, t.pk, t.table)
		res, err := c.db.ExecContext(ctx, query, id, c.batchSize)
		if err != nil {
			return false, fmt.Errorf("delete %s for project %d: %w", t.table, id, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return false, nil
		}
	}

	for _, table := range smallTables {
		res, err := c.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE project_id = ?`, id)
		if err != nil {
			return false, fmt.Errorf("delete %s for project %d: %w", table, id, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return false, nil
		}
	}

	if _, err := c.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ? AND deleting = 1`, id); err != nil {
		return false, fmt.Errorf("delete project %d: %w", id, err)
	}
	return true, nil
}
