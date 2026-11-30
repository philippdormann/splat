-- Postgres port of 0027_auto_resolve.sql.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS auto_resolve_after_seconds INTEGER NOT NULL DEFAULT 0;
ALTER TABLE issues ADD COLUMN IF NOT EXISTS manually_reopened_at TEXT NOT NULL DEFAULT '';
