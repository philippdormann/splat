-- Per-project scope overrides for MCP assistant connections.
-- JSON array of {"projectId": N, "scopes": ["read", "write"]}.
-- NULL = every project inherits the connection's global scopes.
ALTER TABLE mcp_connections ADD COLUMN IF NOT EXISTS project_scopes TEXT;
