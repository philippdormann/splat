-- Postgres port of 0027_saved_views.sql. Timestamps stay TEXT (RFC3339Nano)
-- so the store queries work unchanged on both backends.
CREATE TABLE IF NOT EXISTS saved_views (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope TEXT NOT NULL,
    project_id BIGINT REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    filters_json TEXT NOT NULL DEFAULT '{}',
    shared INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (now()::text),
    updated_at TEXT NOT NULL DEFAULT (now()::text)
);
CREATE INDEX IF NOT EXISTS idx_saved_views_scope ON saved_views(scope, project_id, user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_saved_views_name ON saved_views(user_id, scope, COALESCE(project_id, 0), name);
