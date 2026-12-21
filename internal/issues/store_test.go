package issues

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

func newTestDB(t *testing.T) (*database.DB, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("Test Project", "test-project", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return db, p.ID
}

func TestUpsertCreatesThenIncrements(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, err := store.Upsert(ctx, projectID, "fp-1", "ValueError: x", "ValueError", "x", "checkout", "error", "production", "1.0.0", time.Now())
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if !r1.IsNew || r1.Issue.EventCount != 1 {
		t.Fatalf("expected new issue with count 1, got %+v", r1)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-1", "ValueError: x", "ValueError", "x", "checkout", "error", "production", "1.0.0", time.Now())
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if r2.IsNew || r2.Issue.ID != r1.Issue.ID || r2.Issue.EventCount != 2 {
		t.Fatalf("expected same issue incremented to 2, got %+v", r2)
	}
}

func TestUpsertReopensResolvedIssue(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-2", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err := store.SetStatus(r1.Issue.ID, StatusResolved); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-2", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("reopen upsert: %v", err)
	}
	if !r2.Reopened || r2.Issue.Status != StatusUnresolved {
		t.Fatalf("expected reopened+unresolved, got %+v", r2)
	}
}

func TestReopenCountIncrements(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-rc", "t", "T", "v", "c", "error", "production", "", time.Now())
	if r1.Issue.ReopenedCount != 0 {
		t.Fatalf("new issue should start at 0, got %d", r1.Issue.ReopenedCount)
	}
	// Plain reoccurrence without a resolve in between must not count.
	r2, _ := store.Upsert(ctx, projectID, "fp-rc", "t", "T", "v", "c", "error", "production", "", time.Now())
	if r2.Issue.ReopenedCount != 0 {
		t.Fatalf("non-reopening upsert should not count, got %d", r2.Issue.ReopenedCount)
	}
	for i := 0; i < 2; i++ {
		if err := store.SetStatus(r1.Issue.ID, StatusResolved); err != nil {
			t.Fatalf("resolve: %v", err)
		}
		r, err := store.Upsert(ctx, projectID, "fp-rc", "t", "T", "v", "c", "error", "production", "", time.Now())
		if err != nil {
			t.Fatalf("reopen upsert: %v", err)
		}
		if !r.Reopened {
			t.Fatal("expected reopened")
		}
	}
	got, err := store.Get(r1.Issue.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ReopenedCount != 2 {
		t.Fatalf("expected reopened_count 2, got %d", got.ReopenedCount)
	}
}

func TestUpsertIgnoredIssueStaysIgnored(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-3", "t", "T", "v", "c", "error", "production", "", time.Now())
	store.SetStatus(r1.Issue.ID, StatusIgnored)

	r2, err := store.Upsert(ctx, projectID, "fp-3", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("upsert on ignored issue: %v", err)
	}
	if r2.Issue.Status != StatusIgnored {
		t.Fatalf("ignored issues should not auto-reopen, got status %q", r2.Issue.Status)
	}
	if r2.Issue.EventCount != 2 {
		t.Fatalf("event count should still increment while ignored, got %d", r2.Issue.EventCount)
	}
}

// TestUpsertConcurrentSameFingerprint fires many concurrent ingestions for
// the same fingerprint and checks the final count matches exactly - the
// thing BEGIN IMMEDIATE in Upsert exists to guarantee under SQLite's
// single-writer model.
func TestUpsertConcurrentSameFingerprint(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	const n = 40
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.Upsert(ctx, projectID, "fp-concurrent", "t", "T", "v", "c", "error", "production", "", time.Now())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent upsert error: %v", err)
		}
	}

	list, _, err := store.List(ListFilter{ProjectID: projectID, Limit: 200})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var found *Issue
	for _, iss := range list {
		if iss.Fingerprint == "fp-concurrent" {
			found = iss
		}
	}
	if found == nil {
		t.Fatal("issue with fingerprint fp-concurrent not found")
	}
	if found.EventCount != n {
		t.Fatalf("expected event_count = %d, got %d (lost update under concurrency)", n, found.EventCount)
	}
}

func TestSparkline24hBucketsByHourAndZeroFillsGaps(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r, err := store.Upsert(ctx, projectID, "fp-spark", "ValueError: x", "ValueError", "x", "checkout", "error", "production", "1.0.0", time.Now())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	issueID := r.Issue.ID

	now := time.Now().UTC()
	insert := func(id string, ts time.Time) {
		_, err := db.Exec(`INSERT INTO events (event_id, issue_id, project_id, timestamp) VALUES (?, ?, ?, ?)`,
			id, issueID, projectID, ts.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	insert("e1", now)                    // current hour
	insert("e2", now)                    // same hour, should add to the same bucket
	insert("e3", now.Add(-5*time.Hour))  // an older bucket
	insert("e4", now.Add(-30*time.Hour)) // outside the 24h window entirely

	out, err := store.Sparkline24h([]int64{issueID})
	if err != nil {
		t.Fatalf("sparkline: %v", err)
	}
	counts := out[issueID]
	if len(counts) != 24 {
		t.Fatalf("expected 24 buckets, got %d", len(counts))
	}
	var total int64
	for _, c := range counts {
		total += c
	}
	if total != 3 {
		t.Fatalf("expected 3 events within the 24h window (e4 excluded), got %d across buckets %v", total, counts)
	}
	if counts[23] != 2 {
		t.Fatalf("expected the most recent bucket to hold the 2 same-hour events, got %d (%v)", counts[23], counts)
	}
}

func TestListFilterByLastSeenRelease(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()
	now := time.Now()

	up := func(fp, release string, at time.Time) {
		t.Helper()
		if _, err := store.Upsert(ctx, projectID, fp, "t-"+fp, "T", "v", "c", "error", "production", release, at); err != nil {
			t.Fatalf("upsert %s: %v", fp, err)
		}
	}
	up("fp-old", "app@1.0.0", now)
	up("fp-new", "app@2.0.0", now)
	up("fp-moved", "app@1.0.0", now)
	// The release column follows the most recent occurrence, so fp-moved
	// leaves app@1.0.0 behind.
	up("fp-moved", "app@2.0.0", now.Add(time.Minute))

	got, total, err := store.List(ListFilter{ProjectID: projectID, Release: "app@1.0.0", Limit: 200})
	if err != nil {
		t.Fatalf("list by 1.0.0: %v", err)
	}
	if total != 1 || len(got) != 1 || got[0].Fingerprint != "fp-old" {
		t.Fatalf("release app@1.0.0 should match only fp-old (last-seen semantics), got total=%d %+v", total, got)
	}

	got, total, err = store.List(ListFilter{ProjectID: projectID, Release: "app@2.0.0", Limit: 200})
	if err != nil {
		t.Fatalf("list by 2.0.0: %v", err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("release app@2.0.0 should match fp-new and fp-moved, got total=%d %+v", total, got)
	}
	for _, iss := range got {
		if iss.Release != "app@2.0.0" {
			t.Fatalf("filtered issue carries release %q, want app@2.0.0", iss.Release)
		}
	}

	// No filter still returns everything; an unknown release matches nothing.
	if _, total, err := store.List(ListFilter{ProjectID: projectID, Limit: 200}); err != nil || total != 3 {
		t.Fatalf("unfiltered total = %d, %v", total, err)
	}
	if _, total, err := store.List(ListFilter{ProjectID: projectID, Release: "app@9.9.9", Limit: 200}); err != nil || total != 0 {
		t.Fatalf("unknown release total = %d, %v", total, err)
	}
}

func TestSparklineBucketIndex(t *testing.T) {
	const current = int64(500000)
	cases := []struct {
		bucketHour int64
		wantIdx    int
		wantOK     bool
	}{
		{current, 23, true},      // current (partial) hour is the rightmost bar
		{current - 1, 22, true},  //
		{current - 23, 0, true},  // oldest visible hour
		{current - 24, 0, false}, // just outside the window
		{current + 1, 0, false},  // future-dated event (skewed client clock)
	}
	for _, c := range cases {
		idx, ok := sparklineBucketIndex(c.bucketHour, current)
		if ok != c.wantOK || (ok && idx != c.wantIdx) {
			t.Errorf("bucketHour %d: got (%d, %v), want (%d, %v)", c.bucketHour, idx, ok, c.wantIdx, c.wantOK)
		}
	}
}

func TestUpsertMutedIssueStaysMuted(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-mute", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err := store.SetMuted(r1.Issue.ID, time.Time{}, 0); err != nil {
		t.Fatalf("mute: %v", err)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-mute", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("upsert on muted issue: %v", err)
	}
	if r2.Issue.Status != StatusMuted {
		t.Fatalf("muted issues should not auto-reopen, got status %q", r2.Issue.Status)
	}
	if r2.Reopened {
		t.Fatal("muted upsert must not report reopened")
	}
	if r2.Issue.EventCount != 2 {
		t.Fatalf("event count should still increment while muted, got %d", r2.Issue.EventCount)
	}
}

func TestUpsertExpiredMuteUnmutes(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-mute-exp", "t", "T", "v", "c", "error", "production", "", time.Now())
	past := time.Now().Add(-time.Hour)
	if err := store.SetMuted(r1.Issue.ID, past, 0); err != nil {
		t.Fatalf("mute: %v", err)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-mute-exp", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("upsert after mute expiry: %v", err)
	}
	if r2.Issue.Status != StatusUnresolved {
		t.Fatalf("expired mute should unmute, got status %q", r2.Issue.Status)
	}
	if !r2.Reopened {
		t.Fatal("lapsed mute should report reopened so rules can alert")
	}
	if !r2.Issue.MutedUntil.IsZero() {
		t.Fatalf("muted_until should be cleared, got %v", r2.Issue.MutedUntil)
	}
}

func TestUpsertCountMuteDecrementsAndLifts(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-mute-n", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err := store.SetMuted(r1.Issue.ID, time.Time{}, 3); err != nil {
		t.Fatalf("mute: %v", err)
	}

	// First two appearances stay muted while the countdown ticks down.
	for want := int64(2); want >= 1; want-- {
		r, err := store.Upsert(ctx, projectID, "fp-mute-n", "t", "T", "v", "c", "error", "production", "", time.Now())
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		if r.Issue.Status != StatusMuted || r.Reopened {
			t.Fatalf("countdown should stay muted, got %+v", r.Issue)
		}
		if r.Issue.MutedCount != want {
			t.Fatalf("expected %d remaining, got %d", want, r.Issue.MutedCount)
		}
	}

	// The crossing event resurfaces the issue and reports reopened.
	r, err := store.Upsert(ctx, projectID, "fp-mute-n", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if r.Issue.Status != StatusUnresolved || !r.Reopened {
		t.Fatalf("countdown exhaustion should unmute+reopen, got %+v", r.Issue)
	}
	if r.Issue.MutedCount != 0 {
		t.Fatalf("countdown should be spent, got %d", r.Issue.MutedCount)
	}
}

func TestMergeMovesEventsAndDeletesLosers(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	w, _ := store.Upsert(ctx, projectID, "fp-w", "winner", "T", "v", "c", "error", "production", "", time.Now())
	l, _ := store.Upsert(ctx, projectID, "fp-l", "loser", "T", "v", "c", "error", "production", "", time.Now())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, e := range []struct {
		eventID string
		issueID int64
	}{
		{"e1", w.Issue.ID},
		{"e2", l.Issue.ID},
		{"e3", l.Issue.ID},
	} {
		if _, err := db.Exec(`INSERT INTO events (event_id, issue_id, project_id, timestamp) VALUES (?, ?, ?, ?)`, e.eventID, e.issueID, projectID, now); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
	if _, err := store.AddNote(l.Issue.ID, "loser note"); err != nil {
		t.Fatalf("add note: %v", err)
	}
	if err := store.SetStatus(w.Issue.ID, StatusResolved); err != nil {
		t.Fatalf("resolve winner: %v", err)
	}

	merged, err := store.Merge(w.Issue.ID, []int64{l.Issue.ID})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if merged.EventCount != 3 {
		t.Fatalf("expected recomputed count 3, got %d", merged.EventCount)
	}
	if merged.Status != StatusResolved {
		t.Fatalf("winner status should be kept, got %q", merged.Status)
	}
	notes, err := store.Notes(w.Issue.ID)
	if err != nil || len(notes) != 1 || notes[0].Body != "loser note" {
		t.Fatalf("loser note should move to winner, got %+v, err %v", notes, err)
	}
	if _, err := store.Get(l.Issue.ID); err == nil {
		t.Fatal("loser should be deleted")
	}
}

func TestMergeRejectsCrossProject(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	p2, err := projects.NewStore(db).Create("Other", "other", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	w, _ := store.Upsert(ctx, projectID, "fp-w2", "winner", "T", "v", "c", "error", "production", "", time.Now())
	l, _ := store.Upsert(ctx, p2.ID, "fp-l2", "loser", "T", "v", "c", "error", "production", "", time.Now())
	if _, err := store.Merge(w.Issue.ID, []int64{l.Issue.ID}); err == nil {
		t.Fatal("cross-project merge must fail")
	}
}

func TestSetStatusClearsMute(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-mute-clr", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err := store.SetMuted(r1.Issue.ID, time.Now().Add(time.Hour), 0); err != nil {
		t.Fatalf("mute: %v", err)
	}
	if err := store.SetStatus(r1.Issue.ID, StatusResolved); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got, err := store.Get(r1.Issue.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != StatusResolved || !got.MutedUntil.IsZero() {
		t.Fatalf("resolve should clear mute, got %+v", got)
	}
}

func TestResolveInNextReleaseKeepsSameReleaseResolved(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-rnr", "t", "T", "v", "c", "error", "production", "1.2.3", time.Now())
	if err := store.ResolveInNextRelease(r1.Issue.ID); err != nil {
		t.Fatalf("resolve in next release: %v", err)
	}
	got, _ := store.Get(r1.Issue.ID)
	if got.Status != StatusResolved || got.ResolvedInRelease != "1.2.3" || !got.ResolvedInNextRelease {
		t.Fatalf("pin mismatch: %+v", got)
	}

	// Same release: stays resolved, no reopen.
	r2, err := store.Upsert(ctx, projectID, "fp-rnr", "t", "T", "v", "c", "error", "production", "1.2.3", time.Now())
	if err != nil {
		t.Fatalf("same-release upsert: %v", err)
	}
	if r2.Issue.Status != StatusResolved || r2.Reopened || !r2.Issue.ResolvedInNextRelease {
		t.Fatalf("same release must stay resolved, got %+v", r2)
	}
}

func TestResolveInNextReleaseReopensOnNewRelease(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-rnr2", "t", "T", "v", "c", "error", "production", "1.2.3", time.Now())
	if err := store.ResolveInNextRelease(r1.Issue.ID); err != nil {
		t.Fatalf("resolve in next release: %v", err)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-rnr2", "t", "T", "v", "c", "error", "production", "1.2.4", time.Now())
	if err != nil {
		t.Fatalf("new-release upsert: %v", err)
	}
	if r2.Issue.Status != StatusUnresolved || !r2.Reopened {
		t.Fatalf("new release must reopen, got %+v", r2)
	}
	if r2.Issue.ResolvedInRelease != "" || r2.Issue.ResolvedInNextRelease {
		t.Fatalf("pin should be cleared on reopen, got %q (next=%v)", r2.Issue.ResolvedInRelease, r2.Issue.ResolvedInNextRelease)
	}
}

func TestPlainResolveStillReopensOnAnyRelease(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-plain", "t", "T", "v", "c", "error", "production", "1.2.3", time.Now())
	if err := store.ResolveInNextRelease(r1.Issue.ID); err != nil {
		t.Fatalf("resolve in next release: %v", err)
	}
	if err := store.SetStatus(r1.Issue.ID, StatusResolved); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got, _ := store.Get(r1.Issue.ID); got.ResolvedInRelease != "" || got.ResolvedInNextRelease {
		t.Fatalf("plain resolve must clear pin and flag, got %q/%v", got.ResolvedInRelease, got.ResolvedInNextRelease)
	}
	r2, err := store.Upsert(ctx, projectID, "fp-plain", "t", "T", "v", "c", "error", "production", "1.2.3", time.Now())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if r2.Issue.Status != StatusUnresolved || !r2.Reopened {
		t.Fatalf("plain resolve must reopen on any event, got %+v", r2)
	}
}

func TestIssueNotesCRUD(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-notes", "t", "T", "v", "c", "error", "production", "", time.Now())

	if _, err := store.AddNote(r1.Issue.ID, "   "); err == nil {
		t.Fatal("want error on empty note")
	}
	if _, err := store.AddNote(r1.Issue.ID, strings.Repeat("x", MaxNoteBytes+1)); err == nil {
		t.Fatal("want error on oversized note")
	}
	n1, err := store.AddNote(r1.Issue.ID, "fixed in staging, watching")
	if err != nil {
		t.Fatalf("add note: %v", err)
	}
	if n1.ID == 0 || n1.Body != "fixed in staging, watching" {
		t.Fatalf("note mismatch: %+v", n1)
	}
	if _, err := store.AddNote(999999, "orphan"); err == nil {
		t.Fatal("want FK error on unknown issue")
	}

	notes, err := store.Notes(r1.Issue.ID)
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes = %v, %v", notes, err)
	}
	if err := store.DeleteNote(r1.Issue.ID, n1.ID); err != nil {
		t.Fatalf("delete note: %v", err)
	}
	notes, _ = store.Notes(r1.Issue.ID)
	if len(notes) != 0 {
		t.Fatalf("want empty notes after delete, got %v", notes)
	}
	// Deleting another issue's note id must not touch this issue's notes.
	n2, _ := store.AddNote(r1.Issue.ID, "keep me")
	if err := store.DeleteNote(r1.Issue.ID+999, n2.ID); err != nil {
		t.Fatalf("scoped delete: %v", err)
	}
	notes, _ = store.Notes(r1.Issue.ID)
	if len(notes) != 1 {
		t.Fatalf("cross-issue delete must not remove notes, got %v", notes)
	}
}

func TestNewSinceWindowsByFirstSeen(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	base := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	mk := func(fp string, at time.Time) {
		t.Helper()
		if _, err := store.Upsert(ctx, projectID, fp, "t-"+fp, "E", "v", "", "error", "production", "1.0", at); err != nil {
			t.Fatal(err)
		}
	}
	mk("old", base)
	mk("mid1", base.Add(48*time.Hour))
	mk("mid2", base.Add(72*time.Hour))
	mk("new", base.Add(120*time.Hour))

	// Window from day 2 on: mid1, mid2, new — biggest event_count first
	// is trivially all 1s here, so assert the set.
	got, err := store.NewSince(projectID, base.Add(24*time.Hour), nil, 10)
	if err != nil || len(got) != 3 {
		t.Fatalf("open window = %v, %v", got, err)
	}
	// Bounded window excludes "new".
	end := base.Add(96 * time.Hour)
	got, err = store.NewSince(projectID, base.Add(24*time.Hour), &end, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("bounded window = %v, %v", got, err)
	}
	for _, iss := range got {
		if iss.FirstSeen.Before(base.Add(24*time.Hour)) || !iss.FirstSeen.Before(end) {
			t.Fatalf("out-of-window issue: %+v", iss)
		}
	}
	// Limit applies.
	got, err = store.NewSince(projectID, base, nil, 2)
	if err != nil || len(got) != 2 {
		t.Fatalf("limited = %v, %v", got, err)
	}
	// Other projects are invisible.
	got, err = store.NewSince(projectID+999, base, nil, 10)
	if err != nil || len(got) != 0 {
		t.Fatalf("other project = %v, %v", got, err)
	}
}

func upsertRelease(t *testing.T, store *Store, projectID int64, fingerprint, release string, at time.Time) *UpsertResult {
	t.Helper()
	r, err := store.Upsert(context.Background(), projectID, fingerprint, "t", "T", "v", "c", "error", "production", release, at)
	if err != nil {
		t.Fatalf("upsert %q at %v: %v", release, at, err)
	}
	return r
}

func TestStaggeredRolloutDoesNotReopenPinnedIssue(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	// Registration order: build-a, then the target's build-b.
	upsertRelease(t, store, projectID, "fp-old", "build-a", base)
	target := upsertRelease(t, store, projectID, "fp-target", "build-b", base.Add(time.Hour))
	if err := store.ResolveInNextRelease(target.Issue.ID); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	r := upsertRelease(t, store, projectID, "fp-target", "build-a", base.Add(2*time.Hour))
	if r.Reopened || r.Issue.Status != StatusResolved {
		t.Fatalf("older release must not reopen a fixed issue, got %+v", r)
	}

	r = upsertRelease(t, store, projectID, "fp-target", "build-c", base.Add(3*time.Hour))
	if !r.Reopened || r.Issue.Status != StatusUnresolved {
		t.Fatalf("newer release must reopen, got %+v", r)
	}
}

func TestPinnedIssueDoesNotReopenWithoutRelease(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	target := upsertRelease(t, store, projectID, "fp-no-release", "app@2.0.0", base)
	if err := store.ResolveInNextRelease(target.Issue.ID); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	r := upsertRelease(t, store, projectID, "fp-no-release", "", base.Add(time.Hour))
	if r.Reopened || r.Issue.Status != StatusResolved {
		t.Fatalf("event without a release must not reopen, got %+v", r)
	}
}

func TestSemverOrderingSkipsOlderReleases(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	// Recent releases use package@version, so versions decide order even
	// though 1.0.1 was registered after 2.0.0.
	upsertRelease(t, store, projectID, "fp-v1", "app@1.0.0", base)
	upsertRelease(t, store, projectID, "fp-v2", "app@2.0.0", base.Add(time.Hour))
	upsertRelease(t, store, projectID, "fp-v3", "app@1.0.1", base.Add(2*time.Hour))
	target := upsertRelease(t, store, projectID, "fp-semver", "app@1.0.0", base)
	if err := store.ResolveInRelease(target.Issue.ID, "app@2.0.0"); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	r := upsertRelease(t, store, projectID, "fp-semver", "app@1.0.1", base.Add(3*time.Hour))
	if r.Reopened || r.Issue.Status != StatusResolved {
		t.Fatalf("older semver release must not reopen, got %+v", r)
	}
	r = upsertRelease(t, store, projectID, "fp-semver", "app@2.0.1", base.Add(4*time.Hour))
	if !r.Reopened || r.Issue.Status != StatusUnresolved {
		t.Fatalf("later semver release must reopen, got %+v", r)
	}
}

func TestResolveInReleaseAndBulkResolveInRelease(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	first := upsertRelease(t, store, projectID, "fp-pin-1", "app@1.0.0", base)
	second := upsertRelease(t, store, projectID, "fp-pin-2", "", base)
	if err := store.ResolveInRelease(first.Issue.ID, "app@3.0.0"); err != nil {
		t.Fatalf("resolve in release: %v", err)
	}
	if got, _ := store.Get(first.Issue.ID); got.ResolvedInRelease != "app@3.0.0" || got.ResolvedInNextRelease {
		t.Fatalf("explicit pin = %q (next=%v), want app@3.0.0 without next-release flag", got.ResolvedInRelease, got.ResolvedInNextRelease)
	}
	if err := store.BulkResolveInRelease([]int64{first.Issue.ID, second.Issue.ID}, ""); err != nil {
		t.Fatalf("bulk resolve: %v", err)
	}
	gotPin, _ := store.Get(first.Issue.ID)
	gotCurrent, _ := store.Get(second.Issue.ID)
	if gotPin.ResolvedInRelease != "app@1.0.0" || gotCurrent.ResolvedInRelease != "" || !gotPin.ResolvedInNextRelease || !gotCurrent.ResolvedInNextRelease {
		t.Fatalf("bulk resolve in next release should pin to each issue's release with flag: %q/%v, %q/%v", gotPin.ResolvedInRelease, gotPin.ResolvedInNextRelease, gotCurrent.ResolvedInRelease, gotCurrent.ResolvedInNextRelease)
	}
	if err := store.BulkResolveInRelease([]int64{second.Issue.ID}, "app@4.0.0"); err != nil {
		t.Fatalf("bulk resolve in release: %v", err)
	}
	if got, _ := store.Get(second.Issue.ID); got.ResolvedInRelease != "app@4.0.0" || got.ResolvedInNextRelease {
		t.Fatalf("bulk explicit pin = %q (next=%v)", got.ResolvedInRelease, got.ResolvedInNextRelease)
	}
}

func TestResolvedAtAndByLifecycle(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()

	r1, _ := store.Upsert(ctx, projectID, "fp-resolved-by", "t", "T", "v", "c", "error", "production", "", time.Now())
	other, _ := store.Upsert(ctx, projectID, "fp-resolved-by-2", "t2", "T", "v", "c", "error", "production", "", time.Now())
	if got, _ := store.Get(r1.Issue.ID); !got.ResolvedAt.IsZero() || got.ResolvedBy != "" {
		t.Fatalf("new issue resolved_at/by = %v/%q, want zero/empty", got.ResolvedAt, got.ResolvedBy)
	}

	before := time.Now().Add(-time.Minute)
	if err := store.SetStatusBy(r1.Issue.ID, StatusResolved, "alice"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if err := store.BulkSetStatusBy([]int64{other.Issue.ID}, StatusResolved, "bob"); err != nil {
		t.Fatalf("bulk resolve: %v", err)
	}
	if got, _ := store.Get(r1.Issue.ID); got.ResolvedBy != "alice" || got.ResolvedAt.IsZero() || got.ResolvedAt.Before(before) {
		t.Fatalf("resolved_at/by = %v/%q, want recent/alice", got.ResolvedAt, got.ResolvedBy)
	}
	if got, _ := store.Get(other.Issue.ID); got.ResolvedBy != "bob" || got.ResolvedAt.IsZero() {
		t.Fatalf("bulk resolved_at/by = %v/%q, want set/bob", got.ResolvedAt, got.ResolvedBy)
	}

	// Leaving resolved clears both, however the issue leaves.
	if err := store.SetStatus(r1.Issue.ID, StatusUnresolved); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, _ := store.Get(r1.Issue.ID); !got.ResolvedAt.IsZero() || got.ResolvedBy != "" {
		t.Fatalf("after reopen resolved_at/by = %v/%q, want cleared", got.ResolvedAt, got.ResolvedBy)
	}

	if err := store.ResolveInReleaseBy(r1.Issue.ID, "app@2.0.0", "api-key:ci"); err != nil {
		t.Fatalf("resolve in release: %v", err)
	}
	if got, _ := store.Get(r1.Issue.ID); got.ResolvedBy != "api-key:ci" || got.ResolvedAt.IsZero() {
		t.Fatalf("pinned resolve resolved_at/by = %v/%q, want set/api-key:ci", got.ResolvedAt, got.ResolvedBy)
	}

	// A regressing occurrence of a plainly resolved issue reopens it and
	// clears the resolve trail. (The pinned resolve above would not
	// regress on a release-less occurrence, so re-resolve plainly first.)
	if err := store.SetStatus(r1.Issue.ID, StatusUnresolved); err != nil {
		t.Fatalf("reopen before plain resolve: %v", err)
	}
	if err := store.SetStatusBy(r1.Issue.ID, StatusResolved, "api-key:ci"); err != nil {
		t.Fatalf("plain resolve: %v", err)
	}
	r2, err := store.Upsert(ctx, projectID, "fp-resolved-by", "t", "T", "v", "c", "error", "production", "", time.Now())
	if err != nil {
		t.Fatalf("regressing upsert: %v", err)
	}
	if !r2.Reopened || !r2.Issue.ResolvedAt.IsZero() || r2.Issue.ResolvedBy != "" {
		t.Fatalf("after regression resolved_at/by = %v/%q (reopened=%v), want cleared", r2.Issue.ResolvedAt, r2.Issue.ResolvedBy, r2.Reopened)
	}

	// Muting a resolved issue clears it too.
	if err := store.SetStatusBy(other.Issue.ID, StatusResolved, "carol"); err != nil {
		t.Fatalf("re-resolve: %v", err)
	}
	if err := store.SetMuted(other.Issue.ID, time.Time{}, 0); err != nil {
		t.Fatalf("mute: %v", err)
	}
	if got, _ := store.Get(other.Issue.ID); !got.ResolvedAt.IsZero() || got.ResolvedBy != "" {
		t.Fatalf("after mute resolved_at/by = %v/%q, want cleared", got.ResolvedAt, got.ResolvedBy)
	}
}

// The "Trace: <id>" suffix detector issues carry in their exception value
// is parsed into the structured LatestTraceID at upsert time; a later
// trace-less occurrence must not erase it, and an explicit update wins.
func TestUpsertStoresLatestTraceID(t *testing.T) {
	db, projectID := newTestDB(t)
	store := NewStore(db)
	ctx := context.Background()
	const trace1 = "0123456789abcdef0123456789abcdef"
	const trace2 = "fedcba9876543210fedcba9876543210"

	r1, err := store.Upsert(ctx, projectID, "fp-trace", "N+1", "NPlusOneQuery",
		`Transaction "GET /x" ran 4 queries. Trace: `+trace1, "", "warning", "production", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r1.Issue.LatestTraceID != trace1 {
		t.Fatalf("latest trace = %q, want %q", r1.Issue.LatestTraceID, trace1)
	}

	r2, err := store.Upsert(ctx, projectID, "fp-trace", "N+1", "NPlusOneQuery",
		"no trace here", "", "warning", "production", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r2.Issue.LatestTraceID != trace1 {
		t.Fatalf("trace-less upsert erased trace: %q, want %q", r2.Issue.LatestTraceID, trace1)
	}

	r3, err := store.Upsert(ctx, projectID, "fp-trace", "N+1", "NPlusOneQuery",
		`Transaction "GET /x" ran 5 queries. Trace: `+trace2, "", "warning", "production", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r3.Issue.LatestTraceID != trace2 {
		t.Fatalf("latest trace = %q, want %q", r3.Issue.LatestTraceID, trace2)
	}

	if err := store.SetLatestTraceID(r3.Issue.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Get(r3.Issue.ID); got.LatestTraceID != trace2 {
		t.Fatalf("empty SetLatestTraceID changed trace to %q", got.LatestTraceID)
	}
	if got := TraceIDFromExceptionValue("Trace: not a trace"); got != "" {
		t.Fatalf("prose parsed as trace id: %q", got)
	}
	if got := TraceIDFromExceptionValue("Trace: -"); got != "" {
		t.Fatalf("placeholder parsed as trace id: %q", got)
	}
}
