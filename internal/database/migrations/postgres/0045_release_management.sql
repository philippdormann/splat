-- Postgres port of 0043_release_management.sql.
ALTER TABLE releases ADD COLUMN IF NOT EXISTS date_started TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN IF NOT EXISTS date_released TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN IF NOT EXISTS refs TEXT NOT NULL DEFAULT '[]';

CREATE TABLE IF NOT EXISTS release_commits (
    id BIGSERIAL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release TEXT NOT NULL,
    commit_id TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    author_name TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT '',
    timestamp TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (now()::text),
    UNIQUE(project_id, release, commit_id)
);
CREATE INDEX IF NOT EXISTS idx_release_commits_release ON release_commits(release);

CREATE TABLE IF NOT EXISTS release_deploys (
    id BIGSERIAL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release TEXT NOT NULL,
    environment TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    date_started TEXT NOT NULL DEFAULT '',
    date_finished TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (now()::text)
);
CREATE INDEX IF NOT EXISTS idx_release_deploys_release ON release_deploys(release);

CREATE TABLE IF NOT EXISTS chunk_uploads (
    checksum TEXT NOT NULL,
    chunk_uuid TEXT NOT NULL,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (now()::text),
    PRIMARY KEY (checksum, chunk_uuid)
);
