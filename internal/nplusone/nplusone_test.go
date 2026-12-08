package nplusone

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

func TestNormalizeGroupsQueryShapes(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"integer literal", "SELECT * FROM users WHERE id = 7", "select * from users where id=?"},
		{"different literal", "select  *  from users where id=8", "select * from users where id=?"},
		{"quoted value", "SELECT * FROM users WHERE name = 'alice'", "select * from users where name=?"},
		{"other quoted value", "SELECT * FROM users WHERE name = 'bob'", "select * from users where name=?"},
		{"escaped quote", "SELECT * FROM users WHERE name = 'it''s'", "select * from users where name=?"},
		{"in list", "SELECT * FROM users WHERE id IN (1, 2, 3)", "select * from users where id in(?)"},
		{"multiple binds", "SELECT * FROM users WHERE a = $1 AND b = :name AND c = %s", "select * from users where a=? and b=? and c=?"},
		{"float and hex", "SELECT * FROM t WHERE x = -12.5 AND y = 0xff", "select * from t where x=? and y=?"},
		{"trailing semicolon", "select * from t where id=3;", "select * from t where id=?"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Normalize(tc.in); got != tc.want {
				t.Fatalf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	a := Normalize("SELECT * FROM users WHERE id = 7")
	b := Normalize("SELECT * FROM users WHERE id = 8")
	c := Normalize("SELECT * FROM posts WHERE id = 7")
	if a != b {
		t.Fatalf("different ids must share a shape: %q vs %q", a, b)
	}
	if a == c {
		t.Fatalf("different tables must not share a shape: %q", a)
	}
}

func transactionWith(descriptions ...string) Transaction {
	tx := Transaction{Name: "GET /users", Spans: make([]Span, 0, len(descriptions))}
	for i, d := range descriptions {
		op := "db.query"
		if strings.HasPrefix(d, "cache") {
			op = "cache"
		}
		tx.Spans = append(tx.Spans, Span{
			Op: op, Description: d,
			Start: time.Unix(0, int64(i)*int64(time.Millisecond)), DurationMS: 10,
		})
	}
	return tx
}

func repeated(count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = fmt.Sprintf("SELECT * FROM users WHERE id = %d", i+1)
	}
	return out
}

func TestDetectRepeatedQueryShapes(t *testing.T) {
	spans := []string{repeated(4)[0], "cache.get user", repeated(4)[1], "http.get", repeated(4)[2], repeated(4)[3]}
	patterns := Detect(transactionWith(spans...), DefaultMinQueries, DefaultMaxSpans)
	if len(patterns) != 1 {
		t.Fatalf("patterns = %+v, want one", patterns)
	}
	p := patterns[0]
	if p.Count != 4 || p.Streak != 4 || p.Shape != "select * from users where id=?" {
		t.Fatalf("pattern = %+v", p)
	}
	if p.TotalMS != 40 {
		t.Fatalf("total ms = %v, want 40", p.TotalMS)
	}
}

func TestDetectRequiresSeveralQueries(t *testing.T) {
	if got := Detect(transactionWith(repeated(2)...), DefaultMinQueries, DefaultMaxSpans); len(got) != 0 {
		t.Fatalf("two queries must not be flagged: %+v", got)
	}
	// A higher threshold is configurable; 4 repeats don't reach 5.
	if got := Detect(transactionWith(repeated(4)...), 5, DefaultMaxSpans); len(got) != 0 {
		t.Fatalf("threshold not honored: %+v", got)
	}
}

func TestDetectSeparatesShapesAndIgnoresNonQueries(t *testing.T) {
	spans := []string{
		"SELECT * FROM users WHERE id = 1", "SELECT * FROM posts WHERE id = 1",
		"SELECT * FROM users WHERE id = 2", "SELECT * FROM posts WHERE id = 2",
		"SELECT * FROM users WHERE id = 3", "SELECT * FROM posts WHERE id = 3",
		"cache.get", "http.client GET /x", "",
	}
	patterns := Detect(transactionWith(spans...), DefaultMinQueries, DefaultMaxSpans)
	if len(patterns) != 2 {
		t.Fatalf("patterns = %+v, want two", patterns)
	}
	for _, p := range patterns {
		if p.Count != 3 || p.Streak != 1 {
			t.Fatalf("pattern = %+v, want 3 occurrences with no consecutive run", p)
		}
	}
	if strings.Contains(patterns[0].Shape, "cache") || strings.Contains(patterns[1].Shape, "http") {
		t.Fatalf("non-query spans leaked into patterns: %+v", patterns)
	}
}

func TestDetectHonorsSpanCap(t *testing.T) {
	spans := append(repeated(3), make([]string, 497)...)
	if got := Detect(transactionWith(spans...), DefaultMinQueries, 3); len(got) != 1 {
		t.Fatalf("pattern within cap not found: %+v", got)
	}
	if got := Detect(transactionWith(spans...), DefaultMinQueries, 2); len(got) != 0 {
		t.Fatalf("pattern outside cap must be ignored: %+v", got)
	}
}

type fixture struct {
	det           *Detector
	db            *database.DB
	project       *projects.Project
	issues        *issues.Store
	notifications *notifications.Store
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "nplusone.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	projStore := projects.NewStore(db)
	p, err := projStore.Create("Demo", "demo", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	iss := issues.NewStore(db)
	notif := notifications.NewStore(db, logger, "test-session-secret-32-bytes-minimum!!")
	if err := notif.UpsertDefaultRule(p.ID); err != nil {
		t.Fatalf("default rule: %v", err)
	}
	in, err := notif.CreateIntegration(notifications.Integration{
		Name: "ops", Provider: "telegram", IsEnabled: true,
		Credentials: map[string]any{"bot_token": "t", "default_chat_id": "c"},
	})
	if err != nil {
		t.Fatalf("create integration: %v", err)
	}
	rules, err := notif.Rules()
	if err != nil || len(rules) != 1 {
		t.Fatalf("rules = %d, %v", len(rules), err)
	}
	r := rules[0]
	r.Integrations = append(r.Integrations, notifications.RuleIntegration{IntegrationID: in.ID})
	if _, err := notif.UpdateRule(r); err != nil {
		t.Fatalf("attach integration: %v", err)
	}
	return &fixture{
		db: db, project: p, issues: iss, notifications: notif,
		det: New(Alerts{
			Issues: iss, Notifications: notif, Projects: projStore,
			Logger: logger, PublicURL: "http://localhost:8080",
		}, Config{MinQueries: DefaultMinQueries, MaxSpans: DefaultMaxSpans}),
	}
}

func parsedTransaction(t *testing.T, eventID string, descriptions ...string) *sentryprotocol.Transaction {
	t.Helper()
	base := time.Now().UTC()
	spans := make([]map[string]any, 0, len(descriptions))
	for i, d := range descriptions {
		start := base.Add(time.Duration(i) * time.Millisecond)
		end := start.Add(5 * time.Millisecond)
		spans = append(spans, map[string]any{
			"span_id": fmt.Sprintf("s%d", i), "op": "db.query", "description": d,
			"start_timestamp": float64(start.UnixNano()) / 1e9, "timestamp": float64(end.UnixNano()) / 1e9,
		})
	}
	payload, err := json.Marshal(map[string]any{
		"event_id": eventID, "transaction": "GET /users", "environment": "production", "release": "v1",
		"start_timestamp": float64(base.UnixNano()) / 1e9,
		"timestamp":       float64(base.Add(100*time.Millisecond).UnixNano()) / 1e9,
		"contexts":        map[string]any{"trace": map[string]any{"trace_id": "trace1"}},
		"spans":           spans,
	})
	if err != nil {
		t.Fatalf("marshal transaction: %v", err)
	}
	txn, err := sentryprotocol.ParseTransaction(payload)
	if err != nil {
		t.Fatalf("parse transaction: %v", err)
	}
	return txn
}

func pendingQueue(t *testing.T, f *fixture) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM notification_queue WHERE status = 'pending'`).Scan(&n); err != nil {
		t.Fatalf("count queue: %v", err)
	}
	return n
}

func TestInspectOpensIssueAndEnqueuesAlert(t *testing.T) {
	f := newFixture(t)
	txn := parsedTransaction(t, "txn-one", repeated(4)...)
	if err := f.det.Inspect(context.Background(), f.project.ID, "", txn); err != nil {
		t.Fatalf("Inspect: %v", err)
	}

	list, total, err := f.issues.List(issues.ListFilter{ProjectID: f.project.ID})
	if err != nil || total != 1 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	iss := list[0]
	if iss.ExceptionType != "NPlusOneQuery" || iss.Level != "warning" {
		t.Fatalf("issue = %+v", iss)
	}
	if !strings.Contains(iss.Title, "N+1") || !strings.Contains(iss.Title, "GET /users") {
		t.Fatalf("title = %q", iss.Title)
	}
	if iss.Environment != "production" || iss.Release != "v1" {
		t.Fatalf("issue env/release = %q/%q", iss.Environment, iss.Release)
	}
	if got := pendingQueue(t, f); got != 1 {
		t.Fatalf("queued alerts = %d, want 1", got)
	}
}

func TestInspectGroupsAcrossTransactions(t *testing.T) {
	f := newFixture(t)
	// Two transactions, different ids in the queries, same normalized shape.
	for i, id := range []string{"txn-a", "txn-b"} {
		if err := f.det.Inspect(context.Background(), f.project.ID, "", parsedTransaction(t, id, repeated(4)...)); err != nil {
			t.Fatalf("Inspect %d: %v", i, err)
		}
	}
	list, total, err := f.issues.List(issues.ListFilter{ProjectID: f.project.ID})
	if err != nil || total != 1 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	if list[0].EventCount != 2 {
		t.Fatalf("event count = %d, want 2", list[0].EventCount)
	}
	// The second occurrence is recurring, so the new-issue rule stays quiet.
	if got := pendingQueue(t, f); got != 1 {
		t.Fatalf("queued alerts = %d, want 1", got)
	}
}

func TestInspectIgnoresShortAndDifferentShapes(t *testing.T) {
	f := newFixture(t)
	if err := f.det.Inspect(context.Background(), f.project.ID, "", parsedTransaction(t, "txn-short", repeated(2)...)); err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if total, err := f.issuesCount(t); err != nil || total != 0 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	if err := f.det.Inspect(context.Background(), f.project.ID, "", parsedTransaction(t, "txn-mixed",
		"SELECT * FROM users WHERE id = 1", "SELECT * FROM posts WHERE id = 1", "SELECT * FROM users WHERE id = 2")); err != nil {
		t.Fatalf("Inspect mixed: %v", err)
	}
	if total, err := f.issuesCount(t); err != nil || total != 0 {
		t.Fatalf("issues = %d, %v", total, err)
	}
}

func (f *fixture) issuesCount(t *testing.T) (int, error) {
	t.Helper()
	_, total, err := f.issues.List(issues.ListFilter{ProjectID: f.project.ID})
	return total, err
}

func TestObserveIsASafeTransactionCallback(t *testing.T) {
	f := newFixture(t)
	f.det.Observe(f.project.ID, "production", parsedTransaction(t, "txn-observe", repeated(3)...))
	if total, err := f.issuesCount(t); err != nil || total != 1 {
		t.Fatalf("issues = %d, %v", total, err)
	}
	f.det.Observe(f.project.ID, "production", nil)
	f.det.Observe(f.project.ID, "production", parsedTransaction(t, "txn-empty"))
	if total, err := f.issuesCount(t); err != nil || total != 1 {
		t.Fatalf("nil/empty transaction opened an issue: %d, %v", total, err)
	}
}

func TestPatternFingerprintIsStableButScoped(t *testing.T) {
	a := patternFingerprint(1, "production", "GET /users", "select * from users where id=?")
	b := patternFingerprint(1, "production", "GET /users", "select * from users where id=?")
	c := patternFingerprint(2, "production", "GET /users", "select * from users where id=?")
	d := patternFingerprint(1, "staging", "GET /users", "select * from users where id=?")
	if a != b || a == c || a == d {
		t.Fatalf("fingerprints not stable/scoped: %s %s %s %s", a, b, c, d)
	}
}
