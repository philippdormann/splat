-- Postgres port of 0043_twofa_failures.sql.
CREATE TABLE IF NOT EXISTS user_2fa_failures (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0,
    window_started_at TEXT NOT NULL,
    notified_at TEXT NOT NULL DEFAULT ''
);
