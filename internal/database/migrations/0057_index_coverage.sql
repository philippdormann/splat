-- Indexes for hot lookups the existing indexes miss: the latest
-- notification queued for an issue, spans of a project inside a time
-- window, sessions of a project by recency, and issue lists filtered
-- by project and status ordered by last seen.
CREATE INDEX idx_notif_queue_issue_created ON notification_queue(issue_id, created_at DESC);
CREATE INDEX idx_spans_project_time ON spans(project_id, timestamp);
CREATE INDEX idx_sdk_sessions_project_updated ON sdk_sessions(project_id, updated_at);
CREATE INDEX idx_issues_project_status_seen ON issues(project_id, status, last_seen DESC);
