package httpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/issues"
)

func projectListEnvelopeIDs(t *testing.T, body []byte) map[float64]bool {
	t.Helper()
	var env struct {
		Items []struct {
			ID float64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode project envelope: %v (%s)", err, body)
	}
	out := map[float64]bool{}
	for _, item := range env.Items {
		out[item.ID] = true
	}
	return out
}

func hasID(set map[float64]bool, id int64) bool { return set[float64(id)] }

func TestProjectListPlatformFilter(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)

	python, err := ps.Create("Python app", "py-app", "production", "python-django", 0)
	if err != nil {
		t.Fatal(err)
	}
	goland, err := ps.Create("Go app", "go-app", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ps.Create("Node app", "node-app", "production", "node-express", 0)
	if err != nil {
		t.Fatal(err)
	}

	// No parameters still returns the legacy bare array.
	bare := get(t, s, "/api/v1/projects", cookie)
	if bare.Code != http.StatusOK || len(projectIDsInList(t, bare.Body.Bytes())) != 3 {
		t.Fatalf("bare list = %d %s", bare.Code, bare.Body.String())
	}

	rec := get(t, s, "/api/v1/projects?platform=go", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("platform list = %d %s", rec.Code, rec.Body.String())
	}
	got := projectListEnvelopeIDs(t, rec.Body.Bytes())
	if len(got) != 1 || !hasID(got, goland.ID) {
		t.Fatalf("platform=go = %v, want only %d", got, goland.ID)
	}

	rec = get(t, s, "/api/v1/projects?platform=go,python-django", cookie)
	got = projectListEnvelopeIDs(t, rec.Body.Bytes())
	if len(got) != 2 || !hasID(got, goland.ID) || !hasID(got, python.ID) {
		t.Fatalf("platform list = %v, want both go and python", got)
	}

	// An unknown platform matches nothing; it does not silently widen the list.
	rec = get(t, s, "/api/v1/projects?platform=not-a-platform", cookie)
	if got = projectListEnvelopeIDs(t, rec.Body.Bytes()); len(got) != 0 {
		t.Fatalf("unknown platform = %v, want empty", got)
	}
}

func TestProjectListSeenFilterRespectsScope(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.CreateUser("dev", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)

	recent, err := ps.Create("Recent", "recent", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	monthOld, err := ps.Create("Month old", "month-old", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := ps.Create("Stale", "stale", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}

	issueStore := issues.NewStore(s.DB)
	now := time.Now().UTC()
	for i, item := range []struct {
		projectID int64
		seen      time.Time
	}{
		{recent.ID, now.Add(-time.Hour)},
		{monthOld.ID, now.AddDate(0, 0, -60)},
		{stale.ID, now.AddDate(0, 0, -120)},
	} {
		if _, err := issueStore.Upsert(context.Background(), item.projectID, "fp-"+string(rune('a'+i)), "Issue", "Error", "", "", "error", "production", "", item.seen); err != nil {
			t.Fatalf("upsert issue: %v", err)
		}
	}

	check := func(path, cookie string, want map[int64]bool) {
		t.Helper()
		rec := get(t, s, path, cookie)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
		gotIDs := projectListEnvelopeIDs(t, rec.Body.Bytes())
		got := map[int64]bool{}
		for id := range gotIDs {
			got[int64(id)] = true
		}
		if len(got) != len(want) {
			t.Fatalf("GET %s = %v, want %v", path, got, want)
		}
		for id := range want {
			if !got[id] {
				t.Fatalf("GET %s missing project %d (got %v)", path, id, got)
			}
		}
	}

	check("/api/v1/projects?seen=24h", adminCookie, map[int64]bool{recent.ID: true})
	check("/api/v1/projects?seen=7d", adminCookie, map[int64]bool{recent.ID: true})
	check("/api/v1/projects?seen=90d", adminCookie, map[int64]bool{recent.ID: true, monthOld.ID: true})
	// Longer windows are clamped, so the 120-day-old project stays out.
	check("/api/v1/projects?seen=365d", adminCookie, map[int64]bool{recent.ID: true, monthOld.ID: true})
	check("/api/v1/projects?seen=garbage", adminCookie, map[int64]bool{recent.ID: true, monthOld.ID: true, stale.ID: true})

	// A member with no grants sees nothing, even though admin sees matches.
	check("/api/v1/projects?seen=90d", memberCookie, map[int64]bool{})

	// Grant only the stale project: the activity filter still cannot pull in
	// projects outside the member's scope.
	if rec := postJSON(t, s, http.MethodPost, "/api/v1/projects/"+itoa(stale.ID)+"/access/members", adminCookie,
		`{"userId":`+itoa(member.ID)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("grant member = %d %s", rec.Code, rec.Body.String())
	}
	check("/api/v1/projects?seen=90d", memberCookie, map[int64]bool{})

	// The unfiltered bare array still contains exactly the granted project.
	bare := get(t, s, "/api/v1/projects", memberCookie)
	ids := projectIDsInList(t, bare.Body.Bytes())
	if len(ids) != 1 || !ids[float64(stale.ID)] {
		t.Fatalf("member bare list = %v, want only %d", ids, stale.ID)
	}
}

func TestProjectListSeenSinceParsing(t *testing.T) {
	now := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		raw  string
		want time.Duration // 0 means the filter is disabled
	}{
		{"", 0},
		{"garbage", 0},
		{"0d", 0},
		{"24h", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"90d", 90 * 24 * time.Hour},
		{"365d", 90 * 24 * time.Hour},
		{"2160h", 90 * 24 * time.Hour},
		{"999999999d", 90 * 24 * time.Hour},
	}
	for _, tc := range cases {
		got := projectListSeenSince(tc.raw, now)
		if tc.want == 0 {
			if !got.IsZero() {
				t.Fatalf("%q: got %v, want disabled", tc.raw, got)
			}
			continue
		}
		if want := now.Add(-tc.want); !got.Equal(want) {
			t.Fatalf("%q: got %v, want %v", tc.raw, got, want)
		}
	}
}
