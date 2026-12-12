-- Marks accounts provisioned without a usable password (SSO first
-- login and admin pre-created SSO accounts). Such an account, once
-- linked to an SSO identity, belongs to that identity: email-based
-- linking from a different identity is refused. Cleared when a real
-- password is set.
ALTER TABLE users ADD COLUMN sso_passwordless INTEGER NOT NULL DEFAULT 0;
