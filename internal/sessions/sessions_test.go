package sessions

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/projects"
)

func setup(t *testing.T) (*Store, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return NewStore(db), p.ID
}

func TestUpsertAndCrashFree(t *testing.T) {
	s, pid := setup(t)
	// 3 healthy (2 users), 1 crashed (1 user).
	updates := []string{
		`{"sid":"a","did":"u1","release":"1.0","status":"ok"}`,
		`{"sid":"b","did":"u1","release":"1.0","status":"exited"}`,
		`{"sid":"c","did":"u2","release":"1.0","status":"ok"}`,
		`{"sid":"d","did":"u3","release":"1.0","status":"crashed"}`,
	}
	for _, u := range updates {
		if err := s.UpsertSession(pid, []byte(u)); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}
	// Status update on the same sid replaces, not duplicates.
	if err := s.UpsertSession(pid, []byte(`{"sid":"a","did":"u1","release":"1.0","status":"errored"}`)); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	if err := s.UpsertSession(pid, []byte(`{"nope":true}`)); err == nil {
		t.Fatal("want error on missing sid")
	}
	if err := s.UpsertSession(pid, []byte(`not json`)); err == nil {
		t.Fatal("want error on bad json")
	}

	sum, err := s.CrashFree(pid, "", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	if sum.TotalSessions != 4 {
		t.Fatalf("sessions = %d, want 4", sum.TotalSessions)
	}
	if sum.CrashFreeSessions != 75 {
		t.Fatalf("crash-free sessions = %v, want 75", sum.CrashFreeSessions)
	}
	if sum.TotalUsers != 3 {
		t.Fatalf("users = %d, want 3", sum.TotalUsers)
	}
	if diff := sum.CrashFreeUsers - 100*2.0/3.0; diff < -0.001 || diff > 0.001 {
		t.Fatalf("crash-free users = %v, want 66.67", sum.CrashFreeUsers)
	}
}

func TestAggregatesFeedSessions(t *testing.T) {
	s, pid := setup(t)
	now := time.Now().UTC().Format(time.RFC3339)
	body := `{"attrs":{"release":"2.0","environment":"prod"},"aggregates":[
		{"started":"` + now + `","exited":8,"errored":1,"crashed":1,"abnormal":0},
		{"started":"` + now + `","exited":5,"crashed":0,"abnormal":0}
	]}`
	if err := s.AddAggregates(pid, []byte(body)); err != nil {
		t.Fatalf("aggregates: %v", err)
	}
	sum, err := s.CrashFree(pid, "2.0", time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	// 15 sessions, 1 crashed -> 93.33%.
	if sum.TotalSessions != 15 {
		t.Fatalf("sessions = %d, want 15", sum.TotalSessions)
	}
	if diff := sum.CrashFreeSessions - 100*14.0/15.0; diff < -0.001 || diff > 0.001 {
		t.Fatalf("crash-free = %v", sum.CrashFreeSessions)
	}
	// Idempotent day buckets must not double count on re-ingest of the
	// same day... (SDKs resend on retry; each receipt sums, which matches
	// Sentry's at-least-once aggregate semantics.)
}

func TestNormalizeStatus(t *testing.T) {
	cases := map[string]string{
		"ok":            "ok",
		" EXITED ":      "exited",
		"Errored":       "errored",
		"crashed":       "crashed",
		"abnormal":      "abnormal",
		"unhandled":     "errored",
		" Unhandled ":   "errored",
		"something-new": "errored",
		"":              "ok", // session init has no status yet
	}
	for in, want := range cases {
		if got := normalizeStatus(in); got != want {
			t.Errorf("normalizeStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHealthyCountClamped(t *testing.T) {
	if got := healthyCount(5, 3); got != 2 {
		t.Fatalf("healthyCount(5, 3) = %d, want 2", got)
	}
	// A resend of a terminal update can push errors past total.
	if got := healthyCount(3, 5); got != 0 {
		t.Fatalf("healthyCount(3, 5) = %d, want 0", got)
	}
}

func TestUnhandledAndUnknownSessionsAreErroredNotCrashed(t *testing.T) {
	s, pid := setup(t)
	started := "2026-10-27T10:00:00Z"
	updates := []string{
		`{"sid":"a","did":"u1","status":"unhandled","errors":1,"started":"` + started + `"}`,
		`{"sid":"b","did":"u1","status":"something-new","errors":0,"started":"` + started + `"}`,
		`{"sid":"c","did":"u2","status":"ok","errors":2,"started":"` + started + `"}`,
		`{"sid":"d","did":"u2","status":"exited","errors":0,"started":"` + started + `"}`,
		`{"sid":"e","did":"u3","status":"crashed","errors":1,"started":"` + started + `"}`,
		`{"sid":"f","did":"u4","status":"abnormal","errors":0,"started":"` + started + `"}`,
	}
	for _, u := range updates {
		if err := s.UpsertSession(pid, []byte(u)); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}

	since := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	pts, err := s.HealthTimeseries(pid, since)
	if err != nil {
		t.Fatalf("timeseries: %v", err)
	}
	// Only "d" is healthy; unhandled, unknown and handled errors are errored.
	// Only crashed/abnormal are fatal, each counted once.
	if len(pts) != 1 || pts[0].Healthy != 1 || pts[0].Crashed != 2 {
		t.Fatalf("points = %+v", pts)
	}

	sum, err := s.CrashFree(pid, "", since)
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	if sum.TotalSessions != 6 || sum.TotalUsers != 4 {
		t.Fatalf("totals = %+v", sum)
	}
	if diff := sum.CrashFreeSessions - 100*4.0/6.0; diff < -0.001 || diff > 0.001 {
		t.Fatalf("crash-free sessions = %v, want 66.67", sum.CrashFreeSessions)
	}
	if sum.CrashFreeUsers != 50 {
		t.Fatalf("crash-free users = %v, want 50", sum.CrashFreeUsers)
	}
}

func TestUnhandledAggregatesFoldIntoErrored(t *testing.T) {
	s, pid := setup(t)
	started := "2026-10-27T10:00:00Z"
	body := `{"attrs":{"release":"2.0","environment":"prod"},"aggregates":[
		{"started":"` + started + `","exited":4,"errored":2,"unhandled":3,"crashed":1,"abnormal":1}
	]}`
	if err := s.AddAggregates(pid, []byte(body)); err != nil {
		t.Fatalf("aggregates: %v", err)
	}

	since := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	pts, err := s.HealthTimeseries(pid, since)
	if err != nil {
		t.Fatalf("timeseries: %v", err)
	}
	// 4 healthy; the 3 unhandled are errored, never crashed.
	if len(pts) != 1 || pts[0].Healthy != 4 || pts[0].Crashed != 2 {
		t.Fatalf("points = %+v", pts)
	}

	sum, err := s.CrashFree(pid, "2.0", since)
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	if sum.TotalSessions != 11 {
		t.Fatalf("sessions = %d, want 11", sum.TotalSessions)
	}
	if diff := sum.CrashFreeSessions - 100*9.0/11.0; diff < -0.001 || diff > 0.001 {
		t.Fatalf("crash-free = %v, want 81.82", sum.CrashFreeSessions)
	}
}

func TestHealthTimeseriesAndReleases(t *testing.T) {
	s, pid := setup(t)
	if err := s.UpsertSession(pid, []byte(`{"sid":"a","did":"u1","release":"1.0","started":"2026-10-27T10:00:00Z","status":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSession(pid, []byte(`{"sid":"b","did":"u2","release":"1.0","started":"2026-10-27T11:00:00Z","status":"crashed"}`)); err != nil {
		t.Fatal(err)
	}
	pts, err := s.HealthTimeseries(pid, time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("timeseries: %v", err)
	}
	if len(pts) != 1 || pts[0].Healthy != 1 || pts[0].Crashed != 1 {
		t.Fatalf("points = %+v", pts)
	}

	rel, err := s.Releases(pid)
	if err != nil {
		t.Fatalf("releases: %v", err)
	}
	if len(rel) != 1 || rel[0].Release != "1.0" {
		t.Fatalf("releases = %+v", rel)
	}
	if rel[0].Sessions != 2 || rel[0].Users != 2 {
		t.Fatalf("release row = %+v", rel[0])
	}
	if rel[0].CrashFreeSessions != 50 {
		t.Fatalf("crash-free = %v", rel[0].CrashFreeSessions)
	}
}

func TestHealthTimeseriesHourlyBuckets(t *testing.T) {
	s, pid := setup(t)
	now := time.Now().UTC().Truncate(time.Hour)
	h1 := now.Add(-2 * time.Hour)
	h2 := now.Add(-1 * time.Hour)
	at := func(h time.Time, min int) string {
		return h.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	}
	updates := []string{
		`{"sid":"a","did":"u1","started":"` + at(h1, 10) + `","status":"ok"}`,
		`{"sid":"b","did":"u2","started":"` + at(h1, 40) + `","status":"crashed"}`,
		`{"sid":"c","did":"u1","started":"` + at(h2, 5) + `","status":"ok"}`,
	}
	for _, u := range updates {
		if err := s.UpsertSession(pid, []byte(u)); err != nil {
			t.Fatal(err)
		}
	}
	// Two minute buckets inside h1 merge into one hourly point.
	body := `{"aggregates":[
		{"started":"` + at(h1, 5) + `","exited":3},
		{"started":"` + at(h1, 50) + `","exited":2,"crashed":1}
	]}`
	if err := s.AddAggregates(pid, []byte(body)); err != nil {
		t.Fatal(err)
	}
	// A pre-change day-only aggregate row has no intra-day placement:
	// hourly mode skips it, whole-window totals still count it.
	legacyDay := h2.Format("2006-01-02")
	if _, err := s.db.Exec(`INSERT INTO sdk_session_buckets (day, project_id, exited) VALUES (?, ?, 7)`, legacyDay, pid); err != nil {
		t.Fatal(err)
	}

	since := now.Add(-24 * time.Hour)
	pts, err := s.HealthTimeseries(pid, since)
	if err != nil {
		t.Fatalf("timeseries: %v", err)
	}
	// h1: 1 healthy + 1 crashed individual, +5 exited / 1 crashed aggregate.
	want := []HealthPoint{
		{Bucket: h1.Format("2006-01-02 15:00"), Healthy: 6, Crashed: 2},
		{Bucket: h2.Format("2006-01-02 15:00"), Healthy: 1, Crashed: 0},
	}
	if len(pts) != len(want) {
		t.Fatalf("points = %+v, want %+v", pts, want)
	}
	for i := range want {
		if pts[i] != want[i] {
			t.Fatalf("points = %+v, want %+v", pts, want)
		}
	}

	sum, err := s.CrashFree(pid, "", since)
	if err != nil {
		t.Fatalf("crashfree: %v", err)
	}
	// 3 individual + 6 aggregate + 7 legacy = 16 sessions, 2 crashed.
	if sum.TotalSessions != 16 {
		t.Fatalf("total sessions = %d, want 16", sum.TotalSessions)
	}
}

func TestReleaseEnvironmentsGroupsEventsAndSessions(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "env.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	pid := p.ID
	now := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

	iss, err := issues.NewStore(db).Upsert(t.Context(), pid, "fp", "Bug", "E", "v", "", "error", "production", "2.0", now)
	if err != nil {
		t.Fatal(err)
	}
	evStore := events.NewStore(db)
	for i, env := range []string{"production", "production", "staging"} {
		if err := evStore.Insert(&events.Event{
			EventID:     "e" + string(rune('0'+i)) + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
			IssueID:     iss.Issue.ID,
			ProjectID:   pid,
			Environment: env,
			Release:     "2.0",
			Timestamp:   now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	s := NewStore(db)
	if err := s.UpsertSession(pid, []byte(`{"sid":"a","did":"u1","release":"2.0","environment":"production","started":"2026-10-27T10:00:00Z","status":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertSession(pid, []byte(`{"sid":"b","did":"u2","release":"2.0","environment":"staging","started":"2026-10-27T10:00:00Z","status":"ok"}`)); err != nil {
		t.Fatal(err)
	}

	rows, err := s.ReleaseEnvironments(pid, "2.0")
	if err != nil {
		t.Fatalf("envs: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].Environment != "production" || rows[0].Events != 2 || rows[0].Sessions != 1 {
		t.Fatalf("production row = %+v", rows[0])
	}
	if rows[1].Environment != "staging" || rows[1].Events != 1 || rows[1].Sessions != 1 {
		t.Fatalf("staging row = %+v", rows[1])
	}

	empty, err := s.ReleaseEnvironments(pid, "9.9")
	if err != nil || len(empty) != 0 {
		t.Fatalf("unknown release = %v, %v", empty, err)
	}
}

func TestReleasesIncludesRegisteredButUnseenVersion(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO releases (project_id, release, first_seen) VALUES (?, 'draft@1', '2026-01-01T00:00:00Z')`, p.ID); err != nil {
		t.Fatalf("register release: %v", err)
	}
	rel, err := NewStore(db).Releases(p.ID)
	if err != nil {
		t.Fatalf("releases: %v", err)
	}
	if len(rel) != 1 || rel[0].Release != "draft@1" || rel[0].Events != 0 || rel[0].FirstSeen != "2026-01-01T00:00:00Z" {
		t.Fatalf("releases = %+v", rel)
	}
}
