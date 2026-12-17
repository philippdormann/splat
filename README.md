<img src="frontend/src/lib/assets/splat-long.png" alt="Splat logo" width="320" />

# Splat

**A lightweight, self-hosted, Sentry-compatible error tracker.** One Go
binary, SQLite by default (Postgres optional), a small Docker image. No
Redis, no runtime dependencies, no CDN. The dashboard is a Svelte 5 +
shadcn-svelte SPA built with bun and embedded in the binary. Point your
app's official Sentry SDK at it and it just works - built to run
comfortably on a small VPS instead of needing a cluster.

![Splat dashboard](docs/screenshot-dashboard.png)

## Screenshots

**Dashboard** — events over time, breakdown by project/environment/status, and top
exceptions across all projects (1H/24H/7D/30D ranges).

![Splat dashboard](docs/screenshot-dashboard.png)

**Issues** — search, filter (project, status, environment, last-seen release),
saved views, bulk triage and merge, with per-issue trend sparklines.

![Splat issues](docs/screenshot-issues.png)

**Issue detail** — stack trace with source context and captured locals, the
correlated trace, tags, contexts, breadcrumbs, event history and operator notes;
resolve (optionally pinned to the next release, the current release, or a
release you name), ignore, mute or reopen from here.

![Splat issue detail](docs/screenshot-issue.png)

**Triage queue** — work unresolved issues one at a time: resolve & next, ignore,
mute or skip, with a running handled-this-session count.

![Splat triage queue](docs/screenshot-triage.png)

**Project overview** — DSN, error volume by severity, crash-free sessions/users,
latency percentiles and release health.

![Splat project overview](docs/screenshot-project.png)

**Performance** — throughput and failure rate vs the previous window, latency
percentiles overall and per endpoint, and where endpoint time goes (DB /
outgoing HTTP / app code). The Queries tab groups DB spans by normalized shape.

![Splat performance](docs/screenshot-performance.png)

**Trace detail** — the span waterfall for a transaction, with the logs captured
under the same trace_id listed below it.

![Splat trace detail](docs/screenshot-trace.png)

**Logs** — structured SDK logs with level, environment, text, trace and
attribute filters (e.g. `service:api status>=400`), plus saved views.

![Splat logs](docs/screenshot-logs.png)

**Releases** — per-release events, issues, sessions, transactions and
crash-free rates.

![Splat releases](docs/screenshot-releases.png)

**Cron monitors** — SDK check-ins per scheduled job: schedule and timezone,
next run, and per-environment status (a missed run links its issue).

![Splat cron monitors](docs/screenshot-crons.png)

**Metrics** — application metrics per project: overview against the previous
window, samples by type, sparklines and last values, plus metric monitors.

![Splat metrics](docs/screenshot-metrics.png)

**New project** — pick a platform from the catalog, get a DSN with setup snippets.

![Splat new project](docs/screenshot-new-project.png)

## Why

Sentry (self-hosted) and even lighter forks like GlitchTip or Bugsink are
real, mature products - but they're still a multi-service stack with real
memory and operational overhead. Splat is the "I just want to see my
app's exceptions, with alerts, on a $5 VPS" version: a single static binary
that embeds its own frontend, talks the real Sentry wire protocol, and
keeps its entire database in one SQLite file you can back up with one
command.

## Features

- **Sentry-compatible ingestion** - the real envelope + legacy store
  protocol, not a custom API. Any official Sentry SDK works unmodified;
  verified against the real Python, Node, and Java SDKs, not just
  hand-crafted test payloads.
- **Optional event forwarding** - per project, mirror received envelopes and
  events to a configured DSN so you can try this collector without moving an
  existing setup, or run it as a self-hosted relay. Ingestion never waits on
  the remote: a bounded queue drops overflow, failures are only logged, and
  the DSN is encrypted at rest.
- **Automatic issue grouping** - repeated occurrences of the same bug
  collapse into one issue instead of flooding your list; resolved issues
  reopen automatically if they recur (or pin a resolve to a release so it
  only reopens on a *different* release); ignored issues never reopen, and
  muted issues stay silent - with optional expiry - while still counting
  events.
- **A real dashboard** - events over time, top exceptions, error
  distribution by project/environment, new-vs-recurring issues, all backed
  by live SQL aggregates, not placeholder charts. Per-project overviews add
  severity-stacked volume, release health, and top issues.
- **Rich issue detail** - full stack traces with surrounding source lines
  and captured local variables, tags, breadcrumbs (with their structured
  data), user/request context, and Sentry's `contexts` object (browser, OS,
  device, custom frameworks) all rendered, not just the exception message.
  Step through individual event occurrences (arrow keys work, and occurrences
  are addressable via `?event=`), inspect the reconstructed raw event JSON,
  and leave operator notes on the issue. The page also shows the issue's age
  and reopen count, a copy-link button, and a freshness pill when new events
  land while you are looking at it.
- **Triage queue** - work unresolved issues one at a time from Triage:
  resolve-and-next, ignore, mute or skip, with a handled-this-session count
  and a jump to the full detail when an issue needs more than a quick call.
  Issue rows also carry hover quick-actions for the same decisions.
- **Source map resolution** - upload `.map` files per release + bundle URL
  and minified JS frames resolve to the original file/line/function with
  source context.
- **Release health** - SDK session envelopes are stored and aggregated into
  crash-free sessions/users per release, with a releases view and session
  health trends. No APM/tracing backend required.
- **Cron monitoring** - SDK check-ins (`check_in` items) become monitors under
  Project → Crons: crontab and interval schedules with per-monitor timezones,
  grace periods and max runtime, per-environment state, and failure/recovery
  tolerances. Missed, failed and overlong jobs open ordinary issues (and
  alerts); a successful check-in resolves them. Raw check-ins follow the
  Storage check-in retention window (90 days by default) and each
  monitor/environment keeps at most its newest 720.
- **Logs and traces from the same SDKs** - structured log records (`log`
  items) are stored per project with level/search/trace/attribute filters,
  and transaction items become browsable traces with span waterfalls (the
  trace list searches by transaction name or trace ID and filters by
  environment, release, status, minimum duration and sort, with an
  optional 1D timeline view that plots one bar per trace on a single time
  axis), so the
  `trace_id` on an issue opens the real local trace (plus logs in that
  trace) instead of only linking out. Releases roll up events, sessions,
  and transactions alike.
- **Application metrics** - counters, gauges and distributions from the
  SDK metrics APIs (`trace_metric` items) are stored per project with
  hourly rollups: a Metrics tab per project (overview against the
  previous window, sparklines, last values), per-metric charts with
  multi-aggregate overlays, attribute grouping/filtering, sortable
  samples that open their trace context (errors, logs, spans, other
  metrics), metric monitors that open/resolve ordinary issues, and
  matching REST + MCP reads. See [Application metrics](#application-metrics).
- **Performance view with query grouping** - project → Performance compares
  throughput and reliability with the preceding window of the same length,
  shows an additive endpoint time breakdown (DB / outgoing HTTP / app code,
  overlapping spans counted once), and groups DB spans by normalized
  statement shape in the Queries tab. Literal values are replaced with
  placeholders at ingestion, so every execution of one statement becomes a
  single row that can be ranked by total time, runs, average or slowest
  call and opened to see its trend, endpoints and slowest calls. The project
  overview likewise surfaces latency percentiles (p50/p75/p95/p99, overall and
  per transaction name) and, when browser transactions carry them, p75 Web
  Vitals (LCP, INP, CLS, FCP, TTFB).
- **Repository integration** - link a project to GitHub, GitLab, Gitea, or
  Forgejo and file Splat issues there with one click (title/body
  prefilled, backlink included), then track them as linked external issues.
  Settings → Forge issue template sets instance-wide labels, title prefix
  and description footer; each project can append labels and override the
  prefix/footer. Descriptions carry the latest event's exceptions in a code
  block, capped at GitHub's body limit, and a configured Splat→GitHub login
  mapping assigns the issue when the filer names a known assignee. The linked
  repo also carries a default branch (default `main`) used to deep-link stack
  frames in the issue detail straight to the matching file/line on the forge.
  Resolving a Splat issue closes its linked external issues automatically - see
  [Linked issue closure](#linked-issue-closure).
- **Notifications on Telegram, Slack, Discord, Microsoft Teams, Google
  Sheets, Mattermost, email, and generic webhooks** - configure any
  combination; each delivers independently through a durable
  retry queue, so one channel's outage never blocks or duplicates another's
  alert, and none of them can block event ingestion itself. Generic
  webhooks post signed JSON (`X-Splat-Signature`) with custom headers
  to any HTTPS endpoint, with an optional Go-template body (`body_template`,
  e.g. `{"project":"{{.project}}","message":"{{.message}}"}`).
- **Trace correlation** - if an event carries a `trace_id` (from an SDK
  wired for distributed tracing), link straight out to whatever tracing
  backend you already run (Jaeger, Tempo, Honeycomb, ...), and opens the matching local trace when the SDK's spans were ingested. Splat
  stores spans for its own trace view - it stays an error tracker, not an APM.
- **Multi-project, with per-platform setup snippets** - create a project
  from a visual platform picker, get the right install command + init
  code with your real DSN already filled in. A one-click test event
  verifies the whole pipeline and jumps straight to its issue. Each project
  can carry a logo (uploaded image or URL), shown in the project list and
  on its overview.
- **Search, filters, bulk actions** - full-text search over messages and
  exception types (SQLite FTS5), filter by project/environment/status
  (including muted) or by the release an issue was last seen in, bulk
  resolve/ignore/mute (mutes can carry a duration or a number of appearances
  to sit out, and bulk changes can be undone from the toast), and merging
  duplicate issues into one. Filter sets can be saved as personal or shared
  views - for issues and for logs - and one view per scope can be marked as
  your default landing view (per project too, for log views).
- **Project list filters and a personal sidebar** - narrow the project list by
  name/slug, platform, or by whether an issue was seen in a time window (up to
  90 days). Sort the sidebar by manual order, name or activity, hide projects,
  and drag to reorder; newly created projects appear at the end. Sidebar
  preferences are stored in the browser and never widen project access.
- **API keys with scopes** - `egt_…` Bearer tokens for automation
  (`ingest`/`read`/`write`/`tokens:create`), optionally project-bound and
  expiring, hashes only on disk, secret shown once. Tokens can mint
  narrower children; revoking a parent revokes its whole subtree.
- **MCP endpoint for AI assistants** - opt-in JSON-RPC endpoint at `/mcp`
  with tools for triage and read-only investigation; assistants use either
  an existing API key or a token approved in the browser on the Assistants
  page, and inherit the caller's project grants.
- **Multi-user with teams and project grants** - instance admins manage
  users, teams, and per-project access; members only ever see granted
  projects across the dashboard, issues, and API (ungranted projects read
  as 404, never 403), and a read-only viewer role gets the same scoping
  with no write access.
- **Configurable retention** - old events age out in the background without
  ever touching issue history (counts, first/last seen stay intact).
- **Automatic dark/light theme, keyboard-friendly, no CDN** - the dashboard is a
  Svelte 5 + shadcn-svelte SPA (built with bun, embedded in the binary),
  with every runtime asset served locally. The theme follows the OS color
  scheme live, with no manual toggle. It is also an installable PWA: the
  manifest, service worker and offline shell come from the same binary, and
  the sidebar offers "Install app" where the browser supports it.
- **Deploys in one command** - a small Docker image published to
  `ghcr.io/philippdormann/splat` (`:latest`, `:1`, `:1.2`, `:1.2.3`
  on tags), non-root, with its own health check (no shell needed), or a
  single static binary with no dependencies at all.

## Supported platforms

Any official Sentry SDK speaks the same protocol, so this list is really
"what has been verified end to end," not a hard compatibility wall. The
project picker's catalog itself mirrors Sentry's platform list - 120
platforms from browser and server frameworks to mobile, desktop, serverless
and gaming SDKs, each with its own install command and init snippet in
Project → Setup.

| Platform | Status |
|---|---|
| Python - Django | ✅ verified with the real SDK, real request-handling exception |
| Python - Flask | ✅ verified with the real SDK, real request-handling exception |
| Python - FastAPI | ✅ verified with the real SDK, real request-handling exception |
| Node.js | ✅ verified with `@sentry/node` |
| Bun | ✅ setup snippet + protocol verified (`@sentry/bun` speaks the same envelope) |
| Java (plain JVM, Spring Boot, Quarkus) | ✅ core SDK verified directly; Spring Boot/Quarkus wrap the same core |
| Next.js | ⚠️ protocol/payload shape verified, not a full Next.js build |
| JavaScript (browser) | ⚠️ same core protocol as Node, not separately run |
| Go (incl. Gin/Echo/Fiber/FastHTTP wrappers) | ⚠️ setup snippet in picker; same envelope protocol, not separately run |
| PHP / Laravel, Ruby / Rails, Rust, .NET, Apple, Android, Flutter, React Native, Unity, native/C | snippet in picker; should work - same wire protocol everywhere |
| Other / any Sentry SDK | Should work - it's the same wire protocol everywhere |

## Quickstart

**Docker:**

```bash
docker run -d --name splat -p 8080:8080 \
  -v splat-data:/data \
  -e SPLAT_SESSION_SECRET=$(openssl rand -hex 32) \
  -e SPLAT_ADMIN_USERNAME=admin \
  -e SPLAT_ADMIN_PASSWORD=$(openssl rand -base64 24) \
  -e SPLAT_PUBLIC_URL=http://localhost:8080 \
  ghcr.io/philippdormann/splat:latest
```

Images are published by CI to `ghcr.io/philippdormann/splat` on version
tags only (nothing is built on pushes to `main`): tag `1.2.3` publishes
`:1.2.3`, `:1.2`, `:1`, `:latest` and `:sha-<commit>` at once, never with a
`v` prefix, for both `linux/amd64` and `linux/arm64` - see
[`.github/workflows/docker.yml`](.github/workflows/docker.yml).
To pin a version: `ghcr.io/philippdormann/splat:1.2.3` (or `:1` / `:1.2`
to float on patch/minor releases).

**Or run it directly with Go, no Docker at all:**

Requires Go 1.27+ (`go build` auto-downloads the matching toolchain if
your installed Go is older, per the `go` directive in `go.mod`) and
[bun](https://bun.sh) 1.x for the frontend build.

```bash
make build   # bun install + bun run build (frontend/) + go build, UI embedded

SPLAT_SESSION_SECRET=$(openssl rand -hex 32) \
SPLAT_ADMIN_USERNAME=admin \
SPLAT_ADMIN_PASSWORD=$(openssl rand -base64 24) \
SPLAT_PUBLIC_URL=http://localhost:8080 \
./bin/splat
```

Or skip the explicit build and just `go run ./cmd/server` with the same
environment variables, if you're iterating rather than deploying (run
`make frontend-build` once first so the embedded UI exists).

Then:

1. Open http://localhost:8080 and log in.
2. Create a project, picking your platform from the grid.
3. Copy the DSN and install snippet shown - it already has your real DSN
   filled in. No app handy? Hit "Send test event" on the project page to
   verify the whole pipeline and jump straight to its issue.
4. Trigger a real exception in your app. It should show up on the
   dashboard within a second.

No app handy to test with? Run
[`tests/integration_sentry_sdk.sh`](tests/integration_sentry_sdk.sh): it
spins up a throwaway server, creates a project through the real HTTP API,
and sends an exception through the official `sentry-sdk` Python package -
useful for confirming the server itself works before wiring up anything.

## Configuration

All configuration is environment variables (see `internal/config/config.go`):

| Variable | Default | Purpose |
|---|---|---|
| `SPLAT_ADDR` | `:8080` | listen address |
| `SPLAT_DB_DRIVER` | `sqlite` | `sqlite` (default, zero-ops) or `postgres` |
| `SPLAT_DB_PATH` | `data/splat.db` | SQLite file path (sqlite driver only) |
| `SPLAT_DATABASE_URL` | - | Postgres connection URL, e.g. `postgres://splat:splat@localhost:5432/splat?sslmode=disable` (postgres driver only, **required** there) |
| `SPLAT_PUBLIC_URL` | `http://localhost:8080` | used to build DSNs and alert links |
| `SPLAT_ADMIN_USERNAME` / `SPLAT_ADMIN_PASSWORD` | - | bootstraps the first admin user when no users exist yet; ignored afterwards (manage users in the UI) |
| `SPLAT_BOOTSTRAP_FILE` | - | optional JSON file seeded idempotently on every startup (first admin + projects + declared tokens; secrets via `*_file` paths work too); see [Bootstrap file](#bootstrap-file) |
| `SPLAT_SESSION_SECRET` | - | **required**; any random 32+ byte string |
| `SPLAT_RETENTION_SWEEP` | `1h` | how often the retention sweeper runs |
| `SPLAT_AUTO_RESOLVE_SWEEP` | `5m` | how often the auto-resolve sweeper checks for quiet issues |
| `SPLAT_SHUTDOWN_TIMEOUT` | `10s` | graceful shutdown grace period |
| `SPLAT_N_PLUS_ONE_ENABLED` | `true` | set `false` to stop deriving performance issues from repeated query spans |
| `SPLAT_N_PLUS_ONE_MIN_QUERIES` | `3` | how many same-shape queries in one transaction open an issue |
| `SPLAT_N_PLUS_ONE_MAX_SPANS` | `500` | how many spans of one transaction are inspected for repeated queries |
| `SPLAT_COOKIE_SECURE` | `true` | set `false` for plaintext local HTTP dev only (an `https://` public URL does not change this) |
| `SPLAT_TRUSTED_PROXIES` | - | comma-separated IPs/CIDRs of your reverse proxy; only these may assert the client IP via `X-Forwarded-For` (rate limiting + audit IPs). Unset, forwarding headers are ignored and the TCP peer is used - behind a proxy that is the proxy itself for every client |
| `SPLAT_METRICS` | off | `1`/`true` exposes Prometheus metrics at `GET /metrics` |
| `SPLAT_TRACE_METRICS_ENABLED` | `true` | set `false` to stop storing new `trace_metric` samples (reads still work); unrelated to `SPLAT_METRICS` above |
| `SPLAT_METRIC_MONITOR_SWEEP` | `1m` | how often the metric-monitor evaluator ticks (each monitor still reads at its window's resolution: 1m/5m/15m) |
| `SPLAT_SELF_DSN` | - | DSN Splat reports its own errors to (dogfooding): backend panics and 5xx responses plus uncaught dashboard errors; point it at a project on this instance, empty disables it |
| `SPLAT_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `SPLAT_ALLOW_PRIVATE_FORWARDING` | `false` | allow project forwarding DSNs that resolve to loopback/private/link-local hosts (same SSRF guard as alert URLs) |
| `SPLAT_OIDC_ISSUER` / `SPLAT_OIDC_CLIENT_ID` / `SPLAT_OIDC_CLIENT_SECRET` | - | generic OIDC SSO (Keycloak, Authentik, Google, …); empty issuer disables SSO |
| `SPLAT_OIDC_NAME` | `SSO` | label shown on the sign-in button |
| `SPLAT_OIDC_SCOPES` | `openid email profile` | scopes requested from the provider |
| `SPLAT_OIDC_ADDITIONAL_TRUSTED_AUDIENCES` | - | comma-separated extra `aud` values accepted in ID tokens (alias: `OIDC_ADDITIONAL_TRUSTED_AUDIENCES`); for Zitadel/Keycloak tokens that carry additional audiences |
| `SPLAT_OIDC_ADMIN_GROUPS` | - | comma/semicolon-separated IdP group names; when set, SSO logins become admins iff a group matches, otherwise members; unset leaves roles untouched (bare `OIDC_ADMIN_GROUPS` also works) |
| `SPLAT_OIDC_AUTO_PROVISION` | `true` | set `false` so only pre-created accounts can sign in via SSO (allowlist mode; bare `OIDC_AUTO_PROVISION` also works) |
| `SPLAT_OIDC_GROUP_PROJECTS` | - | `group=slug,slug;group=slug` — syncs direct project grants from IdP groups on every SSO login, mapped projects only (bare `OIDC_GROUP_PROJECTS` also works) |
| `SPLAT_OIDC_GROUPS_CLAIM` | `groups` | ID-token claim holding the user's groups (bare `OIDC_GROUPS_CLAIM` also works) |
| `SPLAT_OIDC_TRUST_PROVIDER_MFA` | `false` | require a local TOTP step after SSO unless the ID token asserts MFA via `amr`/`acr`; leave off to keep trusting the provider completely |
| `SPLAT_WEBAUTHN_RPID` | host of `SPLAT_PUBLIC_URL` | optional Relying Party ID override for passkeys (no scheme or port) |
| `SPLAT_WEBAUTHN_ORIGINS` | origin of `SPLAT_PUBLIC_URL` | optional comma-separated origins whose passkey ceremonies are accepted; add each domain that serves this instance |

### Bootstrap file

Set `SPLAT_BOOTSTRAP_FILE` to a JSON file and Splat seeds the instance from
it on every startup, idempotently - handy for reproducible first boots
(Docker, test fixtures) without driving the UI or API:

```json
{
  "admin": {
    "username": "admin",
    "password_file": "/run/secrets/admin_password",
    "email": "admin@example.com"
  },
  "projects": [
    {
      "name": "App",
      "slug": "app",
      "platform": "python-django",
      "defaultEnvironment": "production",
      "retentionDays": 30,
      "logo": "https://example.com/logo.png"
    }
  ],
  "tokens": [
    {
      "name": "ci",
      "token_file": "/run/secrets/ci_token",
      "scopes": ["read"],
      "projectSlug": "app"
    }
  ]
}
```

- **`admin`** (optional) - `username` and a password must both be set
  together; the password comes from `password` inline or
  `password_file` (never both), and has to pass the same strength check as
  `SPLAT_ADMIN_PASSWORD` (16+ chars, no placeholders). The admin is only
  *created* when no users exist yet, so the file alone can seed a fresh
  instance; on later restarts an existing account with the same username
  keeps its password, and only `email` is (re-)applied to it. An email that
  belongs to a different user fails startup instead of being silently
  dropped. The email also enables the SSO first-login linking and the
  security-email notices described under Users below.
- **`projects`** (optional) - each entry needs `name` and `slug` (entries
  missing either are skipped); a project whose `slug` already exists is left
  untouched. `platform` falls back to the default platform when empty or
  unknown, `defaultEnvironment` to `production`, and `retentionDays` of `0`
  (or omitted) keeps events forever, like the UI setting. `logo` is an
  `http(s)` URL or an inline `data:image/...;base64` URI, validated the same
  way as a logo uploaded in the UI.
- **`tokens`** (optional) - declared API keys reconciled on every
  startup: each entry needs a unique `name` and `token` inline or
  `token_file` (16+ chars, never both), with optional `scopes`
  (default `read`), `projectSlug` (the token is bound to that project;
  unknown slugs fail startup), and `expiresAt` (RFC3339). The file is
  the source of truth for the tokens it declares (stored under a
  `bootstrap:` name prefix): a changed secret value rotates the token
  in place, changed scopes/project/expiry are applied, and a declared
  name that disappears from the file revokes its token. Tokens created
  in the dashboard are never touched.

A missing or malformed file, a partial `admin` section, a weak admin
password, or an invalid logo stops startup with an error naming the problem -
fix the file and restart; re-running is always safe.

### Self-reporting (dogfooding)

Splat can report its own errors to any Sentry-compatible tracker - usually
itself. Create a project on your instance, put its DSN into
`SPLAT_SELF_DSN`, and restart: recovered backend panics, HTTP 5xx responses
and uncaught dashboard errors then show up as issues tagged
`component: backend` or `component: frontend`. The browser SDK is only
loaded when a DSN is configured; the dashboard reads it from the public
`GET /api/v1/meta` endpoint.

## Sentry protocol compatibility

Implements enough of the [envelope](https://develop.sentry.dev/sdk/envelopes/)
and legacy [store](https://develop.sentry.dev/sdk/store/) endpoints for
official Sentry SDKs to work unmodified. Verified against real SDK
installs (Python, Node, Java), not just hand-crafted payloads - see
`tests/integration_sentry_sdk.sh`.

**Supported:**
- Envelope (`POST /api/<project>/envelope/`) and legacy store
  (`POST /api/<project>/store/`) endpoints, both gzip or plain.
- `X-Sentry-Auth` header and DSN-embedded key authentication.
- Error events: exception type/value/module, full stacktrace (file, line,
  function, module, context line + surrounding source, captured local
  variables, in-app flag), chained exceptions. Stack traces are capped at
  250 frames on ingestion: the oldest 50 and newest 200 frames are kept and
  the middle dropped, so one oversized payload cannot grow a stored event or
  issue page without bound (older events are capped when read too).
- Timestamps (unix float or ISO8601), level, logger, platform, release,
  environment, transaction and culprit. An issue's culprit is the one reported
  by the SDK, else the transaction name, else the innermost in-app stack frame:
  `module in function` on most platforms, `function(file)` on JavaScript/Node,
  and the symbol alone on native/Apple platforms.
- Tags (object or legacy array form), extra context, breadcrumbs (with
  structured data), user context, request context, SDK metadata, and the
  free-form `contexts` object (browser, OS, device, runtime, trace,
  framework-specific contexts).
- Client-supplied `fingerprint` overrides automatic grouping.
- Bare message events (no exception) with their own grouping.
- Captured local variables of any shape - some SDKs repr() a local down to
  a plain string, others (e.g. Flask with a dict-valued local) send actual
  nested JSON; both are handled.
- Monitor check-ins (`check_in` items): crontab and interval schedules with
  per-monitor timezones, grace periods and max runtime, per-environment
  state, failure/recovery tolerances, and maintenance mutes. Missed, failed
  and overlong jobs open ordinary issues (and alerts); a successful
  check-in resolves them. Configure monitors under Project → Crons; raw
  check-ins follow the Storage check-in retention window (90 days by
  default), capped at the newest 720 per monitor/environment.
- User feedback items from the SDK feedback widget: name, email, message and
  page URL are stored per project and shown in the project overview's User
  feedback section.

- Application metrics (`trace_metric` items): counters, gauges and
  distributions with typed attributes, unit, trace/span context and
  environment/release from the SDK's default attributes. See
  [Application metrics](#application-metrics).

`log`, v2 `span` and `trace_metric` items are containers: if one entry
in the batch is malformed, only that entry is dropped and the remaining
entries are still ingested. Dropped entries are counted in
`splat_envelope_items_skipped_total{type="log"}` /
`splat_envelope_items_skipped_total{type="span"}` /
`splat_envelope_items_skipped_total{type="trace_metric"}` (when
`SPLAT_METRICS=1`), so one bad SDK record cannot silently discard an
entire flush. A structurally invalid whole item is still rejected.

**Explicitly not implemented** (accepted and silently dropped where the
protocol allows it, so a real SDK never errors, but nothing is stored or
shown for these):
- Profiling, session replay, client reports, minidumps.
  Transaction items *are* stored for the local
  per-trace view and log items *are* stored per project (see Logs and
  traces above) - the project overview aggregates stored transactions
  into latency percentiles (p50/p75/p95/p99, overall + per transaction
  name), but there is no sampling control, alerting, histograms, or
  cross-project queries on them (transaction counts also roll up per
  release). This is an error tracker, not an APM platform - see
  Trace correlation above for the lightweight alternative. (Session
  envelopes *are* stored, but only for release-health aggregation.)
- Attachments (binary item payloads are parsed per envelope framing but not
  persisted).
- `X-Sentry-Rate-Limits` backoff signaling to the SDK (the server rate-limits
  by IP; it doesn't yet tell a misbehaving client to slow down).

## Event forwarding

Try this collector without moving an existing setup, or use it as a
self-hosted relay in front of another endpoint: each project can opt in to
mirroring received envelopes and events to a configured DSN under
Project → Setup → Forward incoming events. Enqueueing happens before the
local quota check, so events this instance sheds for spike protection
still reach the target (unauthenticated traffic and disabled projects
never do). Changing it is admin-only (like
the project's other sensitive keys); project members can only see that it is
on and which host it points to. The DSN is sealed at rest with
`SPLAT_SESSION_SECRET` and is never echoed back by the API.

Envelope items and their payloads are forwarded byte-for-byte: only the
envelope header's `dsn` and the auth header's public key are replaced with
the configured target, while `event_id`, `sent_at` and the SDK's
`sentry_client` metadata are preserved. Legacy store events are posted
unchanged to the target's store endpoint.

Forwarding is best-effort and asynchronous. Handlers only enqueue a bounded
job; a 32 MiB ceiling over queued plus in-flight bodies drops excess events
instead of growing the process or slowing down the SDK. Remote failures are
logged and counted (`splat_events_forwarded_total`,
`splat_events_forward_failed_total`, `splat_events_forward_dropped_total`)
but never returned to the client. There is no retry queue: a mirror is not a
delivery guarantee.

Like alert URLs, a target host that resolves to loopback, private or
link-local space is refused at save time and again at send time. Set
`SPLAT_ALLOW_PRIVATE_FORWARDING=1` explicitly to relay inside a private
network. The guard is DNS-resolution-based and, like the alert URL guard,
does not defend against DNS rebinding.

## How issues are grouped

Events are grouped by a fingerprint: a client-supplied `fingerprint` wins if
present, otherwise it's derived from the exception type plus the
module+function of each **in-app** stack frame (`internal/issues/fingerprint.go`).
The exception *message* is deliberately excluded, since messages often embed
request-specific values (`"User 42 not found"` vs `"User 99 not found"`)
that would otherwise fragment one bug into many issues.

A resolved issue that sees a new occurrence flips back to `unresolved`
("reopened"). An ignored issue does not auto-reopen - that's the point of
ignoring it. A muted issue stays silent while counting events unless its
mute expiry passes. Resolving "in the next release" pins the resolve to
the current release: same-release events keep it resolved, a different
release reopens it. The issue page also offers "Resolve in current
release" (pins to the issue's latest release) and "Resolve in another
release…" (pins to a named release); both reopen only when the bug
appears in a later release, and the release shows under the issue status.

## Dashboard

Svelte 5 + shadcn-svelte SPA in [`frontend/`](frontend/), built with bun
(`bun install && bun run build`) and embedded into the Go binary as
`web/dist` - the server only serves the built `index.html` + fingerprinted
assets and a JSON API under `/api/v1/` (same-origin, session-cookie auth).
The theme follows the OS color scheme live.
Charts use shadcn-svelte chart components over layerchart, lucide-svelte icons. For local UI iteration,
`cd frontend && bun run dev` proxies `/api` to a Go server on `:8080`.

## Performance view

Project → Performance has **Overview** and **Queries** tabs, both with a
trailing 1/7/30/90-day period. Overview compares transaction count and failure
rate against the immediately preceding window of the same length and breaks
the busiest endpoints down into database time, outgoing HTTP time and
everything else. Overlapping spans are merged per category, so a DB call
nested inside an HTTP call is counted once and the three parts add up to the
endpoint's average duration. The breakdown reads the 500 most recent
transactions in the window and marks itself as sampled when more existed.
The overview, latency and endpoint reads accept `?environment=` (comma-separated,
repeatable) and `?kind=web|jobs` (root operation `http.server` vs
`queue.*`) narrowing, and `?order=asc|desc` where ranking applies;
the overview also lists the slowest queries by total time (query
rollups are project-wide and ignore the narrowing).

Queries groups DB spans by a fingerprint computed at ingestion: quoted
strings and numbers become placeholders, comments and cosmetic whitespace
are dropped, and long `IN (...)` lists collapse. Two runs of
`SELECT * FROM users WHERE id = 42` and `... id = 99` therefore share one
shape. Rank by total time, run count, average or slowest run; opening a row
shows its daily trend, the endpoints running it and its 25 slowest calls
(linked to their traces). Fingerprints are stored on each span and daily
rollups hold counts and timings, so ranking a window reads a handful of
rollup rows instead of every span. Existing spans are fingerprinted in
bounded, idempotent batches on startup. Query rollup buckets follow the
project's retention sweep.
## Project list and sidebar

The Projects page searches by name/slug and filters by platform or recent
issue activity. The project dropdown in the sidebar has a **Customize sidebar**
action: sort by manual order, name or activity (events in the last 7 days),
hide projects, and drag to reorder. That layout is a per-browser UI preference,
so it follows the signed-in user's device without touching shared project
state. Projects outside the user's grants never enter the list in the first
place, so sorting and hiding can only rearrange what was already visible.

## Notifications

Eight provider types, unlimited named integrations:

- **Telegram** - bot token + default chat id per integration; rule links can override `chat_id`.
- **Slack**, **Discord**, **Microsoft Teams**, **Google Sheets**, **Mattermost** - webhook URL per integration; rule links can override `url`.
- **Email (SMTP)** - server credentials per integration; rule links define `to` recipients.
- **Generic webhook** - URL + secret + headers per integration; HMAC `X-Splat-Signature`; optional Go-template body (`body_template`) replaces the default JSON payload.

Configure integrations under Settings → Notifications (or per-project under Project → Alerts) and use "Send test" to confirm delivery. Alert
**rules** decide which events notify and where: each rule matches a project
(blank = all), environment, and trigger (new issue, reopened issue,
event-count threshold, or every new event - error events and user feedback
alike, for new and existing issues), with its own cooldown (counted per
issue, so one noisy issue never silences another's alert), and links one or more
integrations with optional routing overrides. Rules are managed globally in
Settings and per-project under Project → Alerts, and via `/api/v1/rules`
(`?project_id=` filters). Generic webhook payloads carry the `event`
(id and kind) that fired the alert, and `body_template` templates can use
`{{.event_id}}` / `{{.event_kind}}`.

Delivery goes through a durable SQLite queue, one row per channel per
alert, drained by a background worker with exponential backoff. This means:
a channel being down or misconfigured never blocks or fails event
ingestion, and it never blocks or duplicates delivery to the *other*
enabled channels either.

## Trace correlation

Not full APM - see "Explicitly not implemented" above - but when an event
carries a `trace_id` (from any SDK configured with distributed tracing),
the issue page shows it in a trace card with a copy button; when the
matching transaction was also ingested here, the card offers a "View trace"
button straight into the local span waterfall (with that trace's logs),
and - if you've configured a URL template under Settings
(e.g. `https://tempo.example.com/explore?traceID={trace_id}`) -
a direct link into whatever tracing backend you already run. The trace
detail response (and the MCP `get_trace` tool) also carries a server-side
span summary: counts by op and by DB description, the repeated-shape subset
(≥ 3, the N+1 detector's cutoff), and the same counts grouped per procedure.

## N+1 query detection

When a transaction arrives (as a transaction item or as streamed v2 spans),
its query spans are grouped by **normalized shape**: literal values, quoted
strings and bind parameters become placeholders, so `WHERE id = 7` and
`WHERE id = 8` count as the same query, while a query against another table
stays separate. Once a shape repeats at least `SPLAT_N_PLUS_ONE_MIN_QUERIES`
times (default `3`) inside one transaction, Splat opens a regular issue
(`NPlusOneQuery`, level `warning`) titled with the transaction name and the
query shape. Repeated occurrences bump that issue instead of opening a new
one, and alerts are delivered through the same notification rules and durable
queue as any other issue - new-issue rules fire on the first detection,
threshold rules on later occurrences, and muting/ignoring the issue suppresses
its alerts.

Only the first `SPLAT_N_PLUS_ONE_MAX_SPANS` spans (default `500`, matching the
trace store's cap) are inspected, and non-SQL spans such as cache or HTTP
calls are ignored. Set `SPLAT_N_PLUS_ONE_ENABLED=false` to turn detection off
without affecting trace ingestion or the project's N+1 list.

## Application metrics

SDKs send application metrics as `trace_metric` envelope items (batched,
one sample per `Sentry.metrics.*` call). Splat stores every sample per
project - value, timestamp, trace/span context, environment and release
(from the `sentry.environment`/`sentry.release` default attributes),
and the typed attributes flattened to plain JSON - plus hourly rollups
updated at ingestion, so the overview and ungrouped charts never scan
every sample of a 90-day window. Grouped, attribute-filtered and
percentile reads scan the one metric's samples inside its window
(index-bounded, capped at the newest 200,000 samples and flagged
`sampled` past that).

```js
import * as Sentry from "@sentry/node";

Sentry.metrics.count("orders.created", 1, { attributes: { channel: "web" } });
Sentry.metrics.gauge("queue.depth", 42, { attributes: { queue: "renewals" } });
Sentry.metrics.distribution("checkout.duration", 245.7, { unit: "millisecond" });
```

There is nothing to turn on (JS SDK 10.25+, Python 2.44+, Ruby 6.3+ send
them; `Sentry.flush()` in scripts). Acceptance follows Relay: a name
keeps letters, digits, `_` and `.` (other runs become one `_`), only
known units survive (`millisecond`, `byte`, `percent`, ... - canonicalized,
so `ms` reads as `millisecond`), and a metric without a usable
name/type/numeric value or trace id is dropped on its own while the
rest of the batch is kept (counted in
`splat_envelope_items_skipped_total{type="trace_metric"}`). The wire
format defines only `counter`, `gauge` and `distribution` - the older
`set` type was removed from the spec, so such entries drop like other
malformed ones. Name + type + unit together identify one metric.
`sentry.client_sample_rate` weights samples the way Relay extrapolates
them: sums, counts, averages and rates are weighted (`1/rate`), while
min/max/last and percentiles read the samples as sent. Stored samples
are capped at 1,000 per envelope item, retried envelopes dedupe by
payload hash, and ingestion never fails because of metrics.
`SPLAT_TRACE_METRICS_ENABLED=false` stops storing new samples (the
items are counted as skipped instead); reads keep working.

| Type | Aggregates (`aggregate=`; default first) |
|---|---|
| `counter` | `sum`, `per_second`, `per_minute` (of the sum) |
| `gauge` | `avg`, `last`, `min`, `max`, `sum`, `count`, `per_second`, `per_minute` (rates of the sample count) |
| `distribution` | `p95`, `p50`, `p75`, `p90`, `p99`, `avg`, `sum`, `min`, `max`, `count`, `per_second`, `per_minute` |

Percentiles interpolate linearly between the two surrounding samples.
Up to five aggregates can share one chart (`aggregate=p50,p95,p99`).
Project → Metrics opens on an overview (metrics/samples/sample-rate
against the previous window, samples by type, most active metrics)
and a searchable list with sparklines and last values; a metric page
adds the chart, attribute grouping (`group_by=`), the Logs attribute
filter syntax (`attributes=carrier:dhl status>=400`), environment
narrowing, whole-window figures, a per-group table, and sortable
samples. Opening a sample shows what else its trace holds: errors,
logs, spans and other metrics recorded in the same trace (trace detail
pages likewise list their metrics). Filters persist in the browser and
can be saved as a project-bound saved view (the `metrics` scope).
Periods are `1h`, `6h`, `12h`, `24h`/`1d`, `7d`, `14d`, `30d`, `90d`
(default `24h`; empty sum/count/rate buckets read `0`, other empty
buckets are chart gaps).

**Metric monitors** watch one metric aggregate over a window (5m-1d):
`p95 of checkout.duration above 1500 over the last 15 minutes`, say.
Create them from a metric page (filters prefilled), the Metrics tab,
or the REST API - creation needs an instance admin, like alert rules;
anyone who can read the project's logs can read its metrics and
monitors. Crossing the threshold opens an ordinary issue titled
`Metric monitor: <name>` through the normal notification rules (mute/
ignore suppression and per-issue cooldowns included); coming back
resolves it, and the next breach reopens it as a regression. A manual
resolve while the metric is still breaching does not stick. Monitors
read at their window's resolution (every minute under 30m, then every
5m, then every 15m; tick `SPLAT_METRIC_MONITOR_SWEEP`). A window with
no samples reads `0` for sum/count/rates and leaves the monitor
unchanged for other aggregates. Editing a monitor's rule resets it
and resolves its issue; deleting it resolves the issue too. Monitor
writes are REST/UI-only for now: the admin bar does not fit the MCP
write-scope model, so MCP reads metrics but does not manage monitors.

**API** (session or API-key auth, project-grant scoping identical to
logs/traces - ungranted projects are `404`, viewers read-only):

| Endpoint | Returns |
|---|---|
| `GET /api/v1/projects/{id}/metrics` | Each metric with type, unit, sample count, last value/seen and a 24-bucket sparkline |
| `GET /api/v1/projects/{id}/metrics/overview` | Window figures vs the previous window, samples per bucket by type, per-metric trends |
| `GET /api/v1/projects/{id}/metrics/timeseries` | One metric's aggregates per bucket, one series per aggregate/group |
| `GET /api/v1/projects/{id}/metrics/aggregates` | One metric's aggregates over the whole window, one row per group |
| `GET /api/v1/projects/{id}/metrics/samples` | One metric's samples (`sort=-timestamp\|timestamp\|-value\|value`, capped `total_count` like traces) |
| `GET /api/v1/projects/{id}/metrics/samples/{sampleId}` | One sample plus its trace's errors, logs, spans and other metrics |
| `GET /api/v1/projects/{id}/metrics/attributes` | Attribute keys (with counts) and environments of a metric |
| `GET/POST /api/v1/projects/{id}/metric-monitors`, `GET/PUT/DELETE .../{monitorId}` | Metric monitors (writes are instance-admin) |

Metric reads take `name`, `type` and `unit` (exact; omit `unit` or pass
`any_unit=true` for any unit), `aggregate`, `group_by`, `attributes`,
`environment`, `period`, plus `sort`/`limit`/`offset` on samples. MCP
mirrors the reads as `list_project_metrics`, `get_metrics_overview`,
`get_metric_timeseries`, `get_metric_aggregates`, `list_metric_samples`
and `get_metric_sample`, respecting the caller's project grants.
Samples age out under the Storage metrics window (90 days by default,
per-project overridable) together with their rollups; monitor rows
never age out.

## Retention

Each project has a `retention_days` setting (default `0` = keep events
forever). A background sweeper
(`internal/retention`) deletes events older than that in bounded batches of
500 rows, so it never holds a long-running transaction that would stall
ingestion. **Issue summaries (title, counts, first/last seen) are a
separate table and are never deleted by retention** - only the individual
event rows backing them age out.

On top of that, Settings → Storage carries instance-wide cleanup windows
per data kind (events, transactions, logs, metrics, source maps by last use,
cron check-ins - in days, with per-project overrides; source maps default
to kept forever, check-ins and metrics to 90 days): the Storage page shows row counts per age bucket and per
project, previews exactly what a window would delete
(`POST /api/v1/storage/retention/preview`), and can run a cleanup
immediately in the background (`POST /api/v1/storage/retention/run`, status
at `GET /api/v1/storage/cleanup/status`) instead of waiting for the
scheduled sweep. (The `source-maps/gc` endpoint is a no-op safety net:
foreign keys already prevent orphaned source maps.)

## Automatic resolution

Projects can opt into auto-resolving issues that stop happening: set
`auto_resolve_after_seconds` (1h-30d, `0` = off by default) in project
settings. The background sweeper (`internal/autoresolve`) resolves
unresolved issues whose last event is older than that window, leaves an
activity note and an `issues.auto_resolved` audit entry, and uses a plain
resolve - the next event regresses the issue as usual. Reopening an issue by
hand suppresses auto-resolution for one window, so a human triage decision
is not immediately undone.

## Linked issue closure

Resolving an issue - from the issue page, a bulk update, an API call, or the
auto-resolve sweeper - also closes every external issue linked to it on the
project's forge. The status change is written first: resolution queues one
small durable job per link and returns immediately, so a forge outage, a
rate limit or a bad token can never block or roll back the local status.
A single background worker delivers closures in bounded batches with a pause
between calls, retries transient failures with backoff, and records a
`issues.forge_closed` audit entry on success. Reopening and resolving again
queues a fresh closure; removing an external link leaves the issue on the
forge untouched. If the project is relinked to a different repository, the
stored job is failed rather than closing an unrelated issue with the new
credentials.

## Storage

SQLite by default via `modernc.org/sqlite` (pure Go, no CGO - a single
static binary, no libsqlite3 to manage). WAL mode, `busy_timeout=5000`,
foreign keys on, and a capped connection pool (8), since SQLite has exactly
one writer regardless of pool size. Issue-counter updates run under
`BEGIN IMMEDIATE` to serialize concurrent ingestion correctly instead of
racing a read-then-write (see `internal/issues/store.go` and the concurrency
test in `internal/issues/store_test.go`, which fires 40 concurrent events at
the same fingerprint and checks the final count is exactly 40, with
`-race` clean).

Event search uses an FTS5 virtual table over message/exception
type/value on SQLite, kept in sync via triggers, so free-text search doesn't
scan every row.

**Postgres (optional):** set `SPLAT_DB_DRIVER=postgres` +
`SPLAT_DATABASE_URL` (see [`.env.example`](.env.example) and
[`compose.postgres.yaml`](compose.postgres.yaml), which runs a `postgres`
service alongside the app). Schema and migrations are ported 1:1
(`internal/database/migrations/postgres/`); timestamps stay RFC3339 TEXT on
both backends so every store query works unchanged. Backend differences are
isolated to small call sites: `?` placeholders are rebound to `$n`
(`internal/database.DB`), inserts use `RETURNING id` instead of
`LastInsertId`, issue upserts use a transaction + `SELECT ... FOR UPDATE`
instead of `BEGIN IMMEDIATE`, free-text search uses `ILIKE` (+ a GIN
tsvector index) instead of FTS5, and time bucketing uses `to_char` instead
of `strftime`. The `?`-placeholder queries in every store work on both
backends untouched thanks to the `database.DB` wrapper.

Settings shows live disk usage (database size + per-table row counts, per
project breakdowns and age buckets) with one-click **retention sweep now**
and **vacuum** (`GET /api/v1/storage`, `POST /api/v1/storage/sweep`,
`POST /api/v1/storage/vacuum`), the retention windows described under
Retention above.

SQLite databases created by this release use `PRAGMA auto_vacuum =
INCREMENTAL`, so each cleanup returns freed pages to the filesystem via
`PRAGMA incremental_vacuum` and a WAL checkpoint — no full-file rewrite.
Databases from older releases keep their original mode: the Storage page
offers a one-time **Compact database** action, which first checks that the
volume has roughly the database's size in free space (a full `VACUUM` writes
a copy), then rewrites the file into incremental mode. Once compacted, the
action disappears and subsequent cleanups reclaim space incrementally.
Postgres continues to rely on its own autovacuum (`VACUUM (ANALYZE)`) and
needs no compaction.

## Source maps

Upload a `.map` file per project + release + bundle URL (project page, or
`POST /api/v1/projects/{id}/sourcemaps` as JSON or multipart) and minified
JS frames in issue detail resolve to the original file/line, function name,
and surrounding source (from `sourcesContent`). Matching is exact-then-
suffix on the bundle URL, so `/static/app.min.js` matches a frame from
`https://cdn.example.com/static/app.min.js?v=2`; maps uploaded without a
release act as fallback. Re-uploading replaces; deleting returns frames to
minified. Maps are stored gzip-compressed and decoded on resolve; each
successful resolve stamps its last-used time, which the Storage source-map
retention window ages by (upload time when never resolved). The mappings
consumer is hand-rolled (base64-VLQ, no dependency).

## Release automation

Release lifecycle management lives on the wire-compatible organization route
under `/api/0/organizations/{org}/releases/` (a trailing slash is optional).
`POST` creates a version, `GET` lists versions, and `GET`/`PUT`/`DELETE` on
`{version}` read info, finalize (set `dateReleased`) and delete it. Commits
(`POST`/`GET .../commits`) and deploys (`POST`/`GET .../deploys`) attach the
build metadata a release CLI needs. `POST .../{version}/files/` takes a
source map as multipart (`file`, `filename`, `bundleUrl`) or JSON
(`content`, `filename`, `bundleUrl`); the chunk-upload and artifact-bundle
routes assemble maps sent in pieces by bundler plugins. All of them write
into the same per-project release registry and source-map store the UI uses.
The `{org}` segment is accepted but ignored - one instance has one
organization - and `projects` in a request body names project slugs
(defaulting to every project the credential may see).

**Auth.** Create an API key with the new `releases` scope under Settings →
API keys and pass it as `Authorization: Bearer <key>`, the same style the
event pipeline uses. `read`/`write` keys and assistant tokens do **not** open
this route, and the existing `/api/v1/...` session/key API is unchanged. A
key bound to one project stays inside that project's releases. Point your
release tooling at this instance's URL with that key as its auth token; any
organization slug works. Deletion answers `409` when the version is an
issue's first release or still has session health data, matching the
server-side guard that protects issue history and crash-free charts.

## API

Everything the SPA does goes through `GET/POST /api/v1/...` (session
cookie auth, `401` JSON when missing), documented by the embedded OpenAPI
3.1 spec at `GET /api/v1/openapi.json` - the TypeScript client in
`frontend/src/lib/api.ts` mirrors it. Press `⌘K`/`Ctrl+K` anywhere for the
command palette (navigation, page actions, project and issue search);
`g` then `d`/`i`/`t`/`p`/`s` jump to Dashboard/Issues/Triage/Projects/
Settings, and `?` opens the keyboard-shortcut help. The issue list accepts
a `release` parameter filtering on each issue's last-seen release, and
`POST /api/v1/issues/merge` (`{winnerId, loserIds}`) merges duplicate issues
from the same project into the winner.

**Saved views.** `GET/POST /api/v1/saved-views` (plus `PUT`/`DELETE`
`/api/v1/saved-views/{id}`) stores named filter sets per user session, owned
by their creator unless marked `shared`. Scope is `issues` or `logs`
(`projectId` applies to log views only), and `PUT
/api/v1/saved-views/{id}/default` marks a view as the default landing view
for its scope (`DELETE /api/v1/saved-views/default` clears it).

**Log filters.** `GET /api/v1/projects/{id}/logs` accepts `level`,
`environment`, `trace` and `q` (message substring), plus `attributes` for
conditions on the log's stored JSON attributes. Each of the four plain
filters takes any number of values: repeat the parameter or comma-separate
it (`?level=error,warn&environment=production,staging&trace=t1&trace=t2`).
Values inside one filter are OR-ed; different filters are AND-ed. Message
queries keep literal commas, so use repeated `q` parameters for several
substrings.

An attribute expression is a whitespace-separated list of conditions (extra
`AND` keywords are ignored), all of which must match:

| Condition | Matches |
| --- | --- |
| `service:api` | attribute equals a value |
| `status>400`, `status>=400`, `status<300`, `status<=300` | numeric comparison |
| `dur:10..20`, `name:a..z` | inclusive numeric or lexical range |
| `status:404,500`, `tags:[a, b]` | any of several values |

Keys may contain letters, digits, `_`, `.` and `-`; quote a value that has
spaces (`owner:"Ann Lee"`). Numeric comparisons only consider JSON numbers,
and everything works the same on SQLite and Postgres. Malformed expressions
return `400`. The Logs page offers these filters as text fields with
suggestions, and displays stored attribute values in full. Both filter
values and attribute conditions can be saved in a project log view.
**Project list query parameters.** `GET /api/v1/projects` keeps returning a
bare array when called with no parameters (the shape used by the sidebar and
pickers). Passing any parameter returns a paginated envelope (`items`,
`total_count`, `total_pages`, `page`, `per_page`). Supported filters:

- `query` - case-insensitive name/slug search.
- `platform` - one or more comma-separated platform ids, e.g.
  `python-django,node-express` (aliases such as `nodejs` are resolved).
- `seen` - keep projects with at least one issue whose `last_seen` falls inside
  the window: `24h`, `7d`, `30d`, `90d`. Longer windows are clamped to 90 days;
  invalid values disable the filter.
- `page` / `per_page` - 1-based page and page size (max 100).
- `stats_period` - include batched stats for the returned page (`24h`, `7d`, ...).

All filters run **after** access scoping, so admins, project-bound API keys and
team/member grants keep exactly the same visibility as the unfiltered list.

**Capped list totals.** The transaction and span list endpoints
(`GET /api/v1/projects/{id}/traces` - filterable by `?name=`, `?q=`
(name or trace ID substring), `?environment=`, `?release=`,
`?status=ok|failed`, `?min_duration_ms=` and `?sort=newest|oldest|longest|shortest|spans` -
and `GET /api/v1/projects/{id}/spans`, the latter also by
`?trace_id=`) take `limit`/`offset` and return `items`, `total_count`,
and `total_capped`. Counting every match on a large span or transaction
table is too slow, so `total_count` stops at **1000**: past that it is
`1000` and `total_capped` is `true`, meaning the total is a lower bound,
not an exact count. Clients must keep requesting pages until one comes
back short rather than deriving a last page from `total_count`. Issue and
project list totals are unchanged.

**Performance reads.** `GET /api/v1/projects/{id}/performance` returns the
current window plus a `previous` object for the equal-length preceding
window. `GET /api/v1/projects/{id}/queries` lists shapes with
`?period=1d|7d|30d|90d&sort=total|runs|avg|slowest` and the same capped-list
paging; `GET /api/v1/projects/{id}/queries/{hash}` returns the trend,
endpoints and slowest calls; `GET /api/v1/projects/{id}/endpoints` returns
the time breakdown. Query rollups are stored in UTC day buckets, so the
Queries window has day granularity; transaction and span lists keep their
exact time bounds.

**API keys** (`Authorization: Bearer egt_…`, managed in Settings, admin
session only) cover automation without a browser session: `ingest` posts
events to the Sentry endpoints without a DSN key, `read`/`write` use the
management API, `releases` opens the org-level release route. Keys are optionally bound to one project (confined to that
project's ingestion and reads; instance routes stay admin/unbound) and can
expire. Only SHA256 hashes are stored - the secret is shown once at
creation/rotation; rotate, revoke, or delete any time.

**Narrower child tokens.** A key with the `tokens:create` scope can create
other keys through `POST /api/v1/api-keys` by presenting its own Bearer
token (admin sessions still create ordinary root keys). The creating token
is derived from the request credential, never from the body, and is shown
by name/prefix in Settings and in each key's `createdBy` field. A child can
never exceed its creator: its scopes and plugin permissions must be
subsets, its project binding must stay within the creator's binding, and
its `expiresAt` cannot be later (an unexpiring child of a finite parent is
refused). Plugin permissions are comma-separated capability keys for
extension integrations; a child may keep only those its creator has.
Revoking or deleting a key revokes/deletes its entire subtree, and a child
stops validating if any ancestor is revoked or expired. Rotation keeps a
key in its place in the tree; listing, rotation, revocation and deletion
remain admin-session-only, so a leaked automation key cannot widen itself.

## MCP server

Splat exposes a [Model Context Protocol](https://modelcontextprotocol.io/)
endpoint at `POST /mcp` so an AI assistant can query and triage issues
without installing a separate bridge package. It is **disabled by
default**: while off, every request to `/mcp` returns `404`, including
unauthenticated ones. An admin turns it on under **Settings → MCP**
(instance setting `mcp_enabled`, stored in `instance_settings`).

**Authentication.** `/mcp` accepts a Bearer token only — session cookies
are ignored. Either use an existing API key (`egt_…`, with its usual
`read`/`write` scopes and project binding), or approve an assistant in the
browser: sign in, open **Assistants → Connect assistant**, name it, pick
`read` or `read`+`write`, optionally restrict it to specific projects,
and copy the one-time `mcp_…` token into the assistant's configuration.
Only the SHA256 hash is stored. The Assistants page lists every
connection you approved (prefix, scopes, project access, creation and
last-use time); **Edit** changes scopes and project access without
invalidating the token, and **Disconnect** revokes it immediately.

A browser-approved token acts as the approving user: it respects that
user's direct and team project grants, and ungranted projects read as
`404`. Its scopes are checked independently even if the approver is an
admin, and it cannot reach instance settings or key management. The
`read` scope covers only read tools; `write` adds the triage actions and
includes read. Per-project settings override the connection-wide scopes,
so one assistant can read project A while it may write project B.

Example client configuration (Streamable HTTP):

```json
{
  "mcpServers": {
    "splat": {
      "type": "http",
      "url": "https://errors.example.com/mcp",
      "headers": { "Authorization": "Bearer mcp_..." }
    }
  }
}
```

**Transport.** JSON-RPC 2.0 over HTTP: `initialize`, `ping`,
`tools/list`, and `tools/call` are supported on `POST`; notifications get
`202` with no body, `DELETE` acknowledges session teardown with `204`, and
other methods get `405`. The server is stateless, so no session id is
required. Tool results are text content carrying the same JSON the REST
API returns, truncated at 256 KiB (`get_issue` shrinks bulky fields such
as events, breadcrumbs and stacktrace frames first and names them in a
`truncatedFields` marker, preserving core issue fields and notes);
failures from the underlying endpoint
come back as tool errors (`isError: true`) so the assistant can report
them.

**Tools.** `list_projects`, `get_project`, `list_issues`, `get_issue`,
`list_project_logs`, `list_project_traces`, `get_trace`, `list_releases`,
`get_dashboard`, `get_project_overview` (read); `set_issue_status`,
`add_issue_note`, `delete_issue_note`, `bulk_update_issues`,
`update_project`, `send_test_event` (write). Each tool replays the
corresponding `/api/v1/...` request with the caller's token, so scopes,
project scoping, validation and audit behaviour stay identical to the
documented API as it evolves. `get_trace` results include the server-side
span summary described under Trace correlation, so an assistant can spot
repeated query shapes without fetching every span.

There is no npm package to publish and no MCP tool for changing retention —
that stays a browser-admin task.

## Users, teams and access control

Three instance roles: **admins** bypass every check; **members** only see
projects granted to them, directly (project page → Access card) or through
a **team** (Settings → Users & Teams → grant the team to projects) and can
triage them; **viewers** get the same grant scoping but are read-only -
write attempts are refused server-side. Grants
are binary - there are no per-project roles. Everything else follows:

- Dashboard, issue lists, and project lists scope to a member's or viewer's
  grants; an ungranted project reads as `404`, never `403`, so membership
  can't be probed. Members and viewers never reach Settings,
  user/team/key management, or project create/delete.
- Admins can also invite users by link (Settings → Users & Teams): the
  invite carries the email, username and role (admin, member or viewer),
  expires after 48 hours, and accepting it creates the account and signs
  the new user straight in. With an SMTP integration configured, the link
  is emailed to them as well.
- `SPLAT_ADMIN_USERNAME`/`SPLAT_ADMIN_PASSWORD` bootstrap the
  first admin only when no users exist. A `SPLAT_BOOTSTRAP_FILE` can seed
  that first admin (including its email) and initial projects instead - see
  [Bootstrap file](#bootstrap-file). Create the rest in the UI.
- Safety guards: the last user can't be deleted, admins can't be demoted
  (or change their own role), and admins can't delete their own account
  out from under their session.
- **Preferences**: each user picks a clock format under Preferences -
  follow the browser language, force 24-hour, or force 12-hour - and it
  applies to every timestamp in the UI.

**Two-factor authentication** (TOTP): each user enables it for
themselves on the Security page — scan the QR code with any
authenticator app, verify once, and store the ten single-use recovery
codes (each works once, shown only at setup). Sign-in becomes two
steps: password first, then the authenticator or a recovery code; the
password step mints a 5-minute signed challenge instead of a session,
and both steps share the login brute-force budget. Admins can require
2FA for every login (Settings → General): users without a factor
enroll one inline before their session is issued, and can never
disable it while required. Locked out (lost device, no codes)? An
admin resets 2FA per user in Settings → Users & Teams. TOTP secrets
are AES-256-GCM encrypted in the database (keyed by
`SPLAT_SESSION_SECRET`); recovery codes are stored as hashes. API keys
are separate automation credentials and are unaffected by 2FA.

With an SMTP integration configured, plain-text security emails go to the
affected user (when their account has an address) when 2FA is enabled or
disabled, when an admin resets it, when recovery codes are replaced, and
after five wrong second-factor codes in a 15-minute window (at most one
per window). Enabling 2FA also generates the first set of recovery codes;
replacing them later sends its own notice. Email is best-effort: no SMTP
setup means the change still succeeds.

**Passkeys** (WebAuthn): each user can add as many passkeys as they like
under Security — "Add passkey" asks the browser to create a discoverable
credential with user verification and excludes credentials already
registered. Existing passkeys can be renamed there too. "Sign in with a
passkey" at login then works without a username
or password, and a native autofill prompt appears in the username field on
browsers with conditional mediation support. A passkey is a possession plus
user-verification factor, so it satisfies the instance's "require 2FA"
policy on its own: no TOTP step follows a passkey login. Registration and
login ceremonies use single-use, HMAC-signed challenges with a five-minute
TTL and a nonce burned in the database; replaying an assertion cannot mint
a second session. Credentials are scoped to a Relying Party ID derived from
`SPLAT_PUBLIC_URL` (override with `SPLAT_WEBAUTHN_RPID` /
`SPLAT_WEBAUTHN_ORIGINS` when several domains serve the instance). Browsers
require a secure context and a real domain or `localhost` — passkeys do not
work on a bare IP address or over plaintext HTTP except on localhost.
Changing the RP ID leaves existing credentials unusable but never locks an
account: password or SSO sign-in still works.

A user can opt into **passwordless sign-in** under Security with a password
confirmation: password login is then refused for that account and ten
separate single-use recovery codes are issued (shown once, stored as
hashes). "Lost all your passkeys? Use a recovery code" on the login page
redeems one; the last passkey cannot be removed while passwordless is on,
and losing both passkeys and codes needs an admin reset in Settings → Users
& Teams. The reset removes all passkeys and codes, restores password login,
and asks the admin to set a fresh password. Passkey changes (added, removed,
passwordless on/off, codes replaced or admin reset) are audit-logged and
emailed to the user when an address and SMTP integration are configured.
API keys and SSO sessions are unaffected by passwordless mode.

**Single sign-on** (generic OIDC: Keycloak, Authentik, Google, …):
set `SPLAT_OIDC_ISSUER`, `SPLAT_OIDC_CLIENT_ID`, and
`SPLAT_OIDC_CLIENT_SECRET` (optionally `SPLAT_OIDC_NAME`,
`SPLAT_OIDC_SCOPES`, and `SPLAT_OIDC_ADDITIONAL_TRUSTED_AUDIENCES` for
tokens whose `aud` carries extra audiences), register
`{SPLAT_PUBLIC_URL}/api/v1/sso/callback` at the provider, and restart.
First login auto-provisions a member; a matching verified email links
a pre-created account (admins can set the email at user creation).
Admins can pre-create a passwordless SSO account ahead of its owner's
first sign-in (Settings → Users & Teams → Create SSO account, or
`POST /api/v1/users/sso`) with its role set right away, optionally
linking one exact identity by its SSO subject; an account already
linked to an identity cannot be entered by email from another one.
Set `SPLAT_OIDC_AUTO_PROVISION=false` to turn first-login creation
off: those pre-created accounts then work as an allowlist, and
unknown identities are refused at the callback.
To sync project access from IdP groups, set
`SPLAT_OIDC_GROUP_PROJECTS="shop-team=storefront,api;platform=storefront"`:
on every SSO login, direct grants on the mapped projects are granted
when a mapped group is present and removed when it is not (unmapped
projects and team grants are untouched; a `role@slug` token is
accepted and the role word ignored, since project access is a grant,
not a per-project role).
Local TOTP is bypassed for SSO sessions by default — MFA lives at the
provider. Set `SPLAT_OIDC_TRUST_PROVIDER_MFA=true` to require a local
TOTP step after SSO unless the ID token itself asserts MFA: an `amr`
entry of `mfa`, `otp`, `totp`, `hotp`, `sms`, `webauthn`, `hwk`, `swk`,
`fido2` or `u2f`, or an `acr` of `mfa`, `2fa`, `2`, `aal2`, `aal3`,
`eidas2`, `eidas3`, `urn:mace:incommon:iap:silver` or
`http://schemas.microsoft.com/claims/multipleauthn` (case-insensitive).
Users without a local factor enroll one inline at that point, so the
setting also works in SSO-only mode. Admins can disable password login in
Settings → General for SSO-only mode (refused until a provider is configured, so nobody locks the
instance out). Only RS256 ID tokens are accepted; the flow uses
HMAC-bound state, nonce, and PKCE, and every SSO sign-in is
audit-logged.

To let the IdP decide instance admins, set `SPLAT_OIDC_ADMIN_GROUPS`
to a comma- or semicolon-separated list of group names. Every SSO login
then sets the account's global role to admin iff a group from the ID
token matches, and to member otherwise; role changes are audit-logged.
The claim defaults to `groups` and can be changed with
`SPLAT_OIDC_GROUPS_CLAIM`. Leave `SPLAT_OIDC_ADMIN_GROUPS` unset to manage
roles in the UI instead — role sync is then disabled entirely. The
break-glass first admin is never demoted by group sync.

**Audit log** (Settings → Audit log, admins only): every sign-in
(success and failure), 2FA change, user/team/role change, settings
save, API key change, project change, and quota/policy change is
appended with actor, IP, and timestamp. Entries are never edited or
swept — retention is yours to decide. Filter by action prefix
(`auth.`, `users.`, …) in the UI or via
`GET /api/v1/audit-log?action=&limit=&offset=`.

**Ingestion quotas** (spike protection): instance defaults (5000
events/hour, 50000/day — Settings → General) with per-project
overrides on each project's Settings tab (`null` inherits, `0`
unlimited). Only stored error events count, over trailing hour/day
windows. Over-quota ingestion is rejected with `429` + `Retry-After`
(test events through the UI bypass quotas), and the operator is
alerted once per hour per project through the normal alert channels.
Usage and breach state are visible on the project page; every change
is audit-logged.

## Benchmark

```
$ go test -bench=. -benchmem -run '^$' ./internal/ingestion/...
BenchmarkIngestEventNewIssue-10     2905    412125 ns/op   33019 B/op   340 allocs/op
BenchmarkIngestEventSameIssue-10    3306    369861 ns/op   33399 B/op   335 allocs/op
```

(Apple M2 Pro, realistic payload: 4-frame stacktrace, 2 breadcrumbs, user/tags/
request context - see `internal/ingestion/bench_test.go`.) That's roughly
2,400-2,700 single-threaded events/sec against on-disk SQLite, which is far
beyond what a small app's worker processes will produce.

## Testing

```bash
go test ./...                 # unit + integration tests against temp SQLite DBs
go test -race ./...           # same, with the race detector
./tests/integration_sentry_sdk.sh   # real sentry-sdk client, real HTTP server
```

Covers: envelope/store/session parsing (including length-prefixed items with
embedded newlines), auth/project resolution, fingerprinting and grouping
edge cases, concurrent ingestion, migrations (idempotent re-open, FK
enforcement, on both SQLite and Postgres), FTS5/ILIKE search and pagination,
notification formatting/retry/
backoff/cooldowns across all channels and their independence from
each other, retention deletion vs. issue summary preservation, and
multi-user/team access scoping (grants, team grants, admin-only instance
routes, 404-not-403 for ungranted projects), invites, TOTP 2FA
(setup/verify/recovery codes, required-2FA enrollment, admin reset,
security emails and wrong-code alerts), WebAuthn
passkeys (discoverable credentials, conditional autofill, passwordless
opt-in with recovery codes, admin reset), OIDC
SSO (PKCE/state/nonce, auto-provisioning, email linking, amr/acr MFA
assertions), audit logging,
ingestion quotas (hourly/daily windows, 429 + breach alerts),
log/transaction ingestion and
per-trace assembly, performance query grouping and N+1 detection, cron
monitor check-ins and watchdog state, saved views (including per-scope
defaults), event forwarding, the read-only viewer role, forge issue creation and closure against stub APIs for
all four providers, the durable close queue (deduplication, bounded batches,
throttling, retry/failure and relink safety), and
JSON-escaping of untrusted event data (a regression test serializes an issue
with a `<script>` payload in the exception type/tags/project
name through the JSON API and asserts it never appears unescaped - stored
XSS is the main injection risk here, since exception messages and tags come
straight from the instrumented app; the Svelte frontend additionally renders
all API values as text, never as raw HTML).

## Deployment

**Docker:**

```bash
cp .env.example .env   # set SPLAT_SESSION_SECRET, SPLAT_ADMIN_USERNAME/PASSWORD
docker compose -f compose.sqlite.yaml up -d --build
# ...or with Postgres instead of SQLite:
docker compose -f compose.postgres.yaml up -d --build
```

Runs as a non-root user (uid 65532) on a `scratch` runtime image built
from `golang:1.27.5-alpine3.25` - no OS layer, so no OS CVEs to track,
with the CA bundle copied in for HTTPS notifications. SQLite data on
a named volume (or set `SPLAT_DB_DRIVER=postgres` +
`SPLAT_DATABASE_URL` in `.env` to use the bundled `postgres` service
instead - SQLite stays the default), health-checked via the binary's own
`-healthcheck` flag (the runtime image has no shell/curl for a traditional
`HEALTHCHECK`).

**Standalone binary**, no Docker:

```bash
make build
SPLAT_SESSION_SECRET=... SPLAT_ADMIN_USERNAME=... SPLAT_ADMIN_PASSWORD=... \
SPLAT_PUBLIC_URL=https://errors.example.com ./bin/splat
```

Put it behind a reverse proxy for TLS - see
[`deploy/Caddyfile`](deploy/Caddyfile) or [`deploy/nginx.conf`](deploy/nginx.conf).
Session cookies are `Secure` by default (`SPLAT_COOKIE_SECURE`); when a
proxy terminates TLS in front of Splat, also set `SPLAT_TRUSTED_PROXIES`
to the proxy's address range so rate limiting and audit logs record the
real client IP from `X-Forwarded-For` instead of the proxy's.

**Upgrading:** stop the container/process, replace the binary/image, start
it again - migrations in `internal/database/migrations/` run automatically
and are idempotent.

**Backup (SQLite):** the entire database is one file (plus its `-wal`/`-shm`
sidecars while running). Simplest safe backup:

```bash
sqlite3 /data/splat.db ".backup /backup/splat-$(date +%F).db"
```

(`.backup` is safe against a concurrently-running writer; `cp`-ing the file
directly while the server is live is not.) **Restore:** stop the server,
replace the file, start it again. **Backup (Postgres):** use `pg_dump` /
your provider's snapshots as usual.

## Health, metrics & security

- `GET /healthz` - liveness (`{"status":"ok"}`), no database touch.
- `GET /readyz` - readiness: pings the database, returns version + uptime,
  `503` when the DB is unreachable. `GET /api/v1/meta` exposes the same
  build metadata publicly.
- `GET /metrics` - Prometheus exposition (request counts by route, ingested
  / rejected events, DB gauges). Off unless `SPLAT_METRICS=1`.
- Every response carries a strict Content-Security-Policy (the SPA has no
  inline scripts or third-party fetches), `X-Frame-Options: DENY`, and
  `X-Robots-Tag: noindex, nofollow`, plus a deny-all `robots.txt`.
- Webhook URLs are SSRF-guarded at save time (no private/link-local
  targets); generic webhooks sign bodies with HMAC-SHA256. API keys store
  hashes only. Integration credentials (SMTP passwords, Telegram bot
  tokens, webhook URLs/secrets, routing overrides) and linked forge
  tokens are AES-256-GCM encrypted at rest, keyed by
  `SPLAT_SESSION_SECRET` - rotating that secret without re-encrypting
  makes existing secrets unreadable, so back it up with the database.

## What's deliberately not here

- No APM (custom product metrics, profiling, session replay, span search)
  - transactions and logs are ingested and viewable per project (recent
  transactions, per-trace-ID span waterfall, logs by level/text/trace/
  attribute, cron monitors),
  transaction counts roll up per release, and the project overview shows
  latency percentiles (p50/p75/p95/p99, overall + per transaction name)
  computed from the stored SDK-sampled transactions - but there is no
  sampling control, alerting, duration histograms, or cross-project
  queries. Operational Prometheus metrics at `GET
  /metrics` (`SPLAT_METRICS=1`) still exist. See Trace correlation
  above for linking out instead.
- No per-project roles - membership is binary (access or not, see Users,
  teams and access control above).

## Layout

```
cmd/server/            entrypoint, wiring, graceful shutdown
frontend/              Svelte 5 + shadcn-svelte SPA (bun, vite, tailwind,
                       layerchart charts); `bun run build` emits web/dist,
                       embedded in the binary
internal/sentryprotocol/  envelope + store + session parsing, auth/DSN parsing
internal/ingestion/    HTTP handlers for the Sentry-compatible endpoints
internal/issues/       fingerprinting, grouping, status transitions, notes
internal/events/       event storage, FTS5 (sqlite) / ILIKE (postgres) search
internal/dashboard/    aggregate queries behind the dashboard/stat panels
internal/sessions/     session ingestion, crash-free math, release rollups
internal/projects/     project CRUD, DSN/key rotation
internal/platforms/    per-framework setup snippets shown on a project's page
internal/notifications/   alert rules, durable per-channel queue
internal/email/        stdlib SMTP delivery
internal/telegram/ + internal/webhooks/   channel-specific formatting/delivery clients
internal/tracing/      trace_id -> external tracing backend URL correlation
internal/auth/         users, instance roles, login sessions, CSRF, TOTP 2FA, passkeys
internal/teams/        teams, memberships, project grants, access checks
internal/invites/      invite tokens, acceptance flow
internal/quotas/       ingestion quotas, hourly/daily windows, breach alerts
internal/audit/        append-only audit log (auth, users, settings, keys, …)
internal/sso/          generic OIDC login, PKCE/state/nonce, auto-provisioning
internal/secretbox/    AES-256-GCM encryption for stored credentials
internal/logs/         structured SDK log records, level/search/trace/attribute queries
internal/traces/       transactions and spans, per-trace assembly, performance rollups
internal/nplusone/     repeated-query detection that opens performance issues
internal/crons/        monitor check-ins, schedules, watchdog state
internal/feedback/     SDK feedback-widget submissions per project
internal/savedviews/   per-user saved issue/log filter views and landing defaults
internal/forwarding/   bounded async relay of accepted events to a second DSN
internal/selfreport/   dogfooding: Splat reports its own panics/5xx to a DSN
internal/forge/        GitHub/GitLab/Gitea/Forgejo issue APIs
internal/repolink/     linked repos and external issue links (storage)
internal/forgeclose/   durable, throttled closure of linked external issues
internal/apikeys/      Bearer keys, scopes, expiry, rotation, narrower child tokens
internal/mcp/          assistant connections, one-time tokens, instance switch
internal/sourcemaps/   upload + dependency-free v3 resolution
internal/storage/      usage reporting, manual sweep + vacuum
internal/metrics/      dependency-free Prometheus exposition
internal/retention/    bounded-batch event cleanup
internal/database/     sqlite (default) + postgres backends, embedded migrations
internal/httpserver/   routes, middleware, JSON API (/api/v1/), SPA serving
web/dist               built Svelte UI, embedded into the binary (gitignored)
examples/django/       settings snippet + a view that deliberately throws
examples/send_test_event.py   stdlib-only envelope poster (no SDK) for manual testing
tests/                 the real-SDK integration script
```

## License

[MIT](LICENSE)
