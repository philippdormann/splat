-- Token lineage: a key that holds the token-creation scope may mint
-- children. created_by records the parent; plugin_permissions carries the
-- optional extension capabilities a child may only narrow.
ALTER TABLE api_keys ADD COLUMN created_by BIGINT REFERENCES api_keys(id) ON DELETE SET NULL;
ALTER TABLE api_keys ADD COLUMN plugin_permissions TEXT NOT NULL DEFAULT '[]';
CREATE INDEX IF NOT EXISTS idx_api_keys_created_by ON api_keys(created_by);
