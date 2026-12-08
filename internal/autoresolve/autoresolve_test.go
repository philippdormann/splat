package autoresolve

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/projects"
)

func testSweeper(t *testing.T) (*Sweeper, *projects.Store, *issues.Store) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	return NewSweeper(db, logger), projects.NewStore(db), issues.NewStore(db)
}

type stubCloser struct {
	ids []int64
	err error
}

func (c *stubCloser) EnqueueIssue(_ context.Context, id int64) error {
	c.ids = append(c.ids, id)
	return c.err
}

func TestSweepEnqueuesExternalCloseBestEffort(t *testing.T) {
	s, projectsStore, issuesStore := testSweeper(t)
	project := testProject(t, projectsStore, "closer", 60*60)
	now := time.Now().UTC()
	quiet := upsertIssue(t, issuesStore, project.ID, "quiet", now.Add(-2*time.Hour))
	recent := upsertIssue(t, issuesStore, project.ID, "recent", now.Add(-time.Minute))

	closer := &stubCloser{}
	s.Closer = closer
	resolved, err := s.SweepNow(context.Background(), now)
	if err != nil || resolved != 1 {
		t.Fatalf("sweep = %d, %v; want 1, nil", resolved, err)
	}
	if len(closer.ids) != 1 || closer.ids[0] != quiet.ID {
		t.Fatalf("enqueued = %v, want [%d]", closer.ids, quiet.ID)
	}
	if got, _ := issuesStore.Get(recent.ID); got.Status != issues.StatusUnresolved {
		t.Fatalf("recent issue = %s, want unresolved", got.Status)
	}

	// A queue failure is logged but must not fail the sweep or undo the
	// local resolve: the forge is a best-effort side effect.
	closer.err = errors.New("queue unavailable")
	second := upsertIssue(t, issuesStore, project.ID, "second", now.Add(-2*time.Hour))
	resolved, err = s.SweepNow(context.Background(), now)
	if err != nil || resolved != 1 {
		t.Fatalf("second sweep = %d, %v; want 1, nil", resolved, err)
	}
	if got, _ := issuesStore.Get(second.ID); got.Status != issues.StatusResolved {
		t.Fatalf("second issue = %s, want resolved", got.Status)
	}
	if len(closer.ids) != 2 || closer.ids[1] != second.ID {
		t.Fatalf("enqueued = %v, want both quiet issues", closer.ids)
	}
}

func testProject(t *testing.T, store *projects.Store, slug string, seconds int) *projects.Project {
	t.Helper()
	p, err := store.Create(slug, slug, "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := store.UpdateSettings(p.ID, p.Name, p.DefaultEnvironment, p.Platform, 0, seconds); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	p, err = store.Get(p.ID)
	if err != nil {
		t.Fatalf("get project: %v", err)
	}
	return p
}

func upsertIssue(t *testing.T, store *issues.Store, projectID int64, fingerprint string, seenAt time.Time) *issues.Issue {
	t.Helper()
	res, err := store.Upsert(context.Background(), projectID, fingerprint, "boom", "Error", "boom", "app.go", "error", "production", "", seenAt)
	if err != nil {
		t.Fatalf("upsert issue: %v", err)
	}
	return res.Issue
}

func TestSweepResolvesOnlyQuietUnresolvedIssues(t *testing.T) {
	s, projectsStore, issuesStore := testSweeper(t)
	on := testProject(t, projectsStore, "on", 24*60*60)
	off := testProject(t, projectsStore, "off", 0)
	now := time.Now().UTC()

	quiet := upsertIssue(t, issuesStore, on.ID, "quiet", now.Add(-48*time.Hour))
	recent := upsertIssue(t, issuesStore, on.ID, "recent", now.Add(-time.Hour))
	ignored := upsertIssue(t, issuesStore, on.ID, "ignored", now.Add(-48*time.Hour))
	if err := issuesStore.SetStatus(ignored.ID, issues.StatusIgnored); err != nil {
		t.Fatalf("ignore issue: %v", err)
	}
	onOffProject := upsertIssue(t, issuesStore, off.ID, "off", now.Add(-48*time.Hour))

	resolved, err := s.SweepNow(context.Background(), now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if resolved != 1 {
		t.Fatalf("resolved = %d, want 1", resolved)
	}

	got, err := issuesStore.Get(quiet.ID)
	if err != nil || got.Status != issues.StatusResolved {
		t.Fatalf("quiet issue = %v, %v; want resolved", got, err)
	}
	for _, tc := range []struct {
		name string
		id   int64
		want issues.Status
	}{
		{"recent", recent.ID, issues.StatusUnresolved},
		{"ignored", ignored.ID, issues.StatusIgnored},
		{"off project", onOffProject.ID, issues.StatusUnresolved},
	} {
		other, err := issuesStore.Get(tc.id)
		if err != nil || other.Status != tc.want {
			t.Fatalf("%s issue = %v, %v; want %s", tc.name, other, err, tc.want)
		}
	}

	notes, err := issuesStore.Notes(quiet.ID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %v, %v; want one activity note", notes, err)
	}
	if !strings.Contains(notes[0].Body, "Automatically resolved after 1d without new events") {
		t.Fatalf("note body = %q", notes[0].Body)
	}

	var action, entityID, detail string
	if err := s.db.QueryRow(`SELECT action, entity_id, detail FROM audit_log WHERE action = ?`, audit.IssueAutoResolved).Scan(&action, &entityID, &detail); err != nil {
		t.Fatalf("audit entry: %v", err)
	}
	if entityID != strconv.FormatInt(quiet.ID, 10) || !strings.Contains(detail, `"inactive_seconds":86400`) {
		t.Fatalf("audit entry = %q / %q", entityID, detail)
	}

	// Plain resolve: the next event regresses the issue and reports it as a
	// reopen so alert rules still fire.
	res, err := issuesStore.Upsert(context.Background(), on.ID, "quiet", "boom", "Error", "boom", "app.go", "error", "production", "", now.Add(time.Minute))
	if err != nil {
		t.Fatalf("regress issue: %v", err)
	}
	if !res.Reopened || res.Issue.Status != issues.StatusUnresolved {
		t.Fatalf("next event = reopened %v, status %s; want reopened/unresolved", res.Reopened, res.Issue.Status)
	}
}

func TestManualReopenSuppressesUntilWindowPasses(t *testing.T) {
	s, projectsStore, issuesStore := testSweeper(t)
	p := testProject(t, projectsStore, "on", 24*60*60)
	now := time.Now().UTC()
	iss := upsertIssue(t, issuesStore, p.ID, "reopened", now.Add(-48*time.Hour))

	if err := issuesStore.SetStatus(iss.ID, issues.StatusResolved); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := issuesStore.SetStatus(iss.ID, issues.StatusUnresolved); err != nil {
		t.Fatalf("manual reopen: %v", err)
	}
	if n, err := s.SweepNow(context.Background(), now); err != nil || n != 0 {
		t.Fatalf("sweep right after manual reopen = %d, %v; want 0", n, err)
	}

	later := now.Add(25 * time.Hour)
	if n, err := s.SweepNow(context.Background(), later); err != nil || n != 1 {
		t.Fatalf("sweep after window = %d, %v; want 1", n, err)
	}
	got, err := issuesStore.Get(iss.ID)
	if err != nil || got.Status != issues.StatusResolved {
		t.Fatalf("issue after window = %v, %v; want resolved", got, err)
	}

	// Fresh activity clears the reopen marker: a regression starts a new
	// inactivity window instead of staying blocked by the old reopen.
	if _, err := issuesStore.Upsert(context.Background(), p.ID, "reopened", "boom", "Error", "boom", "app.go", "error", "production", "", later); err != nil {
		t.Fatalf("regress: %v", err)
	}
	var marker string
	if err := s.db.QueryRow(`SELECT manually_reopened_at FROM issues WHERE id = ?`, iss.ID).Scan(&marker); err != nil {
		t.Fatalf("read marker: %v", err)
	}
	if marker != "" {
		t.Fatalf("manually_reopened_at = %q after a new event, want empty", marker)
	}
	if n, err := s.SweepNow(context.Background(), later); err != nil || n != 0 {
		t.Fatalf("sweep after fresh event = %d, %v; want 0", n, err)
	}
}

func TestSweepRecordsSchedulerState(t *testing.T) {
	s, projectsStore, issuesStore := testSweeper(t)
	p := testProject(t, projectsStore, "on", 24*60*60)
	upsertIssue(t, issuesStore, p.ID, "quiet", time.Now().UTC().Add(-48*time.Hour))

	s.sweepOnce(context.Background())

	var status, result string
	if err := s.db.QueryRow(`SELECT last_status, last_result_json FROM scheduler_state WHERE key = ?`, schedulerKey).Scan(&status, &result); err != nil {
		t.Fatalf("scheduler state: %v", err)
	}
	if status != "ok" || result != `{"resolved":1}` {
		t.Fatalf("scheduler state = %q / %q, want ok / resolved 1", status, result)
	}
}
