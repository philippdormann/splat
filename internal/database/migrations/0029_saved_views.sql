-- Named filter/search/sort presets for the Issues and project Logs pages.
-- Views are personal by default; shared ones are readable by every user who
-- can reach the scope (logs views are additionally bound to a project).
-- The chosen default view is a browser preference and stays in localStorage.
CREATE TABLE saved_views (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope TEXT NOT NULL,
    project_id INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    filters_json TEXT NOT NULL DEFAULT '{}',
    shared INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_saved_views_scope ON saved_views(scope, project_id, user_id);
CREATE UNIQUE INDEX idx_saved_views_name ON saved_views(user_id, scope, COALESCE(project_id, 0), name);
