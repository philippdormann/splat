-- Per-user counter for rejected two-factor codes. One security email is
-- sent when a run of wrong codes crosses the alert threshold; the counter
-- is cleared after a successful verification or a factor change.
CREATE TABLE user_2fa_failures (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0,
    window_started_at TEXT NOT NULL,
    -- Empty until the alert for this window has been sent.
    notified_at TEXT NOT NULL DEFAULT ''
);
