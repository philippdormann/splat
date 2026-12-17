ALTER TABLE events ADD COLUMN IF NOT EXISTS trace_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_events_project_trace ON events(project_id, trace_id);
