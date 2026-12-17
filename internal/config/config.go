// Package config loads runtime settings from environment variables.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Addr             string
	DatabasePath     string
	DatabaseURL      string
	DBDriver         string // "sqlite" (default) or "postgres"
	PublicURL        string // used to build DSNs and notification links, e.g. https://errors.example.com
	AdminUsername    string
	AdminPassword    string // only used to bootstrap the first admin user if none exists
	BootstrapFile    string // optional JSON bootstrap file (SPLAT_BOOTSTRAP_FILE)
	SessionSecret    string
	RetentionSweep   time.Duration
	AutoResolveSweep time.Duration
	ShutdownTimeout  time.Duration
	// OIDC SSO (generic provider via discovery). Empty issuer disables SSO.
	OIDCIssuer       string
	OIDCClientID     string
	OIDCClientSecret string
	OIDCName         string
	OIDCScopes       string
	// OIDCAdditionalTrustedAudiences are extra aud values accepted in ID
	// tokens (comma-separated in the environment).
	OIDCAdditionalTrustedAudiences []string
	// OIDCAdminGroups, when non-empty, makes SSO logins admins iff a
	// group from OIDCGroupsClaim matches. Empty leaves roles untouched.
	OIDCAdminGroups []string
	OIDCGroupsClaim string
	// OIDCAutoProvision creates a member account on first SSO login.
	// When false, only pre-created accounts (linked by subject, or by
	// verified email) can sign in - the allowlist mode.
	OIDCAutoProvision bool
	// OIDCGroupProjects maps IdP groups to project slugs whose direct
	// grants sync on every SSO login for mapped projects only.
	OIDCGroupProjects []GroupProjectMapping
	// OIDCTrustProviderMFA makes SSO logins pass an additional local TOTP
	// check unless the ID token asserts MFA via amr/acr. Off by default so
	// existing deployments keep trusting the provider as before.
	OIDCTrustProviderMFA bool
	// PasskeyRPID overrides the WebAuthn Relying Party ID. By default it is
	// the hostname of SPLAT_PUBLIC_URL (without scheme or port).
	PasskeyRPID string
	// PasskeyOrigins overrides the allowed WebAuthn origins (comma-separated).
	// By default only SPLAT_PUBLIC_URL's origin is accepted. Add an entry per
	// additional domain that serves this instance's UI.
	PasskeyOrigins []string
	// CookieSecure marks the session cookie Secure. True by default;
	// set SPLAT_COOKIE_SECURE=false for plaintext local http dev only.
	CookieSecure bool
	// TrustedProxies are the source networks allowed to assert the client
	// IP via X-Forwarded-For (SPLAT_TRUSTED_PROXIES, comma-separated IPs
	// or CIDRs). Empty (default) ignores forwarding headers entirely, so
	// rate limits and audit IPs use the TCP peer - which behind a reverse
	// proxy is the proxy itself for every client.
	TrustedProxies []netip.Prefix
	// AllowPrivateForwarding permits a project's forwarding target to point
	// at loopback/private/link-local hosts. Off by default, like the SSRF
	// guard on alert URLs; only useful for a relay inside a private network.
	AllowPrivateForwarding bool
	// MetricsEnabled exposes GET /metrics (Prometheus text format).
	// Off by default: the endpoint leaks operational counts.
	MetricsEnabled bool
	// SelfDSN, when set, makes Splat report its own errors (backend panics
	// and 5xx responses, frontend errors) - typically to the Splat instance
	// itself, i.e. dogfooding. Empty disables self-reporting.
	SelfDSN string
	// LogLevel is the slog level name (debug, info, warn, error).
	LogLevel string
	// NPlusOneEnabled controls derivation of performance issues from repeated
	// query spans. On by default so the trace list and issue stream agree.
	NPlusOneEnabled bool
	// NPlusOneMinQueries is how many same-shape queries in one transaction
	// open a performance issue. Default 3, matching the trace list's existing
	// repeated-span threshold.
	NPlusOneMinQueries int
	// NPlusOneMaxSpans bounds how many spans of one transaction are inspected.
	// Default 500, matching the traces store's own per-transaction cap.
	NPlusOneMaxSpans int
	// DisableTraceMetrics stops storing trace_metric (application
	// metric) samples. Off by default so existing SDK traffic starts
	// landing in the metrics views; reads of already-stored samples
	// are unaffected. (Not SPLAT_METRICS: that name is the Prometheus
	// endpoint switch.)
	DisableTraceMetrics bool
	// MetricMonitorSweep is how often metric monitors are evaluated.
	// Default 1m; each monitor still only reads at its window's
	// resolution (1m/5m/15m by window length).
	MetricMonitorSweep time.Duration
}

func Load() (Config, error) {
	c := Config{
		Addr:                           getenv("SPLAT_ADDR", ":8080"),
		DatabasePath:                   getenv("SPLAT_DB_PATH", "data/splat.db"),
		DatabaseURL:                    getenv("SPLAT_DATABASE_URL", ""),
		DBDriver:                       getenv("SPLAT_DB_DRIVER", "sqlite"),
		PublicURL:                      getenv("SPLAT_PUBLIC_URL", "http://localhost:8080"),
		AdminUsername:                  getenv("SPLAT_ADMIN_USERNAME", ""),
		AdminPassword:                  getenv("SPLAT_ADMIN_PASSWORD", ""),
		BootstrapFile:                  getenv("SPLAT_BOOTSTRAP_FILE", ""),
		SessionSecret:                  getenv("SPLAT_SESSION_SECRET", ""),
		RetentionSweep:                 getenvDuration("SPLAT_RETENTION_SWEEP", time.Hour),
		AutoResolveSweep:               getenvDuration("SPLAT_AUTO_RESOLVE_SWEEP", 5*time.Minute),
		OIDCIssuer:                     getenv("SPLAT_OIDC_ISSUER", ""),
		OIDCClientID:                   getenv("SPLAT_OIDC_CLIENT_ID", ""),
		OIDCClientSecret:               getenv("SPLAT_OIDC_CLIENT_SECRET", ""),
		OIDCName:                       getenv("SPLAT_OIDC_NAME", "SSO"),
		OIDCScopes:                     getenv("SPLAT_OIDC_SCOPES", "openid email profile"),
		OIDCAdditionalTrustedAudiences: splitCSV(oidcAdditionalAudiencesEnv()),
		ShutdownTimeout:                getenvDuration("SPLAT_SHUTDOWN_TIMEOUT", 10*time.Second),
		AllowPrivateForwarding:         getenvBool("SPLAT_ALLOW_PRIVATE_FORWARDING", false),
		MetricsEnabled:                 getenvBool("SPLAT_METRICS", false),
		SelfDSN:                        strings.TrimSpace(os.Getenv("SPLAT_SELF_DSN")),
		LogLevel:                       getenv("SPLAT_LOG_LEVEL", "info"),
		CookieSecure:                   getenvBool("SPLAT_COOKIE_SECURE", true),
		OIDCAdminGroups:                parseGroupList(getenvEither("", "SPLAT_OIDC_ADMIN_GROUPS", "OIDC_ADMIN_GROUPS")),
		OIDCAutoProvision:              getenvBoolEither(true, "SPLAT_OIDC_AUTO_PROVISION", "OIDC_AUTO_PROVISION"),
		OIDCGroupProjects:              parseGroupProjects(getenvEither("", "SPLAT_OIDC_GROUP_PROJECTS", "OIDC_GROUP_PROJECTS")),
		OIDCGroupsClaim:                getenvEither("groups", "SPLAT_OIDC_GROUPS_CLAIM", "OIDC_GROUPS_CLAIM"),
		DisableTraceMetrics:            !getenvBool("SPLAT_TRACE_METRICS_ENABLED", true),
		MetricMonitorSweep:             getenvDuration("SPLAT_METRIC_MONITOR_SWEEP", time.Minute),
		NPlusOneEnabled:                getenvBool("SPLAT_N_PLUS_ONE_ENABLED", true),
		NPlusOneMinQueries:             getenvPositiveInt("SPLAT_N_PLUS_ONE_MIN_QUERIES", 3),
		NPlusOneMaxSpans:               getenvPositiveInt("SPLAT_N_PLUS_ONE_MAX_SPANS", 500),
		OIDCTrustProviderMFA:           getenvBool("SPLAT_OIDC_TRUST_PROVIDER_MFA", false),
		PasskeyRPID:                    strings.TrimSpace(getenv("SPLAT_WEBAUTHN_RPID", "")),
		PasskeyOrigins:                 splitCSV(getenv("SPLAT_WEBAUTHN_ORIGINS", ""))}
	proxies, err := parseTrustedProxies(getenv("SPLAT_TRUSTED_PROXIES", ""))
	if err != nil {
		return c, err
	}
	c.TrustedProxies = proxies
	if c.SessionSecret == "" {
		return c, fmt.Errorf("SPLAT_SESSION_SECRET must be set (random 32+ byte string)")
	}
	if len([]byte(c.SessionSecret)) < 32 {
		return c, fmt.Errorf("SPLAT_SESSION_SECRET must be at least 32 bytes (got %d)", len([]byte(c.SessionSecret)))
	}
	switch c.DBDriver {
	case "", "sqlite":
		c.DBDriver = "sqlite"
	case "postgres", "postgresql", "pg":
		c.DBDriver = "postgres"
		if c.DatabaseURL == "" {
			return c, fmt.Errorf("SPLAT_DATABASE_URL must be set when SPLAT_DB_DRIVER=postgres")
		}
	default:
		return c, fmt.Errorf("unknown SPLAT_DB_DRIVER %q (want sqlite or postgres)", c.DBDriver)
	}
	return c, nil
}

// WebAuthnRP derives the passkey Relying Party ID and the origins whose
// ceremonies this instance accepts. The RP ID is the public host without a
// port; browsers require a registrable domain (or localhost) and reject bare
// IP addresses. The origin keeps the port, so local HTTPS-on-8080 setups
// still work. Explicit overrides allow multi-domain deployments.
func (c Config) WebAuthnRP() (string, []string, error) {
	u, err := url.Parse(strings.TrimSuffix(c.PublicURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", nil, fmt.Errorf("SPLAT_PUBLIC_URL must be an absolute URL for passkeys (got %q)", c.PublicURL)
	}
	rpID := u.Hostname()
	if override := strings.TrimSpace(c.PasskeyRPID); override != "" {
		rpID = override
	}
	origins := []string{u.Scheme + "://" + u.Host}
	if len(c.PasskeyOrigins) > 0 {
		origins = append([]string(nil), c.PasskeyOrigins...)
	}
	// A host:port is not a valid RP ID; strip it from the default too in
	// case a nonstandard PublicURL slipped through.
	if h, _, err := net.SplitHostPort(rpID); err == nil {
		rpID = h
	}
	if rpID == "" {
		return "", nil, fmt.Errorf("cannot determine passkey Relying Party ID from %q", c.PublicURL)
	}
	return rpID, origins, nil
}

// getenv reads a SPLAT_* variable, falling back when unset.
func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// oidcAdditionalAudiencesEnv reads the extra trusted audiences. The bare
// OIDC_ADDITIONAL_TRUSTED_AUDIENCES name is accepted as an alias for the
// SPLAT_-prefixed one.
func oidcAdditionalAudiencesEnv() string {
	if v := getenv("SPLAT_OIDC_ADDITIONAL_TRUSTED_AUDIENCES", ""); v != "" {
		return v
	}
	return os.Getenv("OIDC_ADDITIONAL_TRUSTED_AUDIENCES")
}

// splitCSV trims comma-separated entries and drops empty ones.
// parseTrustedProxies parses SPLAT_TRUSTED_PROXIES: comma-separated IPs
// or CIDRs whose X-Forwarded-For assertions clientIP may trust. A
// malformed entry is a hard error - silently ignoring a typo here would
// either disable proxy awareness or, worse, trust the wrong hops.
func parseTrustedProxies(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, entry := range splitCSV(v) {
		if strings.Contains(entry, "/") {
			p, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("SPLAT_TRUSTED_PROXIES: invalid CIDR %q: %w", entry, err)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("SPLAT_TRUSTED_PROXIES: invalid IP %q: %w", entry, err)
		}
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// getenvEither returns the first non-empty variable, so the bare OIDC_*
// spelling works alongside the canonical SPLAT_OIDC_* one.
func getenvEither(fallback string, keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return fallback
}

// GroupProjectMapping grants direct access to Projects (slugs) for
// members of one IdP group.
type GroupProjectMapping struct {
	Group    string   `json:"group"`
	Projects []string `json:"projects"`
}

// parseGroupProjects parses SPLAT_OIDC_GROUP_PROJECTS:
//
//	shop-team=storefront,api;platform=storefront
//
// Entries are semicolon-separated `group=slug,slug`. A `role@slug`
// token is accepted and the role word ignored (project access here is
// a grant, not a per-project role); malformed entries are skipped.
func parseGroupProjects(s string) []GroupProjectMapping {
	var out []GroupProjectMapping
	for _, entry := range strings.Split(s, ";") {
		group, list, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		var projects []string
		seen := map[string]bool{}
		for _, slug := range strings.Split(list, ",") {
			slug = strings.TrimSpace(slug)
			if i := strings.LastIndex(slug, "@"); i >= 0 && i < len(slug)-1 {
				slug = slug[i+1:]
			}
			if slug == "" || seen[slug] {
				continue
			}
			seen[slug] = true
			projects = append(projects, slug)
		}
		if len(projects) > 0 {
			out = append(out, GroupProjectMapping{Group: group, Projects: projects})
		}
	}
	return out
}

// getenvBoolEither reads a boolean from the first set variable among
// keys (canonical SPLAT_* first, bare alias second).
func getenvBoolEither(fallback bool, keys ...string) bool {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return getenvBool(key, fallback)
		}
	}
	return fallback
}

// parseGroupList splits a semicolon/comma-separated list of group names.
func parseGroupList(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func getenvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return fallback
}

func getenvBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// getenvPositiveInt reads a count that must be at least one. Invalid or
// non-positive values fall back so a typo can't silently disable detection.
func getenvPositiveInt(key string, fallback int) int {
	if n := getenvInt(key, fallback); n > 0 {
		return n
	}
	return fallback
}
