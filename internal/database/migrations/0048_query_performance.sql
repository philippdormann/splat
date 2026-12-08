-- DB span fingerprints are computed at ingestion. Daily rollups let the
-- Queries view rank statements and draw trends without scanning every span
-- of a 90-day window. Buckets are UTC day strings ("YYYY-MM-DD"), so range
-- reads stay index-friendly and retention can drop old buckets directly.
ALTER TABLE spans ADD COLUMN query_hash TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_spans_query_hash ON spans(query_hash);
CREATE INDEX idx_spans_query_window ON spans(project_id, query_hash, timestamp);
CREATE INDEX idx_spans_query_slow ON spans(project_id, query_hash, duration_ms);

CREATE TABLE query_shapes (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    shape TEXT NOT NULL,
    PRIMARY KEY (project_id, hash)
);

CREATE TABLE query_stats (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    bucket TEXT NOT NULL,
    runs INTEGER NOT NULL DEFAULT 0,
    total_ms REAL NOT NULL DEFAULT 0,
    slowest_ms REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, hash, bucket)
);
CREATE INDEX idx_query_stats_bucket ON query_stats(project_id, bucket);

CREATE TABLE query_endpoints (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    hash TEXT NOT NULL,
    bucket TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    runs INTEGER NOT NULL DEFAULT 0,
    total_ms REAL NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, hash, bucket, endpoint)
);
