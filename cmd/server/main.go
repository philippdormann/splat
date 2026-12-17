// Command server runs the Errgotrack error-tracking collector and dashboard.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	// The scratch image has no system zoneinfo. Embedding the database keeps
	// cron monitors with named timezones working in the published container.
	_ "time/tzdata"

	"github.com/philippdormann/splat/internal/apikeys"
	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/autoresolve"
	"github.com/philippdormann/splat/internal/config"
	"github.com/philippdormann/splat/internal/crons"
	"github.com/philippdormann/splat/internal/dashboard"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/feedback"
	"github.com/philippdormann/splat/internal/forgeclose"
	"github.com/philippdormann/splat/internal/forwarding"
	"github.com/philippdormann/splat/internal/httpserver"
	"github.com/philippdormann/splat/internal/invites"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/mcp"
	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/nplusone"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/quotas"
	"github.com/philippdormann/splat/internal/releases"
	"github.com/philippdormann/splat/internal/repolink"
	"github.com/philippdormann/splat/internal/retention"
	"github.com/philippdormann/splat/internal/savedviews"
	"github.com/philippdormann/splat/internal/selfreport"
	"github.com/philippdormann/splat/internal/sessions"
	"github.com/philippdormann/splat/internal/sourcemaps"
	"github.com/philippdormann/splat/internal/sso"
	"github.com/philippdormann/splat/internal/storage"
	"github.com/philippdormann/splat/internal/teams"
	"github.com/philippdormann/splat/internal/tracemetrics"
	"github.com/philippdormann/splat/internal/traces"
	"github.com/philippdormann/splat/internal/tracing"
)

// version is stamped at build time via -ldflags "-X main.version=...".
// "dev" means a local un-stamped build.
var version = "dev"

// parseLogLevel maps SPLAT_LOG_LEVEL names to slog levels,
// defaulting to info on anything unrecognized.
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// runWorker runs fn until ctx is done, restarting it after a panic or
// an unexpected return with capped exponential backoff. The background
// workers are long-running loops that only return when ctx is done, so
// a return before that (or a panic) means the worker died: log it,
// report the panic, wait, and start it again instead of leaving the
// subsystem silently stopped until the next deploy.
func runWorker(ctx context.Context, name string, logger *slog.Logger, fn func()) {
	backoff := time.Second
	for {
		rec, stack := func() (rec any, stack []byte) {
			defer func() {
				if r := recover(); r != nil {
					rec = r
					stack = debug.Stack()
				}
			}()
			fn()
			return rec, stack
		}()
		if rec != nil {
			logger.Error("worker panic; restarting", "worker", name, "error", rec, "stack", string(stack))
			selfreport.CapturePanic(ctx, nil, rec)
		}
		if ctx.Err() != nil {
			return
		}
		if rec == nil {
			logger.Warn("worker exited unexpectedly; restarting", "worker", name)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

// runHealthcheck lets `splat -healthcheck` serve as a Docker HEALTHCHECK
// command: the scratch runtime image has no shell or curl, so the binary
// itself does the local GET /readyz and reports success via exit code.
// Readiness (not liveness) so a container with a dead database is
// reported unhealthy instead of silently receiving traffic.
func runHealthcheck() {
	addr := os.Getenv("SPLAT_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	host := strings.TrimPrefix(addr, ":")
	if host == addr {
		// The addr var was a bare host:port, use it as-is.
		host = addr
	} else {
		host = "localhost" + addr
	}
	resp, err := http.Get("http://" + host + "/readyz")
	if err != nil || resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
	resp.Body.Close()
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-healthcheck" {
		runHealthcheck()
		return
	}

	cfg, err := config.Load()
	if err != nil {
		slog.New(slog.NewJSONHandler(os.Stdout, nil)).Error("config", "error", err)
		os.Exit(1)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.LogLevel),
	}))

	// Opt-in dogfooding: report Splat's own errors to a Sentry-compatible
	// tracker (usually this instance). A broken DSN must never keep the
	// error tracker itself from starting, so it only disables reporting.
	if cfg.SelfDSN != "" {
		if err := selfreport.Init(cfg.SelfDSN, "splat@"+version); err != nil {
			logger.Warn("self-reporting disabled", "error", err)
		} else {
			defer selfreport.Flush(selfreport.FlushTimeout)
			logger.Info("self-reporting enabled")
		}
	}

	if cfg.DBDriver == "postgres" {
		logger.Info("database backend", "driver", "postgres")
	} else {
		if dir := filepath.Dir(cfg.DatabasePath); dir != "." {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				logger.Error("create db directory", "error", err)
				os.Exit(1)
			}
		}
	}

	var db *database.DB
	if cfg.DBDriver == "postgres" {
		db, err = database.OpenPostgres(cfg.DatabaseURL)
	} else {
		db, err = database.OpenSQLite(cfg.DatabasePath)
	}
	if err != nil {
		logger.Error("open database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	authStore := auth.NewStore(db, cfg.SessionSecret)
	projectStore := projects.NewStore(db)
	apiKeyStore := apikeys.NewStore(db)
	// Optional JSON bootstrap file (SPLAT_BOOTSTRAP_FILE): seed the first
	// admin and projects idempotently on startup. It runs before the
	// env-var admin below so a fresh instance can be seeded from the file
	// alone; on later restarts both are no-ops apart from re-applying the
	// file's admin email to the account with that username.
	if path := strings.TrimSpace(cfg.BootstrapFile); path != "" {
		if err := runBootstrap(logger, authStore, projectStore, apiKeyStore, path); err != nil {
			logger.Error("bootstrap file", "error", err, "path", path)
			os.Exit(1)
		}
	}
	if err := authStore.EnsureAdmin(cfg.AdminUsername, cfg.AdminPassword); err != nil {
		logger.Error("bootstrap admin", "error", err)
		os.Exit(1)
	}

	// Passkeys are tied to the public host and origin. A misconfiguration
	// disables the feature with a warning rather than taking the tracker
	// offline; password/SSO sign-in keeps working.
	var passkeyStore *auth.PasskeyStore
	rpID, origins, err := cfg.WebAuthnRP()
	if err != nil {
		logger.Warn("passkeys disabled", "error", err)
	} else if passkeyStore, err = auth.NewPasskeyStore(db, cfg.SessionSecret, rpID, origins); err != nil {
		logger.Warn("passkeys disabled", "error", err)
		passkeyStore = nil
	} else {
		logger.Info("passkeys configured", "rpId", rpID, "origins", origins)
	}

	notif := notifications.NewStore(db, logger, cfg.SessionSecret)
	// Seal any legacy plaintext integration secrets written before
	// at-rest encryption (best-effort: alerts still work without it).
	if n, err := notif.MigratePlaintextSecrets(); err != nil {
		logger.Warn("migrate integration secrets", "error", err)
	} else if n > 0 {
		logger.Info("sealed plaintext integration secrets", "rows", n)
	}

	quotaStore := quotas.NewStore(db)
	// Breach alerts reuse the normal alert channels (best-effort).
	quotaStore.Notify = func(ctx context.Context, projectID int64, projectName, projectURL, window string, used, limit int) {
		notif.NotifyQuotaBreach(ctx, projectName, projectURL, window, used, limit)
	}

	var ssoProvider *sso.Provider
	if cfg.OIDCIssuer != "" {
		if cfg.OIDCClientID == "" {
			logger.Error("sso misconfigured", "error", "SPLAT_OIDC_ISSUER is set but SPLAT_OIDC_CLIENT_ID is empty")
			os.Exit(1)
		}
		ssoProvider = sso.NewProvider(sso.Config{
			Issuer:              cfg.OIDCIssuer,
			ClientID:            cfg.OIDCClientID,
			ClientSecret:        cfg.OIDCClientSecret,
			Name:                cfg.OIDCName,
			Scopes:              cfg.OIDCScopes,
			RedirectURL:         strings.TrimSuffix(cfg.PublicURL, "/") + "/api/v1/sso/callback",
			AdditionalAudiences: cfg.OIDCAdditionalTrustedAudiences,
			AdminGroups:         cfg.OIDCAdminGroups,
			GroupsClaim:         cfg.OIDCGroupsClaim,
		}, cfg.SessionSecret)
		logger.Info("sso configured", "issuer", cfg.OIDCIssuer)
	}

	sweeper := retention.NewSweeper(db, logger)
	autoResolver := autoresolve.NewSweeper(db, logger)

	var reg *metrics.Registry
	if cfg.MetricsEnabled {
		reg = metrics.NewRegistry()
		logger.Info("prometheus metrics enabled", "path", "/metrics")
	}

	dbPath := ""
	if cfg.DBDriver != "postgres" {
		dbPath = cfg.DatabasePath
	}

	forwardingStore := forwarding.NewStore(db, cfg.SessionSecret, cfg.AllowPrivateForwarding)
	relay := forwarding.NewRelay(forwardingStore, logger, reg)
	relay.Start()
	defer relay.Close()

	repoLinks := repolink.NewStore(db, cfg.SessionSecret)
	if n, err := repoLinks.MigratePlaintextSecrets(); err != nil {
		logger.Warn("migrate repo tokens", "error", err)
	} else if n > 0 {
		logger.Info("sealed plaintext repo tokens", "rows", n)
	}
	// Resolutions enqueue external-issue closures here; the worker below
	// delivers them in bounded batches, independently of request handling.
	closer := forgeclose.NewQueue(db, repoLinks, logger)
	autoResolver.Closer = closer

	issueStore := issues.NewStore(db)
	cronStore := crons.NewStore(db, crons.Alerts{
		Issues: issueStore, Notifications: notif, Projects: projectStore,
		Logger: logger, PublicURL: cfg.PublicURL,
	})

	traceStore := traces.NewStore(db)
	// Spans written before query fingerprints existed are sealed in bounded
	// batches on startup; already-fingerprinted spans are skipped, so a
	// restart never recounts or blocks on a large history.
	if n, err := traceStore.BackfillQueryHashes(context.Background()); err != nil {
		logger.Warn("backfill query fingerprints", "error", err)
	} else if n > 0 {
		logger.Info("sealed legacy query spans", "count", n)
	}
	// Repeated query shapes become regular issues, so notification rules
	// deliver performance alerts through the same queue as error events.
	if cfg.NPlusOneEnabled {
		traceStore.SetObserver(nplusone.New(nplusone.Alerts{
			Issues: issueStore, Notifications: notif, Projects: projectStore,
			Logger: logger, PublicURL: cfg.PublicURL,
		}, nplusone.Config{
			MinQueries: cfg.NPlusOneMinQueries, MaxSpans: cfg.NPlusOneMaxSpans,
		}).Observe)
	}

	// Application metrics and their monitors: breaching monitors open
	// ordinary issues through the same alert stores as crons/N+1.
	metricStore := tracmetrics.NewStoreWithAlerts(db, tracmetrics.Alerts{
		Issues: issueStore, Notifications: notif, Projects: projectStore,
		Logger: logger, PublicURL: cfg.PublicURL,
	})

	storageStore := storage.NewStore(db, dbPath)
	cleanupJob := storage.NewCleanupJob()

	srv, err := httpserver.New(&httpserver.Server{
		Auth:                authStore,
		Passkeys:            passkeyStore,
		Projects:            projectStore,
		Issues:              issueStore,
		Events:              events.NewStore(db),
		Notifications:       notif,
		Dashboard:           dashboard.NewStore(db),
		Tracing:             tracing.NewStore(db),
		Retention:           sweeper,
		Storage:             storageStore,
		Cleanup:             cleanupJob,
		SourceMaps:          sourcemaps.NewStore(db),
		Releases:            releases.NewStore(db),
		Sessions:            sessions.NewStore(db),
		APIKeys:             apiKeyStore,
		Teams:               teams.NewStore(db),
		Audit:               audit.NewStore(db),
		Quotas:              quotaStore,
		Invites:             invites.NewStore(db),
		SSO:                 ssoProvider,
		SavedViews:          savedviews.NewStore(db),
		Logs:                logs.NewStore(db),
		Feedback:            feedback.NewStore(db),
		Traces:              traceStore,
		TraceMetrics:        metricStore,
		DisableTraceMetrics: cfg.DisableTraceMetrics,
		Crons:               cronStore,
		RepoLinks:           repoLinks,
		Forwarding:          forwardingStore,
		Relay:               relay,
		Closer:              closer,
		Metrics:             reg,
		MCP:                 mcp.NewStore(db),
		DB:                  db,
		Logger:              logger,
		PublicURL:           cfg.PublicURL,
		SelfDSN:             cfg.SelfDSN,
		CookieSecure:        cfg.CookieSecure,
		TrustedProxies:      cfg.TrustedProxies,
		Version:             version,

		// Provider MFA trust is opt-in; unset keeps the previous SSO behavior.
		OIDCTrustProviderMFA:     cfg.OIDCTrustProviderMFA,
		OIDCDisableAutoProvision: !cfg.OIDCAutoProvision,
		OIDCGroupProjects:        cfg.OIDCGroupProjects,
	})
	if err != nil {
		logger.Error("init http server", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if ssoProvider != nil {
		go runWorker(ctx, "sso discovery", logger, func() { ssoProvider.RunDiscovery(ctx, logger) })
	}

	go runWorker(ctx, "notification worker", logger, func() { notif.RunWorker(ctx, 5*time.Second) })

	go runWorker(ctx, "retention sweeper", logger, func() { sweeper.Run(ctx, cfg.RetentionSweep) })

	go runWorker(ctx, "storage retention", logger, func() { storageStore.RunRetentionWorker(ctx, db, cleanupJob, logger) })

	go runWorker(ctx, "autoresolve sweeper", logger, func() { autoResolver.Run(ctx, cfg.AutoResolveSweep) })
	go runWorker(ctx, "forge closer", logger, func() { closer.Run(ctx, 30*time.Second) })
	projectCleaner := projects.NewCleaner(db, logger)
	go runWorker(ctx, "project cleaner", logger, func() { projectCleaner.Run(ctx) })
	go runWorker(ctx, "cron store", logger, func() { cronStore.Run(ctx, 30*time.Second) })
	go runWorker(ctx, "metric monitors", logger, func() { metricStore.Run(ctx, cfg.MetricMonitorSweep) })

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("listening", "addr", cfg.Addr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
	}
}

// bootstrapTokenName is the stored API-key name prefix marking keys the
// bootstrap file manages. Dashboard-created keys never carry it and are
// never touched by reconciliation.
const bootstrapTokenName = "bootstrap:"

// bootstrapSecret resolves an inline secret or its *_file form (the
// Docker/Kubernetes secret pattern). Exactly one form must be set, and
// errors name the field without ever echoing a value.
func bootstrapSecret(field, inline, file string) (string, error) {
	if inline != "" && file != "" {
		return "", fmt.Errorf("bootstrap file: %s and %s_file must not both be set", field, field)
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("bootstrap file: read %s_file %q: %w", field, file, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return inline, nil
}

// runBootstrap reads a JSON bootstrap file and seeds the instance idempotently.
// Shape:
//
//	{
//	  "admin": {"username":"admin","password":"...","password_file":"/run/secrets/admin_password","email":"..."},
//	  "projects": [{"name":"app","slug":"app","platform":"python-django","defaultEnvironment":"production","retentionDays":30,"logo":"https://example.com/logo.png"}],
//	  "tokens": [{"name":"ci","token_file":"/run/secrets/ci_token","scopes":["read"],"projectSlug":"app","expiresAt":""}]
//	}
//
// The admin's email is stored on the seeded account (see
// auth.Store.EnsureAdminWithEmail); errors applying it fail startup rather
// than being discarded. Projects whose slug already exists are left
// untouched, and entries without a name or slug are skipped.
//
// Tokens are declarative: the file is the source of truth for the tokens
// it declares (stored under the "bootstrap:" name prefix). A new secret
// value rotates the token in place, changed scopes/project/expiry are
// applied, a declared name that disappears revokes its token (subtree
// included), and dashboard-created tokens are never touched. Any secret
// may come from a *_file path instead of inline.
func runBootstrap(logger *slog.Logger, authStore *auth.Store, projectStore *projects.Store, apiKeyStore *apikeys.Store, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read bootstrap file: %w", err)
	}
	var cfg struct {
		Admin struct {
			Username     string `json:"username"`
			Password     string `json:"password"`
			PasswordFile string `json:"password_file"`
			Email        string `json:"email"`
		} `json:"admin"`
		Projects []struct {
			Name               string `json:"name"`
			Slug               string `json:"slug"`
			Platform           string `json:"platform"`
			DefaultEnvironment string `json:"defaultEnvironment"`
			RetentionDays      int    `json:"retentionDays"`
			Logo               string `json:"logo"`
		} `json:"projects"`
		Tokens []struct {
			Name        string   `json:"name"`
			Token       string   `json:"token"`
			TokenFile   string   `json:"token_file"`
			Scopes      []string `json:"scopes"`
			ProjectSlug string   `json:"projectSlug"`
			ExpiresAt   string   `json:"expiresAt"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse bootstrap file: %w", err)
	}
	adminPassword, err := bootstrapSecret("admin.password", cfg.Admin.Password, cfg.Admin.PasswordFile)
	if err != nil {
		return err
	}
	if cfg.Admin.Username != "" || adminPassword != "" || cfg.Admin.Email != "" {
		if cfg.Admin.Username == "" || adminPassword == "" {
			return fmt.Errorf("bootstrap file: admin.username and admin.password (or password_file) must both be set")
		}
		if err := authStore.EnsureAdminWithEmail(cfg.Admin.Username, adminPassword, cfg.Admin.Email); err != nil {
			return err
		}
	}
	for _, p := range cfg.Projects {
		if p.Name == "" || p.Slug == "" {
			continue
		}
		if _, err := projectStore.GetBySlug(p.Slug); err == nil {
			continue // already exists
		}
		logo, err := projects.NormalizeLogo(p.Logo)
		if err != nil {
			return err
		}
		created, err := projectStore.Create(p.Name, p.Slug, p.DefaultEnvironment, p.Platform, p.RetentionDays)
		if err != nil {
			return err
		}
		if logo != "" {
			if err := projectStore.SetLogo(created.ID, logo); err != nil {
				return err
			}
		}
		logger.Info("bootstrapped project", "slug", p.Slug)
	}
	if err := reconcileBootstrapTokens(logger, projectStore, apiKeyStore, cfg.Tokens); err != nil {
		return err
	}
	return nil
}

// reconcileBootstrapTokens applies the declared token set: each declared
// name is created or rotated/updated in place under the bootstrap:
// prefix, and bootstrap-managed keys whose names vanished from the file
// are revoked. Dashboard tokens are left alone.
func reconcileBootstrapTokens(logger *slog.Logger, projectStore *projects.Store, apiKeyStore *apikeys.Store, tokens []struct {
	Name        string   `json:"name"`
	Token       string   `json:"token"`
	TokenFile   string   `json:"token_file"`
	Scopes      []string `json:"scopes"`
	ProjectSlug string   `json:"projectSlug"`
	ExpiresAt   string   `json:"expiresAt"`
}) error {
	declared := map[string]bool{}
	for _, tok := range tokens {
		name := strings.TrimSpace(tok.Name)
		if name == "" {
			return fmt.Errorf("bootstrap file: token entry without a name")
		}
		storedName := bootstrapTokenName + name
		if declared[storedName] {
			return fmt.Errorf("bootstrap file: duplicate token name %q", name)
		}
		declared[storedName] = true
		secret, err := bootstrapSecret("token", tok.Token, tok.TokenFile)
		if err != nil {
			return fmt.Errorf("bootstrap token %q: %w", name, err)
		}
		if secret == "" {
			return fmt.Errorf("bootstrap file: token %q needs token or token_file", name)
		}
		var projectID sql.NullInt64
		if tok.ProjectSlug != "" {
			p, err := projectStore.GetBySlug(tok.ProjectSlug)
			if err != nil {
				return fmt.Errorf("bootstrap token %q: project slug %q not found", name, tok.ProjectSlug)
			}
			projectID = sql.NullInt64{Int64: p.ID, Valid: true}
		}
		if existing, ok := apiKeyStore.FindByName(storedName); ok {
			if err := apiKeyStore.ApplyPreset(existing.ID, secret, projectID, tok.Scopes, tok.ExpiresAt); err != nil {
				return fmt.Errorf("bootstrap token %q: %w", name, err)
			}
		} else {
			if _, err := apiKeyStore.CreateWith(apikeys.CreateOptions{
				Name: storedName, Secret: secret, ProjectID: projectID,
				Scopes: tok.Scopes, ExpiresAt: tok.ExpiresAt,
			}); err != nil {
				return fmt.Errorf("bootstrap token %q: %w", name, err)
			}
			logger.Info("bootstrapped token", "name", name)
		}
	}
	// Revoke bootstrap-managed tokens the file no longer declares.
	keys, err := apiKeyStore.List()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !strings.HasPrefix(k.Name, bootstrapTokenName) || declared[k.Name] || k.Revoked {
			continue
		}
		if err := apiKeyStore.Revoke(k.ID); err != nil {
			return err
		}
		logger.Info("revoked bootstrap token removed from file", "name", strings.TrimPrefix(k.Name, bootstrapTokenName))
	}
	return nil
}
