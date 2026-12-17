-- Application metrics: Sentry "trace_metric" items, one row per sample
-- as SDKs send them (they batch, never pre-aggregate). Shaped like logs:
-- denormalized columns to query on, the (flattened) attribute map
-- verbatim. Hourly rollups let the overview and ungrouped charts read
-- aggregates without scanning every sample of a 90-day window; grouped,
-- filtered and percentile reads still scan the samples of the one
-- metric inside its index-bounded window.
CREATE TABLE trace_metrics (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    unit TEXT NOT NULL DEFAULT '',
    value REAL NOT NULL,
    -- How many samples it stands for: 1 / sentry.client_sample_rate.
    weight REAL NOT NULL DEFAULT 1,
    trace_id TEXT NOT NULL DEFAULT '',
    span_id TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    release TEXT NOT NULL DEFAULT '',
    attributes_json TEXT NOT NULL DEFAULT '{}',
    timestamp TEXT NOT NULL,
    received_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    -- Envelope retry dedupe: hash of the item payload + envelope event
    -- id + position in the batch. NULL on rows that cannot be deduped.
    dedupe_key TEXT
);
CREATE INDEX idx_trace_metrics_project_metric ON trace_metrics(project_id, name, metric_type, unit, timestamp);
CREATE INDEX idx_trace_metrics_project_time ON trace_metrics(project_id, timestamp);
CREATE INDEX idx_trace_metrics_project_trace ON trace_metrics(project_id, trace_id);
CREATE UNIQUE INDEX idx_trace_metrics_dedupe ON trace_metrics(project_id, dedupe_key) WHERE dedupe_key IS NOT NULL;

CREATE TABLE trace_metric_rollups (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    unit TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    bucket TEXT NOT NULL,
    samples INTEGER NOT NULL DEFAULT 0,
    weight_sum REAL NOT NULL DEFAULT 0,
    value_sum REAL NOT NULL DEFAULT 0,
    min_value REAL NOT NULL DEFAULT 0,
    max_value REAL NOT NULL DEFAULT 0,
    last_value REAL NOT NULL DEFAULT 0,
    last_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, name, metric_type, unit, environment, bucket)
);
CREATE INDEX idx_trace_metric_rollups_project_bucket ON trace_metric_rollups(project_id, bucket);

-- Metric monitors: a threshold on one metric aggregate over a window.
-- Breaching opens an ordinary issue (see internal/tracemetrics); the
-- monitor row remembers the issue so there is exactly one open issue
-- per monitor and recovery can resolve it.
CREATE TABLE metric_monitors (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    -- NULL = any unit; '' = exactly the samples sent without a unit.
    metric_unit TEXT,
    aggregate TEXT NOT NULL,
    query TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    group_by TEXT NOT NULL DEFAULT '',
    window_minutes INTEGER NOT NULL,
    comparison TEXT NOT NULL,
    threshold REAL NOT NULL,
    status TEXT NOT NULL DEFAULT 'ok',
    last_value REAL,
    last_evaluated_at TEXT NOT NULL DEFAULT '',
    issue_id INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX idx_metric_monitors_project ON metric_monitors(project_id, name);
CREATE INDEX idx_metric_monitors_evaluated ON metric_monitors(last_evaluated_at);

-- Storage retention gains a metrics window (90 days by default, like
-- logs/transactions/check-ins).
ALTER TABLE project_retention_overrides ADD COLUMN metrics_days INTEGER;
INSERT INTO instance_settings (key, value) VALUES ('retention_default_metrics', '90')
ON CONFLICT(key) DO NOTHING;
