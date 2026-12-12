# Security policy

## Reporting a vulnerability

Please report suspected vulnerabilities privately instead of opening a
public issue:

- Email: **security@philippdormann.de**
- Or use GitHub's private vulnerability reporting on this repository
  ("Report a vulnerability" under the Security tab).

Please include affected version(s), reproduction steps, and the impact
you observed. We aim to acknowledge reports within a few business days
and will coordinate a disclosure timeline with you. Please do not
access or modify data that is not yours while investigating, and do
not disclose the issue publicly until a fix is available.

## Supported versions

Only the latest release receives security fixes. Splat releases version
tags (`1.2.3`) and publishes `:latest`, `:1`, `:1.2`, and `:1.2.3`
container tags from that single source.

## Scope notes for self-hosters

- A DSN public key is not a secret: anyone who has seen it can submit
  events to its project. Treat DSNs as identifiers, not credentials,
  and protect the instance with user accounts/API keys as needed.
- `SPLAT_SESSION_SECRET` signs session challenges and encrypts stored
  third-party credentials (integration tokens, forge tokens,
  forwarding DSNs, TOTP secrets). Use a long random value
  (`openssl rand -hex 32`) and back it up together with the database;
  losing or rotating it orphans encrypted credentials.
- Event forwarding and alert integrations send payloads (including
  exception messages) to the configured external endpoints by design.
