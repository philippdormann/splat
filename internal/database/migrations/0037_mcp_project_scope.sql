-- Add optional project scoping to MCP assistant connections.
-- NULL / empty = all projects the approving user may access.
ALTER TABLE mcp_connections ADD COLUMN project_ids TEXT;
