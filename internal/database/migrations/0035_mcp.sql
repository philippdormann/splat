-- MCP (Model Context Protocol) access: browser-approved assistants get a
-- hashed bearer token tied to the approving user, so assistant tools run
-- with that user's project grants. The instance switch is off by default:
-- GET/POST/DELETE /mcp stays a 404 until an admin opts in.
CREATE TABLE mcp_connections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    token_prefix TEXT NOT NULL,
    scopes TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_used_at TEXT
);
INSERT INTO instance_settings (key, value) VALUES ('mcp_enabled', '0')
ON CONFLICT(key) DO NOTHING;
