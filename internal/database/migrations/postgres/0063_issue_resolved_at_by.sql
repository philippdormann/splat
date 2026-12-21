-- Record when (and by whom) an issue entered its current resolved state:
-- resolved_at is an RFC3339 timestamp, resolved_by a denormalized display
-- name (username, "api-key:<name>", or "system"). Both stay empty while
-- the issue is not resolved and for resolves that predate this column.
ALTER TABLE issues ADD COLUMN IF NOT EXISTS resolved_at TEXT NOT NULL DEFAULT '';
ALTER TABLE issues ADD COLUMN IF NOT EXISTS resolved_by TEXT NOT NULL DEFAULT '';
