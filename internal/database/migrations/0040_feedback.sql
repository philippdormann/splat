CREATE TABLE feedback (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL,
	event_id TEXT NOT NULL,
	associated_issue_id INTEGER,
	name TEXT NOT NULL DEFAULT '',
	email TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	environment TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE
);
CREATE INDEX idx_feedback_project ON feedback(project_id, created_at DESC);