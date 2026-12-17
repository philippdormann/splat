// Package tracmetrics stores the application metrics SDKs send as
// envelope items with {"type":"trace_metric"}: one row per sample plus
// hourly rollups, so the overview and ungrouped charts aggregate without
// scanning every sample. Grouped, attribute-filtered and percentile
// reads scan the samples of the one metric inside its window (bounded
// by the project/name/type/unit/time index and a scan cap). It also
// owns metric monitors: threshold rules over a metric aggregate whose
// breach opens an ordinary issue, like the cron and N+1 detectors.
package tracmetrics

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

type Store struct {
	db     *database.DB
	alerts Alerts
}

func NewStore(db *database.DB) *Store { return &Store{db: db} }

// NewStoreWithAlerts wires the stores a breaching monitor needs to open
// issues and notify through the normal alert rules (see monitors.go).
func NewStoreWithAlerts(db *database.DB, alerts Alerts) *Store {
	return &Store{db: db, alerts: alerts}
}

var ErrNotFound = errors.New("not found")

// MaxBatch caps stored samples per envelope item, like the logs store.
const MaxBatch = 1000

// MaxScanSamples caps how many sample rows one grouped/filtered/
// percentile read loads into memory. Past the cap the answer is built
// from the most recent MaxScanSamples rows of the window and flagged
// sampled, mirroring the traces latency percentiles.
const MaxScanSamples = 200000

// maxPastWindow is how far back a sample may be dated and still store:
// Relay rejects samples older than the retention horizon; our longest
// read window is 90 days.
const maxPastWindow = 90 * 24 * time.Hour

// Sample is one stored metric sample.
type Sample struct {
	ID          int64
	ProjectID   int64
	Name        string
	Type        string
	Unit        string
	Value       float64
	Weight      float64
	TraceID     string
	SpanID      string
	Environment string
	Release     string
	Attributes  string // flat JSON object
	Timestamp   time.Time
}

// InsertBatch persists one parsed trace_metric batch and updates the
// hourly rollups for the rows actually inserted. dedupePrefix (empty =
// no dedupe) makes retried envelopes idempotent. It returns how many
// samples were stored and how many were dropped (stale, past the
// batch cap, or otherwise unusable) so ingestion can count them.
func (s *Store) InsertBatch(projectID int64, defaultEnv string, batch *sentryprotocol.TraceMetricBatch, dedupePrefix string) (stored, dropped int, err error) {
	if batch == nil || len(batch.Items) == 0 {
		return 0, 0, nil
	}
	items := batch.Items
	if len(items) > MaxBatch {
		dropped += len(items) - MaxBatch
		items = items[:MaxBatch]
	}
	now := time.Now().UTC()
	oldest := now.Add(-maxPastWindow)

	type rollupKey struct{ name, typ, unit, env, bucket string }
	rollups := map[rollupKey]*rollupPartial{}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, dropped, err
	}
	stmt, err := tx.Prepare(`INSERT INTO trace_metrics
		(project_id, name, metric_type, unit, value, weight, trace_id, span_id, environment, release, attributes_json, timestamp, received_at, dedupe_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`)
	if err != nil {
		tx.Rollback()
		return 0, dropped, err
	}
	defer stmt.Close()

	clamp := sentryprotocol.Clamp
	for i, rec := range items {
		ts, ok := sentryprotocol.ParseFlexibleTimestamp(rec.Timestamp)
		if !ok || ts.Before(oldest) || !ts.After(time.Unix(0, 0).UTC()) {
			dropped++
			continue
		}
		if rec.Value == nil || !sentryprotocol.ValidMetricType(rec.Type) {
			dropped++
			continue
		}
		attrs := strings.TrimSpace(string(rec.Attributes))
		if attrs == "" || attrs == "null" || len(attrs) > 8<<10 {
			attrs = "{}"
		}
		release, env := attrHints(rec.Attributes)
		if env == "" {
			env = defaultEnv
		}
		var dedupeKey any
		if dedupePrefix != "" {
			dedupeKey = dedupePrefix + ":" + strconv.Itoa(i)
		}
		res, err := stmt.Exec(projectID,
			clamp(rec.Name, sentryprotocol.MaxName), rec.Type, clamp(rec.Unit, 32),
			*rec.Value, rec.Weight(),
			clamp(rec.TraceID, sentryprotocol.MaxTraceID), clamp(rec.SpanID, sentryprotocol.MaxSpanID),
			clamp(env, sentryprotocol.MaxEnvironment), clamp(release, sentryprotocol.MaxRelease),
			attrs, ts.UTC().Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), dedupeKey)
		if err != nil {
			tx.Rollback()
			return stored, dropped, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // duplicate delivery (dedupe_key): rollups must not double-count
		}
		stored++
		key := rollupKey{
			name: clamp(rec.Name, sentryprotocol.MaxName), typ: rec.Type,
			unit: clamp(rec.Unit, 32), env: clamp(env, sentryprotocol.MaxEnvironment),
			bucket: formatBucket(ts),
		}
		rp := rollups[key]
		if rp == nil {
			rp = &rollupPartial{min: *rec.Value, max: *rec.Value}
			rollups[key] = rp
		}
		rp.samples++
		rp.weightSum += rec.Weight()
		rp.valueSum += *rec.Value * rec.Weight()
		if *rec.Value < rp.min {
			rp.min = *rec.Value
		}
		if *rec.Value > rp.max {
			rp.max = *rec.Value
		}
		if !rp.hasLast || !ts.Before(rp.lastAt) {
			rp.hasLast = true
			rp.lastAt = ts
			rp.lastValue = *rec.Value
		}
	}
	for key, rp := range rollups {
		if _, err := tx.Exec(`INSERT INTO trace_metric_rollups
			(project_id, name, metric_type, unit, environment, bucket, samples, weight_sum, value_sum, min_value, max_value, last_value, last_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (project_id, name, metric_type, unit, environment, bucket) DO UPDATE SET
				samples = samples + excluded.samples,
				weight_sum = weight_sum + excluded.weight_sum,
				value_sum = value_sum + excluded.value_sum,
				min_value = MIN(min_value, excluded.min_value),
				max_value = MAX(max_value, excluded.max_value),
				last_value = CASE WHEN excluded.last_at >= last_at THEN excluded.last_value ELSE last_value END,
				last_at = MAX(last_at, excluded.last_at)`,
			projectID, key.name, key.typ, key.unit, key.env, key.bucket,
			rp.samples, rp.weightSum, rp.valueSum, rp.min, rp.max, rp.lastValue, formatFixed(rp.lastAt)); err != nil {
			tx.Rollback()
			return stored, dropped, err
		}
	}
	if err := tx.Commit(); err != nil {
		return stored, dropped, err
	}
	return stored, dropped, nil
}

type rollupPartial struct {
	samples   int64
	weightSum float64
	valueSum  float64
	min, max  float64
	hasLast   bool
	lastAt    time.Time
	lastValue float64
}

// formatBucket is the hourly rollup bucket start, formatted without a
// fractional part so string order matches time order.
func formatBucket(t time.Time) string {
	return t.UTC().Truncate(time.Hour).Format("2006-01-02T15:04:05Z")
}

// formatFixed renders timestamps with a fixed fractional width so their
// lexicographic order matches chronological order (RFC3339Nano trims
// trailing zeros, which would break MAX() on last_at).
func formatFixed(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func parseStoredTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// attrHints reads release/environment from the flattened attributes.
func attrHints(raw []byte) (release, env string) {
	if len(raw) == 0 {
		return "", ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", ""
	}
	str := func(key string) string {
		var v string
		if raw, ok := m[key]; ok && json.Unmarshal(raw, &v) == nil {
			return v
		}
		return ""
	}
	release = str("sentry.release")
	if release == "" {
		release = str("release")
	}
	env = str("sentry.environment")
	if env == "" {
		env = str("environment")
	}
	return release, env
}

// SweepBefore deletes samples older than cutoff (in bounded batches of
// 500, like the other sweepers) and the rollup hours that only covered
// them. Monitor rows and issue summaries are never touched.
func (s *Store) SweepBefore(projectID int64, cutoff time.Time) (int64, error) {
	cutoffStr := cutoff.UTC().Format(time.RFC3339Nano)
	var total int64
	for {
		res, err := s.db.Exec(`DELETE FROM trace_metrics WHERE id IN
			(SELECT id FROM trace_metrics WHERE project_id = ? AND timestamp < ? LIMIT 500)`, projectID, cutoffStr)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < 500 {
			break
		}
	}
	hour := formatBucket(cutoff)
	for {
		res, err := s.db.Exec(`DELETE FROM trace_metric_rollups WHERE (project_id, bucket) IN
			(SELECT project_id, bucket FROM trace_metric_rollups WHERE project_id = ? AND bucket < ? LIMIT 500)`, projectID, hour)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		if n < 500 {
			break
		}
	}
	return total, nil
}

// --- sample reads ---

const sampleColumns = `id, project_id, name, metric_type, unit, value, weight, trace_id, span_id, environment, release, attributes_json, timestamp`

type rowScanner interface{ Scan(dest ...any) error }

func scanSample(row rowScanner) (Sample, error) {
	var smp Sample
	var ts string
	if err := row.Scan(&smp.ID, &smp.ProjectID, &smp.Name, &smp.Type, &smp.Unit, &smp.Value, &smp.Weight,
		&smp.TraceID, &smp.SpanID, &smp.Environment, &smp.Release, &smp.Attributes, &ts); err != nil {
		return Sample{}, err
	}
	smp.Timestamp = parseStoredTime(ts)
	return smp, nil
}

// SampleByID returns one sample of a project regardless of age.
func (s *Store) SampleByID(projectID, id int64) (Sample, error) {
	smp, err := scanSample(s.db.QueryRow(`SELECT `+sampleColumns+`
		FROM trace_metrics WHERE project_id = ? AND id = ?`, projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Sample{}, ErrNotFound
	}
	return smp, err
}

// SamplesByTrace returns a trace's newest metric samples across all
// metric names (for the sample drill-down's "other metrics").
func (s *Store) SamplesByTrace(projectID int64, traceID string, limit int) ([]Sample, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+sampleColumns+` FROM trace_metrics
		WHERE project_id = ? AND trace_id = ? ORDER BY timestamp DESC, id DESC LIMIT ?`, projectID, traceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Sample{}
	for rows.Next() {
		smp, err := scanSample(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, smp)
	}
	return out, rows.Err()
}

// CountByTrace counts a trace's metric samples (exact; the trace index
// keeps it cheap).
func (s *Store) CountByTrace(projectID int64, traceID string) (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT COUNT(*) FROM trace_metrics WHERE project_id = ? AND trace_id = ?`, projectID, traceID).Scan(&n)
	return n, err
}
