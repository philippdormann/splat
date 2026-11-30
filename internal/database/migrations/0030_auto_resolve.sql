-- Per-project automatic issue resolution: seconds of inactivity before an
-- unresolved issue is resolved by the background sweeper. 0 (the default)
-- leaves the project off; the UI/API clamp non-zero values to 1h-30d.
ALTER TABLE projects ADD COLUMN auto_resolve_after_seconds INTEGER NOT NULL DEFAULT 0;

-- A human reopening an issue blocks auto-resolution for one inactivity
-- window. New events clear it: fresh activity is not a manual decision.
ALTER TABLE issues ADD COLUMN manually_reopened_at TEXT NOT NULL DEFAULT '';
