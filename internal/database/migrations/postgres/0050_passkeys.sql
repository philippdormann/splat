-- Postgres port of 0050_passkeys.sql.
CREATE TABLE IF NOT EXISTS passkey_users (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    rp_id TEXT NOT NULL,
    handle TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (now()::text)
);
CREATE TABLE IF NOT EXISTS passkeys (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rp_id TEXT NOT NULL,
    credential_id TEXT NOT NULL UNIQUE,
    credential TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (now()::text),
    last_used_at TEXT
);
CREATE INDEX IF NOT EXISTS passkeys_user_id_idx ON passkeys(user_id);
CREATE TABLE IF NOT EXISTS passkey_recovery_codes (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at TEXT,
    created_at TEXT NOT NULL DEFAULT (now()::text),
    PRIMARY KEY (user_id, code_hash)
);
CREATE TABLE IF NOT EXISTS passkey_ceremonies (
    nonce_hash TEXT PRIMARY KEY,
    purpose TEXT NOT NULL,
    user_id BIGINT NOT NULL DEFAULT 0,
    expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS passkey_ceremonies_expires_idx ON passkey_ceremonies(expires_at);
ALTER TABLE users ADD COLUMN IF NOT EXISTS password_disabled BOOLEAN NOT NULL DEFAULT FALSE;
