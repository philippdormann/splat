CREATE TABLE IF NOT EXISTS trace_metrics (
    id BIGSERIAL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    unit TEXT NOT NULL DEFAULT '',
    value DOUBLE PRECISION NOT NULL,
    weight DOUBLE PRECISION NOT NULL DEFAULT 1,
    trace_id TEXT NOT NULL DEFAULT '',
    span_id TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    release TEXT NOT NULL DEFAULT '',
    attributes_json TEXT NOT NULL DEFAULT '{}',
    timestamp TEXT NOT NULL,
    received_at TEXT NOT NULL DEFAULT (now()::text),
    dedupe_key TEXT
);
CREATE INDEX IF NOT EXISTS idx_trace_metrics_project_metric ON trace_metrics(project_id, name, metric_type, unit, timestamp);
CREATE INDEX IF NOT EXISTS idx_trace_metrics_project_time ON trace_metrics(project_id, timestamp);
CREATE INDEX IF NOT EXISTS idx_trace_metrics_project_trace ON trace_metrics(project_id, trace_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_trace_metrics_dedupe ON trace_metrics(project_id, dedupe_key) WHERE dedupe_key IS NOT NULL;

CREATE TABLE IF NOT EXISTS trace_metric_rollups (
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    unit TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    bucket TEXT NOT NULL,
    samples BIGINT NOT NULL DEFAULT 0,
    weight_sum DOUBLE PRECISION NOT NULL DEFAULT 0,
    value_sum DOUBLE PRECISION NOT NULL DEFAULT 0,
    min_value DOUBLE PRECISION NOT NULL DEFAULT 0,
    max_value DOUBLE PRECISION NOT NULL DEFAULT 0,
    last_value DOUBLE PRECISION NOT NULL DEFAULT 0,
    last_at TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, name, metric_type, unit, environment, bucket)
);
CREATE INDEX IF NOT EXISTS idx_trace_metric_rollups_project_bucket ON trace_metric_rollups(project_id, bucket);

CREATE TABLE IF NOT EXISTS metric_monitors (
    id BIGSERIAL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    metric_name TEXT NOT NULL,
    metric_type TEXT NOT NULL,
    metric_unit TEXT,
    aggregate TEXT NOT NULL,
    query TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    group_by TEXT NOT NULL DEFAULT '',
    window_minutes INTEGER NOT NULL,
    comparison TEXT NOT NULL,
    threshold DOUBLE PRECISION NOT NULL,
    status TEXT NOT NULL DEFAULT 'ok',
    last_value DOUBLE PRECISION,
    last_evaluated_at TEXT NOT NULL DEFAULT '',
    issue_id BIGINT NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_metric_monitors_project ON metric_monitors(project_id, name);
CREATE INDEX IF NOT EXISTS idx_metric_monitors_evaluated ON metric_monitors(last_evaluated_at);

ALTER TABLE project_retention_overrides ADD COLUMN IF NOT EXISTS metrics_days INTEGER;
INSERT INTO instance_settings (key, value) VALUES ('retention_default_metrics', '90')
ON CONFLICT (key) DO NOTHING;
