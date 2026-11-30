-- Postgres port of 0027_project_deleting.sql.
ALTER TABLE projects ADD COLUMN IF NOT EXISTS deleting INTEGER NOT NULL DEFAULT 0;
