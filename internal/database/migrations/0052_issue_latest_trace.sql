-- Structured trace reference for an issue: the most recent trace id seen
-- for it (from an event's trace context, or parsed from the exception
-- value of detector-created issues such as N+1). Lets API/MCP clients call
-- get_trace without regexing the free-text exception value.
ALTER TABLE issues ADD COLUMN latest_trace_id TEXT NOT NULL DEFAULT '';
