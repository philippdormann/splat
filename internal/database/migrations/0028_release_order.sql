-- Releases need a stable registration order so a staggered rollout (old
-- releases still reporting) cannot reopen an issue fixed in a later one.
CREATE TABLE IF NOT EXISTS releases (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    release TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    PRIMARY KEY (project_id, release)
);
INSERT INTO releases (project_id, release, first_seen)
SELECT project_id, release, MIN(seen) FROM (
    SELECT project_id, release, timestamp AS seen FROM events WHERE release <> ''
    UNION ALL
    SELECT project_id, release, first_seen AS seen FROM issues WHERE release <> ''
) GROUP BY project_id, release
ON CONFLICT(project_id, release) DO NOTHING;
