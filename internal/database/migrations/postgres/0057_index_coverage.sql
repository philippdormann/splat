CREATE INDEX IF NOT EXISTS idx_notif_queue_issue_created ON notification_queue(issue_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_spans_project_time ON spans(project_id, timestamp);
CREATE INDEX IF NOT EXISTS idx_sdk_sessions_project_updated ON sdk_sessions(project_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_issues_project_status_seen ON issues(project_id, status, last_seen DESC);
