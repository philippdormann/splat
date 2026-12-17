-- The trace an error was sent in (contexts.trace.trace_id), so a trace
-- can surface its errors alongside its logs, spans and metrics (metric
-- sample drill-down). Rows stored before keep '': their payloads are
-- not read back for this column.
ALTER TABLE events ADD COLUMN trace_id TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_events_project_trace ON events(project_id, trace_id);
