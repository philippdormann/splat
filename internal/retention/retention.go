// Package retention deletes old individual events in small batches so
// ingestion is never blocked by a long-running cleanup transaction. Issue
// summaries (title, counts, first/last seen) live in a separate table and
// are never touched here - only the raw events backing them age out.
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/traces"
)

const batchSize = 500

type Sweeper struct {
	db     *database.DB
	logger *slog.Logger
}

func NewSweeper(db *database.DB, logger *slog.Logger) *Sweeper {
	return &Sweeper{db: db, logger: logger}
}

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
	deleted, _, err := s.SweepNow(ctx)
	if err != nil {
		s.logger.Error("retention sweep", "error", err)
		return
	}
	if deleted > 0 {
		s.logger.Info("retention sweep deleted events", "count", deleted)
	}
}

// SweepNow deletes expired events once across all projects and reports how
// many rows went away per project. It is the same bounded-batch loop the
// background worker runs, exposed so the storage API can offer a "clean up
// now" button with honest feedback.
func (s *Sweeper) SweepNow(ctx context.Context) (deleted int64, byProject map[int64]int64, err error) {
	byProject = map[int64]int64{}
	var firstErr error
	rows, err := s.db.QueryContext(ctx, `SELECT id, retention_days FROM projects WHERE retention_days > 0 AND deleting = 0`)
	if err != nil {
		s.logger.Error("retention: list projects", "error", err)
		return 0, byProject, err
	}
	type project struct {
		id   int64
		days int
	}
	var projects []project
	for rows.Next() {
		var p project
		if err := rows.Scan(&p.id, &p.days); err == nil {
			projects = append(projects, p)
		}
	}
	rows.Close()

	traceStore := traces.NewStore(s.db)
	for _, p := range projects {
		cutoffTime := time.Now().AddDate(0, 0, -p.days).UTC()
		cutoff := cutoffTime.Format(time.RFC3339Nano)
		for {
			res, err := s.db.ExecContext(ctx, `
				DELETE FROM events WHERE pk IN (
					SELECT pk FROM events WHERE project_id = ? AND timestamp < ? LIMIT ?
				)`, p.id, cutoff, batchSize)
			if err != nil {
				// One project's failure must not abort the whole sweep;
				// remember it, log it, move on to the next project.
				s.logger.Error("retention: delete batch", "error", err, "project_id", p.id)
				if firstErr == nil {
					firstErr = err
				}
				break
			}
			n, _ := res.RowsAffected()
			deleted += n
			byProject[p.id] += n
			if n < batchSize {
				break
			}
			select {
			case <-ctx.Done():
				return deleted, byProject, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
		}
		// Logs and traces honor the same per-project window: they are
		// telemetry, not history, and would otherwise grow unbounded while
		// events age out. Spans cascade from their transaction's FK.
		// Failures here are logged but never fail the sweep: events are
		// the load-bearing table.
		if n, err := s.deleteBatches(ctx, `DELETE FROM logs WHERE id IN (
				SELECT id FROM logs WHERE project_id = ? AND timestamp < ? LIMIT ?
			)`, p.id, cutoff, batchSize); err != nil {
			s.logger.Error("retention: delete logs", "error", err, "project_id", p.id)
		} else if n > 0 {
			deleted += n
			byProject[p.id] += n
		}
		if n, err := s.deleteBatches(ctx, `DELETE FROM transactions WHERE id IN (
				SELECT id FROM transactions WHERE project_id = ? AND timestamp < ? LIMIT ?
			)`, p.id, cutoff, batchSize); err != nil {
			s.logger.Error("retention: delete transactions", "error", err, "project_id", p.id)
		} else if n > 0 {
			deleted += n
			byProject[p.id] += n
		}
		if n, err := s.deleteBatches(ctx, `DELETE FROM trace_metrics WHERE id IN (
				SELECT id FROM trace_metrics WHERE project_id = ? AND timestamp < ? LIMIT ?
			)`, p.id, cutoff, batchSize); err != nil {
			s.logger.Error("retention: delete trace metrics", "error", err, "project_id", p.id)
		} else if n > 0 {
			deleted += n
			byProject[p.id] += n
		}
		// Rollup hours covering only deleted samples go with them.
		hourCutoff := cutoffTime.Truncate(time.Hour).Format("2006-01-02T15:04:05Z")
		if _, err := s.deleteBatches(ctx, `DELETE FROM trace_metric_rollups WHERE (project_id, bucket) IN (
				SELECT project_id, bucket FROM trace_metric_rollups WHERE project_id = ? AND bucket < ? LIMIT ?
			)`, p.id, hourCutoff, batchSize); err != nil {
			s.logger.Error("retention: delete metric rollups", "error", err, "project_id", p.id)
		}
		// Query rollups summarize the spans just deleted; sweep them with
		// the same cutoff so they never outlive their traces.
		if err := traceStore.SweepQueryRollups(p.id, cutoffTime); err != nil {
			s.logger.Error("retention: delete query rollups", "error", err, "project_id", p.id)
		}
		// Spans cascade from their transactions; shared descriptions with
		// no remaining span are dead weight and must not accumulate.
		if _, err := s.deleteBatches(ctx, `DELETE FROM span_descriptions WHERE id IN (
				SELECT id FROM span_descriptions WHERE project_id = ?
				AND NOT EXISTS (SELECT 1 FROM spans WHERE spans.description_id = span_descriptions.id) LIMIT ?
			)`, p.id, batchSize); err != nil {
			s.logger.Error("retention: delete unused span descriptions", "error", err, "project_id", p.id)
		}
	}
	// Only legacy databases (no auto-vacuum) are unaffected; on new ones
	// this returns the pages deleted above to disk without a full rewrite.
	if err := s.db.ReleaseFreedPages(ctx); err != nil {
		s.logger.Warn("retention: release freed pages", "error", err)
	}
	return deleted, byProject, firstErr
}

// deleteBatches runs a pk-IN (SELECT ... LIMIT ?) delete until a batch
// comes back short, yielding briefly between batches so ingestion is
// never starved by one long cleanup.
func (s *Sweeper) deleteBatches(ctx context.Context, query string, args ...any) (int64, error) {
	var total int64
	for {
		res, err := s.db.ExecContext(ctx, query, args...)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < batchSize {
			return total, nil
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
