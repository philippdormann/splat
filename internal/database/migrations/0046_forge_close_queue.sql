-- Durable, best-effort queue for closing linked external issues when a
-- Splat issue is resolved. Rows are written in the same request as the local
-- status change but delivered asynchronously by a single throttled worker,
-- so a forge outage never blocks resolution and a large backlog cannot
-- flood the forge API. Pending duplicates are removed before a new job is
-- queued, so repeated resolves of the same link leave one job at a time;
-- reopening and resolving again queues a fresh job.
CREATE TABLE forge_close_queue (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    issue_id INTEGER NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    provider TEXT NOT NULL DEFAULT '',
    repo TEXT NOT NULL DEFAULT '',
    number INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending',
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    next_attempt_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_forge_close_queue_pending ON forge_close_queue(status, next_attempt_at, id);
