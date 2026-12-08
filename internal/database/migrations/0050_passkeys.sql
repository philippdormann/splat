-- Passkeys (WebAuthn discoverable credentials): one stable user handle per
-- user, credential records kept as opaque JSON so the library can restore
-- every verification-relevant field, and separate single-use recovery codes
-- for accounts that opt into passwordless sign-in.
CREATE TABLE IF NOT EXISTS passkey_users (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    rp_id TEXT NOT NULL,
    -- base64url of a random 32-byte handle, stable for the account's lifetime
    handle TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE TABLE IF NOT EXISTS passkeys (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rp_id TEXT NOT NULL,
    -- base64url of Credential.ID: the primary lookup key at assertion time
    credential_id TEXT NOT NULL UNIQUE,
    -- JSON of webauthn.Credential (public key, flags, attestation, counter)
    credential TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    last_used_at TEXT
);
CREATE INDEX IF NOT EXISTS passkeys_user_id_idx ON passkeys(user_id);
CREATE TABLE IF NOT EXISTS passkey_recovery_codes (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at TEXT,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    PRIMARY KEY (user_id, code_hash)
);
-- Ceremony challenges are single-use: the signed token carries the nonce,
-- this table burns it when the client returns an assertion.
CREATE TABLE IF NOT EXISTS passkey_ceremonies (
    nonce_hash TEXT PRIMARY KEY,
    purpose TEXT NOT NULL,
    user_id INTEGER NOT NULL DEFAULT 0,
    expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS passkey_ceremonies_expires_idx ON passkey_ceremonies(expires_at);
-- Passwordless accounts keep their password hash for proof of identity,
-- but password login is refused while this flag is set.
ALTER TABLE users ADD COLUMN password_disabled INTEGER NOT NULL DEFAULT 0;
