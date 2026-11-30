-- Scheduled-job (cron) monitoring. A monitor is a named schedule per project;
-- each environment keeps its own state so staging check-ins cannot mask a
-- failing production job. Raw check-ins age out after 90 days (crons.Run).
CREATE TABLE monitors (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    schedule_type TEXT NOT NULL DEFAULT 'crontab',
    schedule_value TEXT NOT NULL DEFAULT '0 * * * *',
    timezone TEXT NOT NULL DEFAULT 'UTC',
    checkin_margin INTEGER NOT NULL DEFAULT 0,
    max_runtime INTEGER NOT NULL DEFAULT 0,
    failure_tolerance INTEGER NOT NULL DEFAULT 0,
    recovery_tolerance INTEGER NOT NULL DEFAULT 0,
    muted_until TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(project_id, slug)
);
CREATE INDEX idx_monitors_project ON monitors(project_id);

CREATE TABLE monitor_environments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    monitor_id INTEGER NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
    environment TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'ok',
    expected_at TEXT NOT NULL DEFAULT '',
    pending_id TEXT NOT NULL DEFAULT '',
    pending_started_at TEXT NOT NULL DEFAULT '',
    failures INTEGER NOT NULL DEFAULT 0,
    successes INTEGER NOT NULL DEFAULT 0,
    issue_id INTEGER NOT NULL DEFAULT 0,
    last_checkin_at TEXT NOT NULL DEFAULT '',
    UNIQUE(monitor_id, environment)
);

CREATE TABLE monitor_checkins (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    monitor_id INTEGER NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
    environment TEXT NOT NULL DEFAULT '',
    check_in_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    duration_ms REAL NOT NULL DEFAULT 0,
    received_at TEXT NOT NULL,
    release TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_monitor_checkins_time ON monitor_checkins(received_at);
CREATE INDEX idx_monitor_checkins_monitor ON monitor_checkins(monitor_id, environment);
