// Package nplusone turns repeated query spans inside a transaction into a
// regular issue: queries are compared by normalized shape, so a loop of
// "WHERE id = 7", "WHERE id = 8", ... groups as one pattern. Because the
// result is an ordinary issue, the configured notification rules and their
// durable delivery queue handle it like any other alert.
package nplusone

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/strutil"
)

const (
	// DefaultMinQueries matches the existing repeated-span threshold used by
	// the project trace list; a lower value would flood issues with ordinary
	// two-query lookups.
	DefaultMinQueries = 3
	// DefaultMaxSpans matches traces.MaxSpans, the number of spans one
	// transaction can store.
	DefaultMaxSpans = 500
	// MaxPatternsPerTransaction bounds the issue writes one envelope can
	// trigger, even for a transaction full of different repeated shapes.
	MaxPatternsPerTransaction = 10
)

// Config holds the configurable detection thresholds. Whether detection is
// wired in at all is the caller's decision (SPLAT_N_PLUS_ONE_ENABLED).
type Config struct {
	MinQueries int
	MaxSpans   int
}

func (c Config) withDefaults() Config {
	if c.MinQueries < 1 {
		c.MinQueries = DefaultMinQueries
	}
	if c.MaxSpans < 1 {
		c.MaxSpans = DefaultMaxSpans
	}
	return c
}

// Span is the part of a transaction span the detector looks at.
type Span struct {
	Op          string
	Description string
	Start       time.Time
	DurationMS  float64
}

// Transaction is one stored transaction with its spans, in the shape the
// detector needs. TraceID and Timestamps are carried into the issue detail.
type Transaction struct {
	Name        string
	TraceID     string
	Environment string
	Release     string
	Timestamp   time.Time
	Spans       []Span
}

// Pattern is one repeated query shape within a transaction.
type Pattern struct {
	Shape   string  `json:"shape"`
	Op      string  `json:"op"`
	Count   int     `json:"count"`
	Streak  int     `json:"streak"`
	TotalMS float64 `json:"totalMs"`
}

var (
	namedParamRE = regexp.MustCompile(`(^|[^:]):[a-zA-Z_][a-zA-Z0-9_]*`)
	paramRE      = regexp.MustCompile(`%[sdv]|\$\d+|@[a-zA-Z_][a-zA-Z0-9_]*`)
	inListRE     = regexp.MustCompile(`\bin\s*\(\s*\?(?:\s*,\s*\?)+\s*\)`)
	listRE       = regexp.MustCompile(`\(\s*\?(?:\s*,\s*\?)+\s*\)`)
	punctRE      = regexp.MustCompile(`\s*([=(),<>])\s*`)
)

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isHex(c byte) bool   { return strutil.IsDigit(c) || (c >= 'a' && c <= 'f') }

func isIdent(c byte) bool { return isLower(c) || strutil.IsDigit(c) || c == '_' }

// Normalize reduces a span description to a query shape: literals, quoted
// values and bind parameters become placeholders, lists of placeholders
// collapse to one, and casing/whitespace/punctuation padding are ignored.
// "SELECT * FROM users WHERE id = 7" and "... id = 8" therefore share a
// shape, while queries against a different table do not.
func Normalize(description string) string {
	src := strings.ToLower(strings.TrimRight(strings.TrimSpace(description), "; \t\n\r"))
	// Bind parameters are placeholders before any literal scanning: $1 would
	// otherwise leave a dangling '$' when the digit is replaced.
	src = namedParamRE.ReplaceAllString(src, "${1}?")
	src = paramRE.ReplaceAllString(src, "?")
	consumeNumber := func(i int) int {
		if i+1 < len(src) && src[i] == '0' && src[i+1] == 'x' {
			i += 2
			for i < len(src) && isHex(src[i]) {
				i++
			}
			return i
		}
		for i < len(src) && strutil.IsDigit(src[i]) {
			i++
		}
		if i < len(src) && src[i] == '.' && i+1 < len(src) && strutil.IsDigit(src[i+1]) {
			i++
			for i < len(src) && strutil.IsDigit(src[i]) {
				i++
			}
		}
		if i < len(src) && src[i] == 'e' {
			j := i + 1
			if j < len(src) && (src[j] == '-' || src[j] == '+') {
				j++
			}
			if j < len(src) && strutil.IsDigit(src[j]) {
				i = j + 1
				for i < len(src) && strutil.IsDigit(src[i]) {
					i++
				}
			}
		}
		return i
	}
	var b strings.Builder
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\'':
			// A single-quoted literal, including SQL's doubled-quote escape
			// and the backslash escape some drivers emit.
			i++
			for i < len(src) {
				if src[i] == '\\' {
					i += 2
					continue
				}
				if src[i] == '\'' {
					if i+1 < len(src) && src[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteByte('?')
		case strutil.IsDigit(c) && (i == 0 || !isIdent(src[i-1])):
			i = consumeNumber(i)
			b.WriteByte('?')
		case (c == '-' || c == '+') && i+1 < len(src) && strutil.IsDigit(src[i+1]) && (i == 0 || !isIdent(src[i-1])):
			i = consumeNumber(i + 1)
			b.WriteByte('?')
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
				i++
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
			i++
		}
	}
	out := inListRE.ReplaceAllString(b.String(), "in (?)")
	out = listRE.ReplaceAllString(out, "(?)")
	out = punctRE.ReplaceAllString(out, "$1")
	return strings.TrimSpace(out)
}

var sqlVerbs = []string{
	"select", "insert", "update", "delete", "with", "replace", "upsert",
	"truncate", "explain", "show", "pragma", "call", "exec",
}

func hasSQLVerb(shape string) bool {
	for _, verb := range sqlVerbs {
		if strings.HasPrefix(shape, verb) {
			rest := shape[len(verb):]
			if rest == "" || !isIdent(rest[0]) {
				return true
			}
		}
	}
	return false
}

// queryShape returns the normalized shape for a SQL-like span description,
// and "" for anything else (HTTP calls, cache lookups, framework spans).
func queryShape(op, description string) string {
	if strings.TrimSpace(description) == "" {
		return ""
	}
	shape := Normalize(description)
	if !hasSQLVerb(shape) {
		return ""
	}
	return shape
}

// Detect groups a transaction's query spans by shape and returns every shape
// seen at least minQueries times, busiest first. Non-query spans don't break
// a streak: loop bodies commonly interleave other work between queries.
// Only the earliest maxSpans spans are considered, matching the store's cap.
func Detect(tx Transaction, minQueries, maxSpans int) []Pattern {
	if minQueries < 1 {
		minQueries = DefaultMinQueries
	}
	if maxSpans < 1 {
		maxSpans = DefaultMaxSpans
	}
	spans := append([]Span(nil), tx.Spans...)
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].Start.Before(spans[j].Start) })
	if len(spans) > maxSpans {
		spans = spans[:maxSpans]
	}

	type group struct {
		pattern Pattern
		bestRun int
	}
	groups := map[string]*group{}
	var prev string
	var run int
	for _, sp := range spans {
		shape := queryShape(sp.Op, sp.Description)
		if shape == "" {
			continue
		}
		if shape == prev {
			run++
		} else {
			run = 1
			prev = shape
		}
		g := groups[shape]
		if g == nil {
			g = &group{pattern: Pattern{Shape: shape, Op: sp.Op}}
			groups[shape] = g
		}
		g.pattern.Count++
		g.pattern.TotalMS += sp.DurationMS
		if run > g.bestRun {
			g.bestRun = run
		}
	}

	out := make([]Pattern, 0, len(groups))
	for _, g := range groups {
		if g.pattern.Count < minQueries {
			continue
		}
		g.pattern.Streak = g.bestRun
		out = append(out, g.pattern)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Shape < out[j].Shape
	})
	return out
}

// Alerts groups the existing stores reused to open an issue for a detected
// pattern and hand it to the normal notification rules.
type Alerts struct {
	Issues        *issues.Store
	Notifications *notifications.Store
	Projects      *projects.Store
	Logger        *slog.Logger
	PublicURL     string
}

// Detector derives performance issues from transactions as they are stored.
type Detector struct {
	alerts Alerts
	cfg    Config
}

func New(alerts Alerts, cfg Config) *Detector {
	return &Detector{alerts: alerts, cfg: cfg.withDefaults()}
}

// Observe is the traces transaction observer: it runs after a new transaction
// and its spans have been stored (not for duplicate deliveries). Detection
// never blocks ingestion on a failure: errors are logged and swallowed.
func (d *Detector) Observe(projectID int64, defaultEnv string, txn *sentryprotocol.Transaction) {
	if err := d.Inspect(context.Background(), projectID, defaultEnv, txn); err != nil && d.alerts.Logger != nil {
		d.alerts.Logger.Error("n+1 detection", "error", err, "project_id", projectID)
	}
}

// Inspect reports every repeated query shape in txn through the issue store
// and notification rules. It is exported for tests and direct callers.
func (d *Detector) Inspect(ctx context.Context, projectID int64, defaultEnv string, txn *sentryprotocol.Transaction) error {
	if txn == nil || d.alerts.Issues == nil {
		return nil
	}
	tx := TransactionFrom(txn)
	if tx.Environment == "" {
		tx.Environment = defaultEnv
	}
	patterns := Detect(tx, d.cfg.MinQueries, d.cfg.MaxSpans)
	if len(patterns) == 0 {
		return nil
	}
	if len(patterns) > MaxPatternsPerTransaction {
		patterns = patterns[:MaxPatternsPerTransaction]
	}

	name := tx.Name
	if name == "" {
		name = "<unlabeled transaction>"
	}
	name = sentryprotocol.Clamp(name, sentryprotocol.MaxName)
	env := sentryprotocol.Clamp(tx.Environment, sentryprotocol.MaxEnvironment)
	release := sentryprotocol.Clamp(tx.Release, sentryprotocol.MaxRelease)
	seenAt := tx.Timestamp
	if seenAt.IsZero() {
		seenAt = time.Now().UTC()
	}

	var firstErr error
	for _, p := range patterns {
		fp := patternFingerprint(projectID, env, name, p.Shape)
		title := sentryprotocol.Clamp(fmt.Sprintf("N+1 query in %s: %s", name, p.Shape), sentryprotocol.MaxName)
		message := fmt.Sprintf("Transaction %q ran %d queries with the same shape (longest run %d, %.1f ms total): %s. Trace: %s",
			name, p.Count, p.Streak, p.TotalMS, p.Shape, strutil.FirstNonEmpty(tx.TraceID, "-"))
		result, err := d.alerts.Issues.Upsert(ctx, projectID, fp, title, "NPlusOneQuery", message, name, "warning", env, release, seenAt)
		if err == nil && tx.TraceID != "" {
			// Structured trace reference for API/MCP clients; the
			// free-text message keeps its "Trace: <id>" suffix.
			if terr := d.alerts.Issues.SetLatestTraceID(result.Issue.ID, tx.TraceID); terr != nil && d.alerts.Logger != nil {
				d.alerts.Logger.Error("n+1 issue trace id update failed", "error", terr, "project_id", projectID)
			}
			result.Issue.LatestTraceID = tx.TraceID
		}
		if err != nil {
			if d.alerts.Logger != nil {
				d.alerts.Logger.Error("n+1 issue upsert failed", "error", err, "project_id", projectID)
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		d.notify(ctx, projectID, env, result, message)
	}
	return firstErr
}

// TransactionFrom converts a parsed transaction into the detector's view.
func TransactionFrom(txn *sentryprotocol.Transaction) Transaction {
	if txn == nil {
		return Transaction{}
	}
	out := Transaction{
		Name:        txn.Name,
		Environment: txn.Environment,
		Release:     txn.Release,
		Spans:       make([]Span, 0, len(txn.Spans)),
	}
	out.TraceID = txn.Trace().TraceID
	if t, ok := sentryprotocol.ParseFlexibleTimestamp(txn.Timestamp); ok {
		out.Timestamp = t
	}
	for _, sp := range txn.Spans {
		start, end := sp.StartEnd()
		out.Spans = append(out.Spans, Span{
			Op:          sp.Op,
			Description: sp.Description,
			Start:       start,
			DurationMS:  end.Sub(start).Seconds() * 1000,
		})
	}
	return out
}

// patternFingerprint keeps one issue per project, environment, transaction
// name and query shape; each new occurrence bumps that issue's count instead
// of opening another one.
func patternFingerprint(projectID int64, env, name, shape string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		"nplusone", strconv.FormatInt(projectID, 10), env, name, shape,
	}, "|")))
	return hex.EncodeToString(sum[:])
}

// notify hands the issue to the project's configured alert rules, the same
// way ingested error events and failed cron monitors do.
func (d *Detector) notify(ctx context.Context, projectID int64, env string, result *issues.UpsertResult, message string) {
	if d.alerts.Notifications == nil || result == nil {
		return
	}
	projectName := strconv.FormatInt(projectID, 10)
	if d.alerts.Projects != nil {
		if p, err := d.alerts.Projects.Get(projectID); err == nil {
			projectName = p.Name
		}
	}
	issueURL := ""
	if d.alerts.PublicURL != "" {
		issueURL = fmt.Sprintf("%s/issues/%d", strings.TrimSuffix(d.alerts.PublicURL, "/"), result.Issue.ID)
	}
	d.alerts.Notifications.Evaluate(ctx, notifications.AlertEvent{
		IssueID:       result.Issue.ID,
		ProjectID:     projectID,
		ProjectName:   projectName,
		Environment:   env,
		ExceptionType: "NPlusOneQuery",
		Message:       message,
		Level:         result.Issue.Level,
		EventCount:    result.Issue.EventCount,
		IsNew:         result.IsNew,
		Reopened:      result.Reopened,
		Status:        string(result.Issue.Status),
		Timestamp:     result.Issue.LastSeen,
		IssueURL:      issueURL,
	})
}
