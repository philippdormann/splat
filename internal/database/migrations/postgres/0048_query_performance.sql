ALTER TABLE spans ADD COLUMN query_hash TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_spans_query_hash ON spans(query_hash);
CREATE INDEX IF NOT EXISTS idx_spans_query_window ON spans(project_id, query_hash, timestamp);
CREATE INDEX IF NOT EXISTS idx_spans_query_slow ON spans(project_id, query_hash, duration_ms);

CREATE TABLE IF NOT EXISTS query_shapes (
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    shape TEXT NOT NULL,
    PRIMARY KEY (project_id, hash)
);

CREATE TABLE IF NOT EXISTS query_stats (
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    bucket TEXT NOT NULL,
    runs BIGINT NOT NULL DEFAULT 0,
    total_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
    slowest_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, hash, bucket)
);
CREATE INDEX IF NOT EXISTS idx_query_stats_bucket ON query_stats(project_id, bucket);

CREATE TABLE IF NOT EXISTS query_endpoints (
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    bucket TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    runs BIGINT NOT NULL DEFAULT 0,
    total_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, hash, bucket, endpoint)
);
