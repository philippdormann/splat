// Package ingestion implements the Sentry-compatible HTTP endpoints Django's
// official sentry-sdk posts to: the modern envelope endpoint and the legacy
// store endpoint. See internal/sentryprotocol for the wire format itself.
package ingestion

import (
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/apikeys"
	"github.com/philippdormann/splat/internal/crons"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/feedback"
	"github.com/philippdormann/splat/internal/forwarding"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/metrics"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/quotas"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/sessions"
	"github.com/philippdormann/splat/internal/strutil"
	"github.com/philippdormann/splat/internal/tracemetrics"
	"github.com/philippdormann/splat/internal/traces"
)

const maxBodyBytes = 2 << 20 // 2MiB: generous for a Django traceback + breadcrumbs, small enough to bound memory per request

type Handler struct {
	Projects      *projects.Store
	APIKeys       *apikeys.Store // optional: Bearer fallback for DSN-less ingestion
	Issues        *issues.Store
	Events        *events.Store
	Notifications *notifications.Store
	Sessions      *sessions.Store    // optional: nil disables session tracking
	Logs          *logs.Store        // optional: nil drops log items
	Traces        *traces.Store      // optional: nil drops transaction items
	Crons         *crons.Store       // optional: nil drops check-in items
	Feedback      *feedback.Store    // optional: nil drops feedback items
	TraceMetrics  *tracmetrics.Store // optional: nil drops trace_metric items
	// DisableTraceMetrics stops storing trace_metric samples even when
	// a store is wired (SPLAT_TRACE_METRICS_ENABLED=false). Zero value
	// keeps storing.
	DisableTraceMetrics bool
	Quotas              *quotas.Store     // optional: nil disables spike protection
	Forwarder           *forwarding.Relay // optional: nil disables per-project relay
	Metrics             *metrics.Registry
	Logger              *slog.Logger
	PublicURL           string
}

func (h *Handler) reject(w http.ResponseWriter, reason string, code int, msg string) {
	if h.Metrics != nil {
		h.Metrics.Inc("splat_events_rejected_total", reason)
	}
	http.Error(w, msg, code)
}

func (h *Handler) ingested() {
	if h.Metrics != nil {
		h.Metrics.Inc("splat_events_ingested_total")
	}
}

// counted increments an ingestion counter when metrics are enabled.
func (h *Handler) counted(name string) {
	if h.Metrics != nil {
		h.Metrics.Inc(name)
	}
}

// skipped counts an accepted-but-unstored envelope item type (profiles,
// replays, attachments, ...) so operators can observe what their SDKs
// send that this collector deliberately does not persist.
func (h *Handler) skipped(itemType string) {
	if h.Metrics == nil {
		return
	}
	if itemType == "" {
		itemType = "unknown"
	}
	h.Metrics.Inc("splat_envelope_items_skipped_total", itemType)
}

// skippedEntries counts malformed entries dropped while decoding a container
// item, so a skipped entry stays observable even though the rest of the
// batch is ingested normally.
func (h *Handler) skippedEntries(itemType string, n int) {
	for range n {
		h.skipped(itemType)
	}
}

// checkQuota enforces per-project ingestion quotas (spike protection).
// Over-quota projects get 429 + Retry-After; the quota store alerts the
// operator on fresh breaches. Only stored error events count toward
// usage, so session/log/transaction-only traffic never trips a quota.
func (h *Handler) checkQuota(w http.ResponseWriter, r *http.Request, project *projects.Project, pending int) bool {
	if h.Quotas == nil {
		return true
	}
	dec := h.Quotas.CheckWithPending(r.Context(), project.ID, project.Name, h.projectURL(project.ID), pending)
	if dec.Allowed {
		return true
	}
	h.Logger.Warn("project quota exceeded", "project", project.Slug, "window", dec.Window, "used", dec.Used, "limit", dec.Limit)
	w.Header().Set("Retry-After", strconv.Itoa(dec.RetryAfter))
	h.reject(w, "quota", http.StatusTooManyRequests, `{"error":"project quota exceeded"}`)
	return false
}

// forward hands the raw payload to the optional relay. It only enqueues:
// resolving the target, dialing and sending happen on worker goroutines, so
// a slow or unreachable remote can never hold up the SDK's request.
func (h *Handler) forward(r *http.Request, projectID int64, body []byte, envelope bool) {
	if h.Forwarder == nil {
		return
	}
	h.Forwarder.Enqueue(projectID, body, r.Header.Get("X-Sentry-Auth"), envelope)
}

func (h *Handler) projectURL(id int64) string {
	base := strings.TrimSuffix(h.PublicURL, "/")
	if base == "" {
		return ""
	}
	return base + "/projects/" + strconv.FormatInt(id, 10)
}

// Envelope handles POST /api/{project}/envelope/.
func (h *Handler) Envelope(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	env, err := sentryprotocol.ParseEnvelope(body)
	if err != nil {
		var tooLarge *sentryprotocol.PayloadTooLargeError
		if errors.As(err, &tooLarge) {
			h.reject(w, "payload_too_large", http.StatusRequestEntityTooLarge, `{"error":"payload too large"}`)
			return
		}
		h.Logger.Warn("envelope parse failed", "error", err)
		h.reject(w, "malformed_body", http.StatusBadRequest, `{"error":"malformed envelope"}`)
		return
	}

	authKey := authKeyFromRequest(r)
	if authKey == "" {
		authKey = sentryprotocol.KeyFromDSN(env.Header.DSN)
	}
	project, ok := h.resolveProject(w, r, authKey)
	if !ok {
		return
	}
	// Forward before the quota check: a relay is expected to mirror
	// what the SDK sent even when local spike protection sheds the
	// event (authentication and disabled projects still gate above).
	h.forward(r, project.ID, body, true)
	pendingEvents := 0
	for _, item := range env.Items {
		if item.Header.Type == "event" || item.Header.Type == "" {
			pendingEvents++
		}
	}
	if !h.checkQuota(w, r, project, pendingEvents) {
		return
	}

	eventID := env.Header.EventID
	for _, item := range env.Items {
		switch item.Header.Type {
		case "session":
			if h.Sessions != nil {
				if err := h.Sessions.UpsertSession(project.ID, item.Payload); err != nil {
					h.Logger.Warn("session item parse failed", "project", project.Slug, "error", err)
				}
			}
			continue
		case "sessions":
			if h.Sessions != nil {
				if err := h.Sessions.AddAggregates(project.ID, item.Payload); err != nil {
					h.Logger.Warn("session aggregates parse failed", "project", project.Slug, "error", err)
				}
			}
			continue
		case "log":
			if h.Logs != nil {
				batch, err := sentryprotocol.ParseLogBatch(item.Payload)
				if err != nil {
					h.Logger.Warn("log batch parse failed", "project", project.Slug, "error", err)
				} else {
					h.skippedEntries("log", batch.Skipped)
					if err := h.Logs.InsertBatch(project.ID, project.DefaultEnvironment, batch); err != nil {
						h.Logger.Error("log batch insert failed", "error", err, "project", project.Slug)
					} else {
						h.counted("splat_logs_ingested_total")
					}
				}
			}
			continue
		case "transaction":
			if h.Traces != nil {
				txn, err := sentryprotocol.ParseTransaction(item.Payload)
				if err != nil {
					h.Logger.Warn("transaction parse failed", "project", project.Slug, "error", err)
				} else if !txn.Stale() {
					if txn.EventID == "" {
						txn.EventID = eventID
					}
					if err := h.Traces.Insert(project.ID, project.DefaultEnvironment, txn); err != nil {
						h.Logger.Error("transaction insert failed", "error", err, "project", project.Slug)
					} else {
						h.counted("splat_transactions_ingested_total")
					}
				}
			}
			continue
		case "span":
			if h.Traces != nil {
				container, err := sentryprotocol.ParseSpanContainer(item.Payload)
				if err != nil {
					h.Logger.Warn("span container parse failed", "project", project.Slug, "error", err)
				} else {
					h.skippedEntries("span", container.Skipped)
					stored, err := h.Traces.IngestSpans(project.ID, project.DefaultEnvironment, container.Items)
					if err != nil {
						h.Logger.Error("streamed span insert failed", "error", err, "project", project.Slug)
					} else {
						for range stored {
							h.counted("splat_spans_ingested_total")
						}
					}
				}
			}
			continue
		case "feedback":
			if h.Feedback == nil {
				h.skipped("feedback")
				continue
			}
			ev, err := sentryprotocol.ParseEventPayload(item.Payload)
			if err != nil {
				h.Logger.Warn("feedback item parse failed", "project", project.Slug, "error", err)
				continue
			}
			fb := feedback.Entry{
				EventID:     ev.EventID,
				Environment: ev.Environment,
				CreatedAt:   time.Now().UTC(),
			}
			if fb.EventID == "" {
				fb.EventID = eventID
			}
			var associatedIssueID int64
			// Extract Sentry's contexts.feedback fields.
			if len(ev.Contexts) > 0 {
				var wrapper struct {
					Feedback struct {
						Name              string `json:"name"`
						Email             string `json:"email"`
						Message           string `json:"message"`
						Comments          string `json:"comments"`
						URL               string `json:"url"`
						AssociatedEventID string `json:"associated_event_id"`
					} `json:"feedback"`
				}
				if err := json.Unmarshal(ev.Contexts, &wrapper); err == nil {
					f := wrapper.Feedback
					if f.Message == "" {
						f.Message = f.Comments
					}
					fb.Name = f.Name
					fb.Email = f.Email
					fb.Message = f.Message
					fb.URL = f.URL
					// Link to the issue behind the associated event when that
					// event was ingested into this project (best-effort: the
					// widget can reference an event we never saw, or one from
					// another project - both just stay unlinked).
					if f.AssociatedEventID != "" && h.Events != nil {
						if assoc, err := h.Events.Get(f.AssociatedEventID); err == nil &&
							assoc.ProjectID == project.ID {
							associatedIssueID = assoc.IssueID
						}
					}
				}
			}
			if fb.Message == "" {
				fb.Message = ev.Message.Text
			}
			if _, err := h.Feedback.Insert(project.ID, project.DefaultEnvironment, fb.EventID, fb.Name, fb.Email, fb.Message, fb.URL, fb.Environment, associatedIssueID); err != nil {
				h.Logger.Error("feedback insert failed", "project", project.Slug, "error", err)
			} else {
				h.counted("splat_feedback_ingested_total")
				// Feedback counts as an event for alerting: a rule's
				// new-event trigger fires for it when it is linked to
				// an issue (unlinked feedback has no issue to alert on).
				if associatedIssueID > 0 && h.Notifications != nil {
					if iss, err := h.Issues.Get(associatedIssueID); err == nil && iss != nil {
						h.Notifications.Evaluate(r.Context(), notifications.AlertEvent{
							IssueID:       iss.ID,
							ProjectID:     project.ID,
							ProjectName:   project.Name,
							Environment:   strutil.FirstNonEmpty(fb.Environment, iss.Environment),
							ExceptionType: iss.ExceptionType,
							Message:       strutil.FirstNonEmpty(fb.Message, iss.ExceptionValue),
							Level:         iss.Level,
							EventCount:    iss.EventCount,
							Status:        string(iss.Status),
							Timestamp:     fb.CreatedAt,
							IssueURL:      fmt.Sprintf("%s/issues/%d", h.PublicURL, iss.ID),
							EventID:       fb.EventID,
							EventKind:     "feedback",
						})
					}
				}
			}
			continue
		case "trace_metric":
			if h.TraceMetrics == nil || h.DisableTraceMetrics {
				h.skipped("trace_metric")
				continue
			}
			batch, err := sentryprotocol.ParseTraceMetricBatch(item.Payload)
			if err != nil {
				h.Logger.Warn("trace metric batch parse failed", "project", project.Slug, "error", err)
				continue
			}
			h.skippedEntries("trace_metric", batch.Skipped)
			// Dedupe retried envelopes: identical payloads under the
			// same envelope event id store their samples once.
			sum := sha1.Sum(item.Payload)
			dedupe := hex.EncodeToString(sum[:]) + ":" + eventID
			stored, dropped, err := h.TraceMetrics.InsertBatch(project.ID, project.DefaultEnvironment, batch, dedupe)
			if err != nil {
				h.Logger.Error("trace metric insert failed", "error", err, "project", project.Slug)
			} else {
				h.skippedEntries("trace_metric", dropped)
				for range stored {
					h.counted("splat_trace_metrics_ingested_total")
				}
			}
			continue
		case "check_in":
			if h.Crons == nil {
				h.skipped("check_in")
				continue
			}
			in, err := sentryprotocol.ParseCheckIn(item.Payload)
			if err != nil {
				h.Logger.Warn("check-in parse failed", "project", project.Slug, "error", err)
				continue
			}
			if err := h.Crons.Ingest(r.Context(), project, in); err != nil {
				h.Logger.Error("check-in ingest failed", "project", project.Slug, "monitor", in.MonitorSlug, "error", err)
			} else {
				h.counted("splat_cron_checkins_ingested_total")
			}
			continue
		case "event", "":
		default:
			// Accepted but not stored: attachments, profiles, replays,
			// client reports, minidumps.
			// Counted so operators can see what their SDKs are sending.
			h.skipped(item.Header.Type)
			continue
		}
		ev, err := sentryprotocol.ParseEventPayload(item.Payload)
		if err != nil {
			h.Logger.Warn("event item parse failed", "project", project.Slug, "error", err)
			continue
		}
		if ev.EventID == "" {
			ev.EventID = eventID
		}
		if h.ingestEvent(r.Context(), project, ev) != nil {
			h.ingested()
		}
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":"%s"}`, eventID)
}

// Store handles POST /api/{project}/store/, the legacy pre-envelope
// endpoint some SDK configurations and versions still use: a bare event
// JSON body, no envelope wrapper.
func (h *Handler) Store(w http.ResponseWriter, r *http.Request) {
	body, ok := h.readBody(w, r)
	if !ok {
		return
	}
	authKey := authKeyFromRequest(r)
	project, ok := h.resolveProject(w, r, authKey)
	if !ok {
		return
	}
	// Forward before the quota check, as in Envelope: local shedding
	// must not stop the relay copy from reaching the target.
	h.forward(r, project.ID, body, false)
	if !h.checkQuota(w, r, project, 1) {
		return
	}
	ev, err := sentryprotocol.ParseEventPayload(body)
	if err != nil {
		h.Logger.Warn("store event parse failed", "project", project.Slug, "error", err)
		h.reject(w, "malformed_body", http.StatusBadRequest, `{"error":"malformed event"}`)
		return
	}
	if ev.EventID == "" {
		var err error
		if ev.EventID, err = strutil.NewID(); err != nil {
			h.reject(w, "id_generation_failed", http.StatusInternalServerError, `{"error":"id generation failed"}`)
			return
		}
	}
	if h.ingestEvent(r.Context(), project, ev) != nil {
		h.ingested()
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id":"%s"}`, ev.EventID)
}

func (h *Handler) readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var reader io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			h.reject(w, "malformed_body", http.StatusBadRequest, `{"error":"invalid gzip body"}`)
			return nil, false
		}
		defer gz.Close()
		// Cap decompressed bytes: MaxBytesReader only limits the
		// compressed stream, so bound the bomb here.
		reader = io.LimitReader(gz, maxBodyBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.reject(w, "payload_too_large", http.StatusRequestEntityTooLarge, `{"error":"payload too large"}`)
		} else {
			h.reject(w, "malformed_body", http.StatusBadRequest, `{"error":"could not read body"}`)
		}
		return nil, false
	}
	if len(body) > maxBodyBytes {
		h.reject(w, "payload_too_large", http.StatusRequestEntityTooLarge, `{"error":"payload too large"}`)
		return nil, false
	}
	return body, true
}

func (h *Handler) resolveProject(w http.ResponseWriter, r *http.Request, authKey string) (*projects.Project, bool) {
	if authKey == "" {
		// No DSN credential at all: a Bearer API key with ingest scope
		// authenticates by path project id instead.
		return h.resolveProjectByKey(w, r)
	}
	project, err := h.Projects.GetByPublicKey(authKey)
	if err != nil {
		// Wrong DSN key, but maybe a Bearer API key was also sent.
		// Only attempt the Bearer fallback when a token is present:
		// resolveProjectByKey writes its own rejection, so calling it
		// unconditionally would produce two responses (superfluous
		// WriteHeader) for the common wrong-key/no-Bearer case.
		if apikeys.BearerToken(r) != "" {
			if p, ok := h.resolveProjectByKey(w, r); ok {
				return p, true
			}
			return nil, false
		}
		h.reject(w, "auth", http.StatusUnauthorized, `{"error":"invalid project key"}`)
		return nil, false
	}
	if !project.Enabled {
		h.reject(w, "project_disabled", http.StatusForbidden, `{"error":"project disabled"}`)
		return nil, false
	}
	// The URL's {project} segment is the DSN's numeric project id; verify
	// it matches the key's actual project so one key can't be replayed
	// against another project's ingestion path.
	if idStr := r.PathValue("project"); idStr != "" {
		if id, err := strconv.ParseInt(idStr, 10, 64); err == nil && id != project.ID {
			h.reject(w, "project_mismatch", http.StatusUnauthorized, `{"error":"project key does not match project id"}`)
			return nil, false
		}
	}
	return project, true
}

// resolveProjectByKey authenticates ingestion with a Bearer API key instead
// of the DSN public key. The path's numeric project id selects the project,
// so the key's project binding (if any) is enforced against it - a key
// bound to project A cannot ingest into project B.
func (h *Handler) resolveProjectByKey(w http.ResponseWriter, r *http.Request) (*projects.Project, bool) {
	secret := apikeys.BearerToken(r)
	if secret == "" || h.APIKeys == nil {
		h.reject(w, "auth", http.StatusUnauthorized, `{"error":"missing authentication"}`)
		return nil, false
	}
	k, err := h.APIKeys.Validate(secret)
	if err != nil || !k.HasScope(apikeys.ScopeIngest) {
		h.reject(w, "auth", http.StatusUnauthorized, `{"error":"invalid project key"}`)
		return nil, false
	}
	id, err := strconv.ParseInt(r.PathValue("project"), 10, 64)
	if err != nil {
		h.reject(w, "auth", http.StatusUnauthorized, `{"error":"invalid project id"}`)
		return nil, false
	}
	if k.ProjectID.Valid && k.ProjectID.Int64 != id {
		h.reject(w, "project_mismatch", http.StatusForbidden, `{"error":"key not valid for this project"}`)
		return nil, false
	}
	project, err := h.Projects.Get(id)
	if err != nil || !project.Enabled {
		h.reject(w, "auth", http.StatusUnauthorized, `{"error":"invalid project key"}`)
		return nil, false
	}
	h.APIKeys.TouchLastUsed(k.ID)
	return project, true
}

func authKeyFromRequest(r *http.Request) string {
	if auth := r.Header.Get("X-Sentry-Auth"); auth != "" {
		return sentryprotocol.ParseAuthHeader(auth)
	}
	return r.URL.Query().Get("sentry_key")
}

// traceIDFromEventContexts extracts contexts.trace.trace_id from a parsed
// event, or "" when the SDK captured no distributed tracing info.
func traceIDFromEventContexts(raw json.RawMessage) string {
	var wrapper struct {
		Trace struct {
			TraceID string `json:"trace_id"`
		} `json:"trace"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &wrapper) != nil {
		return ""
	}
	return wrapper.Trace.TraceID
}

// ingestEvent persists one parsed Sentry event, groups it into an issue,
// and evaluates it for notification. Errors are logged, not surfaced to the
// client: the SDK fires-and-forgets, and a 5xx just trains it to retry the
// exact payload, which doesn't help either side.
func (h *Handler) ingestEvent(ctx context.Context, project *projects.Project, ev *sentryprotocol.Event) *issues.UpsertResult {
	// Relay drops an event from before 1970; storing one would make the
	// issue timeline start decades before the project existed.
	if sentryprotocol.IsStale(ev.Timestamp) {
		h.Logger.Warn("event timestamp before 1970, dropping", "project", project.Slug)
		return nil
	}
	ts := ev.ParsedTimestamp()
	environment := ev.Environment
	if environment == "" {
		environment = project.DefaultEnvironment
	}
	environment = sentryprotocol.Clamp(environment, sentryprotocol.MaxEnvironment)
	level := sentryprotocol.NormalizeLevel(ev.Level, "error")
	level = sentryprotocol.Clamp(level, sentryprotocol.MaxLevel)
	release := sentryprotocol.Clamp(ev.Release, sentryprotocol.MaxRelease)

	excType, excValue, culprit := summarize(ev)
	title := issueTitle(excType, excValue, ev.Message.Text)
	fingerprint := issues.Fingerprint(ev)

	result, err := h.Issues.Upsert(ctx, project.ID, fingerprint, title, excType, excValue, culprit, level, environment, release, ts)
	if err != nil {
		h.Logger.Error("issue upsert failed", "error", err, "project", project.Slug)
		return nil
	}
	traceID := traceIDFromEventContexts(ev.Contexts)
	if traceID != "" {
		if err := h.Issues.SetLatestTraceID(result.Issue.ID, traceID); err != nil {
			h.Logger.Error("issue trace id update failed", "error", err, "project", project.Slug)
		}
	}

	tagsJSON, _ := json.Marshal(ev.Tags)
	breadcrumbsJSON, _ := json.Marshal(ev.Breadcrumbs)
	record := &events.Event{
		EventID:         sentryprotocol.Clamp(ev.EventID, sentryprotocol.MaxEventID),
		IssueID:         result.Issue.ID,
		ProjectID:       project.ID,
		Environment:     environment,
		Release:         release,
		Timestamp:       ts,
		Message:         sentryprotocol.Clamp(strutil.FirstNonEmpty(ev.Message.Text, excValue), sentryprotocol.MaxEventMessage),
		ExceptionType:   sentryprotocol.Clamp(excType, sentryprotocol.MaxName),
		ExceptionValue:  sentryprotocol.Clamp(excValue, sentryprotocol.MaxExceptionValue),
		Culprit:         sentryprotocol.Clamp(culprit, sentryprotocol.MaxName),
		TransactionName: sentryprotocol.Clamp(ev.Transaction, sentryprotocol.MaxName),
		StacktraceJSON:  orEmptyObject(marshalOrNil(ev.Exception)),
		TagsJSON:        orEmptyObject(tagsJSON),
		ExtraJSON:       orEmptyObject(ev.Extra),
		BreadcrumbsJSON: orEmptyObject(breadcrumbsJSON),
		UserJSON:        orEmptyObject(ev.User),
		SDKJSON:         orEmptyObject(ev.SDK),
		RequestJSON:     orEmptyObject(ev.Request),
		ContextsJSON:    orEmptyObject(ev.Contexts),
		TraceID:         sentryprotocol.Clamp(traceID, sentryprotocol.MaxTraceID),
	}
	if err := h.Events.Insert(record); err != nil {
		h.Logger.Error("event insert failed", "error", err, "project", project.Slug)
		return nil
	}

	h.Notifications.Evaluate(ctx, notifications.AlertEvent{
		IssueID:       result.Issue.ID,
		ProjectID:     project.ID,
		ProjectName:   project.Name,
		Environment:   environment,
		ExceptionType: excType,
		Message:       strutil.FirstNonEmpty(excValue, ev.Message.Text),
		Level:         result.Issue.Level,
		EventCount:    result.Issue.EventCount,
		IsNew:         result.IsNew,
		Reopened:      result.Reopened,
		Status:        string(result.Issue.Status),
		Timestamp:     ts,
		IssueURL:      fmt.Sprintf("%s/issues/%d", h.PublicURL, result.Issue.ID),
		EventID:       record.EventID,
		EventKind:     "event",
	})
	return result
}

// SendTestEvent ingests one synthetic event through the real pipeline so
// operators can verify a project's DSN end to end. It returns the grouped
// issue's id for linking.
func (h *Handler) SendTestEvent(ctx context.Context, project *projects.Project) (int64, error) {
	ts := time.Now().UTC()
	eventID, err := strutil.NewID()
	if err != nil {
		return 0, err
	}
	ev := &sentryprotocol.Event{
		EventID:     eventID,
		Timestamp:   json.RawMessage(strconv.Quote(ts.Format(time.RFC3339Nano))),
		Level:       "error",
		Platform:    "other",
		Environment: project.DefaultEnvironment,
		Exception: &sentryprotocol.ExceptionValues{Values: []sentryprotocol.ExceptionValue{{
			Type:  "TestError",
			Value: "This is a test event sent from Splat - safe to resolve once received.",
			Stacktrace: &sentryprotocol.Stacktrace{Frames: []sentryprotocol.Frame{{
				Filename: "splat/test.py", Function: "send_test_event",
				LineNo: 1, InApp: true, ContextLine: "raise TestError('hello from splat')",
			}}},
		}}},
		Tags: sentryprotocol.Tags{"test-event": "true"},
	}
	result := h.ingestEvent(ctx, project, ev)
	if result == nil {
		return 0, fmt.Errorf("test event failed to ingest")
	}
	return result.Issue.ID, nil
}

// summarize picks the exception type/value used for the issue title and
// grouping from the deepest exception in the chain (the one that actually
// propagated), matching Fingerprint's choice. The culprit comes from the
// event itself, falling back to a location derived from its stack trace.
func summarize(ev *sentryprotocol.Event) (excType, excValue, culprit string) {
	if ev.Exception != nil && len(ev.Exception.Values) > 0 {
		exc := ev.Exception.Values[len(ev.Exception.Values)-1]
		excType, excValue = exc.Type, exc.Value
	}
	return excType, excValue, sentryprotocol.Culprit(ev)
}

func issueTitle(excType, excValue, message string) string {
	switch {
	case excType != "":
		if excValue != "" {
			return excType + ": " + strutil.Truncate(excValue, 200)
		}
		return excType
	case message != "":
		return strutil.Truncate(message, 200)
	default:
		return "<unlabeled event>"
	}
}

func marshalOrNil(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func orEmptyObject(b []byte) string {
	trimmed := strings.TrimSpace(string(b))
	if len(trimmed) == 0 || trimmed == "null" {
		return "{}"
	}
	return string(b)
}
