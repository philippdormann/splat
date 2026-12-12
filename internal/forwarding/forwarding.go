// Package forwarding relays received ingestion payloads to an optional
// remote DSN configured per project. Relayed copies include events the
// local quota sheds: authentication and disabled projects gate the
// relay, local spike protection does not.
//
// Forwarding is opt-in and best-effort: the HTTP handlers only enqueue a
// bounded job, so ingesting an event never waits for the remote endpoint.
// Failures are logged and counted, never returned to the SDK. The DSN is
// sealed at rest with the same helper used for other project secrets.
package forwarding

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/secretbox"
	"github.com/philippdormann/splat/internal/webhooks"
)

// Config is the decrypted target for one project. DSN is never sent to the
// API layer: callers use View for a safe, key-free representation.
type Config struct {
	DSN    string
	HasDSN bool
}

// View is the API-facing shape of a project's forwarding configuration.
type View struct {
	HasDSN   bool   `json:"hasDsn"`
	Endpoint string `json:"endpoint"`
}

// Target is the parsed form of a DSN: where to POST and which key to send.
type Target struct {
	BaseURL   string // scheme://host[:port][/prefix], no credentials
	Endpoint  string // host[:port][/prefix], shown in the UI
	Key       string
	ProjectID string
}

// ParseTarget accepts the standard DSN shape scheme://key@host[/prefix]/id.
// A prefix is kept so projects hosted under a path work as well.
func ParseTarget(dsn string) (Target, error) {
	u, err := url.Parse(strings.TrimSpace(dsn))
	if err != nil {
		return Target{}, fmt.Errorf("invalid forwarding DSN: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Target{}, errors.New("forwarding DSN must use http or https")
	}
	if u.Hostname() == "" {
		return Target{}, errors.New("forwarding DSN has no host")
	}
	key := ""
	if u.User != nil {
		key = u.User.Username()
	}
	if key == "" {
		return Target{}, errors.New("forwarding DSN is missing a public key")
	}
	path := strings.TrimSuffix(u.Path, "/")
	idx := strings.LastIndex(path, "/")
	projectID := path[idx+1:]
	if projectID == "" {
		return Target{}, errors.New("forwarding DSN is missing a project id")
	}
	if _, err := strconv.ParseInt(projectID, 10, 64); err != nil {
		return Target{}, errors.New("forwarding DSN project id must be numeric")
	}
	prefix := path[:idx]
	return Target{
		BaseURL:   u.Scheme + "://" + u.Host + prefix,
		Endpoint:  strings.TrimPrefix(u.Host+prefix+"/"+projectID, "/"),
		Key:       key,
		ProjectID: projectID,
	}, nil
}

// ValidateDSN applies the same SSRF guard as admin-configured alert URLs.
// Private targets are only accepted behind an explicit opt-in env var.
func ValidateDSN(dsn string, allowPrivate bool) error {
	target, err := ParseTarget(dsn)
	if err != nil {
		return err
	}
	if allowPrivate {
		return nil
	}
	return webhooks.ValidateRemoteURL(target.BaseURL, "forwarding DSN")
}

// Store reads and writes the per-project DSN. Like other secret-bearing
// stores it owns the session secret instead of taking it from the API layer.
type Store struct {
	db           *database.DB
	secret       string
	allowPrivate bool
	relaysMu     sync.Mutex
	relays       []*Relay
}

func NewStore(db *database.DB, sessionSecret string, allowPrivate bool) *Store {
	return &Store{db: db, secret: sessionSecret, allowPrivate: allowPrivate}
}

func (s *Store) Get(projectID int64) (*Config, error) {
	var stored string
	err := s.db.QueryRow(`SELECT forward_dsn FROM projects WHERE id = ? AND deleting = 0`, projectID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, projects.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	dsn, err := secretbox.Decrypt(s.secret, stored)
	if err != nil {
		return nil, err
	}
	return &Config{DSN: dsn, HasDSN: dsn != ""}, nil
}

// View returns config minus the key so members with read access can see
// that forwarding is on without being able to reuse the target credential.
func (s *Store) View(projectID int64) (View, error) {
	cfg, err := s.Get(projectID)
	if err != nil {
		return View{}, err
	}
	v := View{HasDSN: cfg.HasDSN}
	if cfg.HasDSN {
		if target, err := ParseTarget(cfg.DSN); err == nil {
			v.Endpoint = target.Endpoint
		}
	}
	return v, nil
}

// Save replaces the project's DSN. An empty value turns forwarding off.
// The DSN is sealed before it reaches the database.
func (s *Store) Save(projectID int64, dsn string) error {
	dsn = strings.TrimSpace(dsn)
	if dsn != "" {
		if err := ValidateDSN(dsn, s.allowPrivate); err != nil {
			return err
		}
	}
	sealed, err := secretbox.Encrypt(s.secret, dsn)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE projects SET forward_dsn = ? WHERE id = ? AND deleting = 0`, sealed, projectID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return projects.ErrNotFound
	}
	s.invalidateRelayCaches(projectID)
	return nil
}

// invalidateRelayCaches drops any cached relay config for a project whose
// DSN was just replaced, so rotation or removal takes effect at once
// instead of after the cache TTL.
func (s *Store) invalidateRelayCaches(projectID int64) {
	s.relaysMu.Lock()
	relays := append([]*Relay(nil), s.relays...)
	s.relaysMu.Unlock()
	for _, r := range relays {
		if r == nil {
			continue
		}
		r.cacheMu.Lock()
		delete(r.cache, projectID)
		r.cacheMu.Unlock()
	}
}

const (
	// A bounded in-memory buffer keeps a slow remote from growing the
	// process without bound. Events past the ceiling are dropped, not
	// retried: ingestion latency always wins over completeness here.
	maxQueuedBytes = 32 << 20 // 32 MiB, counting queued and in-flight bodies
	queueSlots     = 512
	workers        = 4
	requestTimeout = 10 * time.Second
	configCacheTTL = 30 * time.Second
	closeTimeout   = 5 * time.Second
)

type job struct {
	projectID int64
	body      []byte
	auth      string
	envelope  bool
}

// Relay sends queued payloads to their project's target. Start must be
// called once; Close drains the queue, waiting at most closeTimeout for
// in-flight requests before cancelling them.
type Relay struct {
	store   *Store
	client  *http.Client
	logger  *slog.Logger
	metrics *metrics.Registry
	ctx     context.Context
	cancel  context.CancelFunc

	queue    chan job
	queued   atomic.Int64
	closed   atomic.Bool
	mu       sync.Mutex
	wg       sync.WaitGroup
	maxBytes int64

	cacheMu sync.Mutex
	cache   map[int64]cachedTarget
}

type resolvedTarget struct {
	cfg           *Config
	target        Target
	validationErr error
}

type cachedTarget struct {
	resolved resolvedTarget
	expires  time.Time
}

func NewRelay(store *Store, logger *slog.Logger, reg *metrics.Registry) *Relay {
	ctx, cancel := context.WithCancel(context.Background())
	relay := &Relay{
		store:   store,
		logger:  logger,
		metrics: reg,
		ctx:     ctx,
		cancel:  cancel,
		client: &http.Client{
			Timeout: requestTimeout,
			// Refuse to follow redirects: a validated target could
			// otherwise redirect into private/internal space and
			// forward the auth header cross-host.
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		queue:    make(chan job, queueSlots),
		maxBytes: maxQueuedBytes,
		cache:    make(map[int64]cachedTarget),
	}
	if store != nil {
		store.relaysMu.Lock()
		store.relays = append(store.relays, relay)
		store.relaysMu.Unlock()
	}
	return relay
}

func (r *Relay) Start() {
	if r == nil {
		return
	}
	for range workers {
		r.wg.Add(1)
		go r.worker()
	}
}

func (r *Relay) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if !r.closed.CompareAndSwap(false, true) {
		r.mu.Unlock()
		return
	}
	if r.queue != nil {
		close(r.queue)
	}
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(closeTimeout):
		if r.cancel != nil {
			r.cancel()
		}
	}
}

// Enqueue is non-blocking: a full queue drops the new event instead of
// making the ingestion request wait on a slow remote.
func (r *Relay) Enqueue(projectID int64, body []byte, auth string, envelope bool) {
	if r == nil || len(body) == 0 {
		return
	}
	size := int64(len(body))
	if size > r.maxBytes {
		r.drop("queue full")
		return
	}
	// mu guards the closed check and the send against Close closing
	// the queue, so a send on a closed channel is impossible. The
	// send is non-blocking, so holding mu cannot stall Close.
	r.mu.Lock()
	if r.closed.Load() {
		r.mu.Unlock()
		return
	}
	if r.queued.Add(size) > r.maxBytes {
		r.queued.Add(-size)
		r.mu.Unlock()
		r.drop("queue full")
		return
	}
	// body comes from a fresh readBody allocation and is not reused.
	select {
	case r.queue <- job{projectID: projectID, body: body, auth: auth, envelope: envelope}:
		r.mu.Unlock()
	default:
		r.queued.Add(-size)
		r.mu.Unlock()
		r.drop("queue full")
	}
}

func (r *Relay) drop(reason string) {
	if r.metrics != nil {
		r.metrics.Inc("splat_events_forward_dropped_total")
	}
	if r.logger != nil {
		r.logger.Warn("event forwarding dropped", "reason", reason)
	}
}

func (r *Relay) worker() {
	defer r.wg.Done()
	for j := range r.queue {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					r.fail("panic", fmt.Errorf("panic: %v\n%s", rec, debug.Stack()))
				}
			}()
			r.send(j)
		}()
		r.queued.Add(-int64(len(j.body)))
	}
}

// resolveTarget returns the project's decrypted config and parsed target,
// caching both, plus the SSRF validation result, for configCacheTTL so a
// busy project does not pay a database read, a decrypt and a DNS lookup
// per event. Save drops the entry when a DSN changes; the short TTL
// bounds staleness for any other change. On a read or parse error the
// returned stage names the failure for fail().
func (r *Relay) resolveTarget(projectID int64) (resolvedTarget, string, error) {
	r.cacheMu.Lock()
	if entry, ok := r.cache[projectID]; ok && time.Now().Before(entry.expires) {
		r.cacheMu.Unlock()
		return entry.resolved, "", nil
	}
	r.cacheMu.Unlock()

	cfg, err := r.store.Get(projectID)
	if err != nil {
		return resolvedTarget{}, "read config", err
	}
	resolved := resolvedTarget{cfg: cfg}
	if cfg.HasDSN {
		target, err := ParseTarget(cfg.DSN)
		if err != nil {
			return resolvedTarget{}, "parse config", err
		}
		resolved.target = target
		// The guard is applied again at send time so a host that changed to a
		// private address since Save is not contacted (the opt-in still wins).
		if !r.store.allowPrivate {
			resolved.validationErr = webhooks.ValidateRemoteURL(target.BaseURL, "forwarding DSN")
		}
	}
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[int64]cachedTarget)
	}
	r.cache[projectID] = cachedTarget{resolved: resolved, expires: time.Now().Add(configCacheTTL)}
	r.cacheMu.Unlock()
	return resolved, "", nil
}

func (r *Relay) send(j job) {
	resolved, stage, err := r.resolveTarget(j.projectID)
	if err != nil {
		r.fail(stage, err)
		return
	}
	cfg := resolved.cfg
	if !cfg.HasDSN {
		return
	}
	if resolved.validationErr != nil {
		r.fail("ssrf guard", resolved.validationErr)
		return
	}
	target := resolved.target

	path := "/api/" + target.ProjectID + "/store/"
	body := j.body
	contentType := "application/json"
	if j.envelope {
		path = "/api/" + target.ProjectID + "/envelope/"
		body = withTargetDSN(j.body, cfg.DSN)
		contentType = "application/x-sentry-envelope"
	}

	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		r.fail("build request", err)
		return
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Sentry-Auth", withKey(j.auth, target.Key))

	resp, err := r.client.Do(req)
	if err != nil {
		r.fail("send", err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
	resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		r.fail("send", fmt.Errorf("remote returned %s", resp.Status))
		return
	}
	if r.metrics != nil {
		r.metrics.Inc("splat_events_forwarded_total")
	}
}

func (r *Relay) fail(stage string, err error) {
	if r.metrics != nil {
		r.metrics.Inc("splat_events_forward_failed_total")
	}
	if r.logger != nil {
		r.logger.Warn("event forwarding failed", "stage", stage, "error", err)
	}
}

// withTargetDSN swaps only the envelope header's DSN. Every item header and
// payload, plus event_id and sent_at, stay byte-for-byte as received.
func withTargetDSN(body []byte, dsn string) []byte {
	nl := bytes.IndexByte(body, '\n')
	if nl < 0 {
		return body
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(body[:nl], &header); err != nil {
		return body
	}
	if header == nil { // a literal "null" header unmarshals without an error
		header = make(map[string]json.RawMessage)
	}
	quoted, err := json.Marshal(dsn)
	if err != nil {
		return body
	}
	header["dsn"] = quoted
	newHeader, err := json.Marshal(header)
	if err != nil {
		return body
	}
	out := make([]byte, 0, len(newHeader)+len(body)-nl)
	out = append(out, newHeader...)
	out = append(out, body[nl:]...)
	return out
}

// withKey replaces the public key in an X-Sentry-Auth header while keeping
// the SDK's own metadata (sentry_client, sentry_version, timestamps, ...).
func withKey(auth, key string) string {
	var parts []string
	seenKey, seenVersion := false, false
	for _, part := range strings.Split(strings.TrimPrefix(strings.TrimSpace(auth), "Sentry "), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, _, _ := strings.Cut(part, "=")
		switch strings.TrimSpace(name) {
		case "sentry_key":
			if !seenKey {
				parts = append(parts, "sentry_key="+key)
				seenKey = true
			}
		case "sentry_version":
			parts = append(parts, part)
			seenVersion = true
		default:
			parts = append(parts, part)
		}
	}
	if !seenKey {
		parts = append([]string{"sentry_key=" + key}, parts...)
	}
	if !seenVersion {
		parts = append([]string{"sentry_version=7"}, parts...)
	}
	return "Sentry " + strings.Join(parts, ", ")
}
