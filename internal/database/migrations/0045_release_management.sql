-- Release automation metadata. The releases registry already records when a
-- version was first seen by ingestion; these columns add the lifecycle and
-- association data used by the org-level release API. Empty date_released
-- means the release is still a draft.
ALTER TABLE releases ADD COLUMN date_started TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN date_released TEXT NOT NULL DEFAULT '';
ALTER TABLE releases ADD COLUMN refs TEXT NOT NULL DEFAULT '[]';

CREATE TABLE release_commits (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release TEXT NOT NULL,
    commit_id TEXT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    author_name TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT '',
    timestamp TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    UNIQUE(project_id, release, commit_id)
);
CREATE INDEX idx_release_commits_release ON release_commits(release);

CREATE TABLE release_deploys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release TEXT NOT NULL,
    environment TEXT NOT NULL DEFAULT '',
    name TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    date_started TEXT NOT NULL DEFAULT '',
    date_finished TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX idx_release_deploys_release ON release_deploys(release);

-- Bundler uploads assemble a bundle from chunks before associating it with a
-- release. Chunks are keyed by the checksum of the assembled payload so a
-- retried upload simply replaces the earlier parts.
CREATE TABLE chunk_uploads (
    checksum TEXT NOT NULL,
    chunk_uuid TEXT NOT NULL,
    content TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (checksum, chunk_uuid)
);
