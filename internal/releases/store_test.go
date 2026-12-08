package releases

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

func testStore(t *testing.T) (*Store, *database.DB, []int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "releases.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	ps := projects.NewStore(db)
	ids := []int64{}
	for _, slug := range []string{"web", "api"} {
		p, err := ps.Create(slug, slug, "production", "javascript", 0)
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		ids = append(ids, p.ID)
	}
	return NewStore(db), db, ids
}

func TestCreateListAndFinalize(t *testing.T) {
	s, _, ids := testStore(t)
	if err := s.Create(ids, "web@1.2.3", "2026-01-01T10:00:00Z", "", []Ref{{CommitID: "abc123", Repository: "org/repo"}}); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Repeating with extra metadata must not push the registration time.
	if err := s.Create(ids, "web@1.2.3", "2027-01-01T10:00:00Z", "", nil); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	rel, err := s.Get("web@1.2.3", ids)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if rel.ShortVersion != "1.2.3" || rel.DateReleased != "" || rel.FirstSeen != "2026-01-01T10:00:00Z" {
		t.Fatalf("release = %+v", rel)
	}
	if len(rel.Refs) != 1 || rel.Refs[0].CommitID != "abc123" {
		t.Fatalf("refs = %+v", rel.Refs)
	}
	if len(rel.Projects) != 2 || rel.Projects[0] != "api" || rel.Projects[1] != "web" {
		t.Fatalf("projects = %v", rel.Projects)
	}

	if err := s.Finalize(ids, "web@1.2.3", "2026-01-02T10:00:00Z"); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	rel, err = s.Get("web@1.2.3", ids)
	if err != nil || rel.DateReleased != "2026-01-02T10:00:00Z" {
		t.Fatalf("finalized release = %+v, err = %v", rel, err)
	}
	list, err := s.List(nil)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if _, err := s.Get("missing", ids); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing release err = %v", err)
	}
}

func TestCommitsAndDeploys(t *testing.T) {
	s, _, ids := testStore(t)
	if err := s.Create(ids, "1.0", "", "", nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	commits := []Commit{
		{ID: "aaa", Message: "first", AuthorName: "A", Timestamp: "2026-01-01T00:00:00Z"},
		{ID: "bbb", Message: "second", AuthorEmail: "b@example.com"},
	}
	if err := s.SetCommits(ids, "1.0", commits); err != nil {
		t.Fatalf("set commits: %v", err)
	}
	got, err := s.Commits("1.0", ids)
	if err != nil || len(got) != 2 {
		t.Fatalf("commits = %+v, err = %v", got, err)
	}
	// Setting again replaces rather than appends.
	if err := s.SetCommits(ids, "1.0", commits[:1]); err != nil {
		t.Fatalf("replace commits: %v", err)
	}
	got, _ = s.Commits("1.0", ids)
	if len(got) != 1 || got[0].ID != "aaa" {
		t.Fatalf("replaced commits = %+v", got)
	}

	d, err := s.CreateDeploy(ids, "1.0", Deploy{Environment: "production", Name: "deploy-1", URL: "https://example.com"})
	if err != nil || d.ID == "" || d.CreatedAt == "" {
		t.Fatalf("deploy = %+v, err = %v", d, err)
	}
	deploys, err := s.Deploys("1.0", ids)
	if err != nil || len(deploys) != 2 || deploys[0].Environment != "production" {
		t.Fatalf("deploys = %+v, err = %v", deploys, err)
	}
	rel, _ := s.Get("1.0", ids)
	if rel.CommitCount != 1 || rel.DeployCount != 2 {
		t.Fatalf("counts = %+v", rel)
	}
}

func TestDeleteGuards(t *testing.T) {
	s, db, ids := testStore(t)
	if err := s.Create(ids, "guarded@1", "", "", nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO issues (project_id, fingerprint, title, status, first_seen, last_seen, release)
		VALUES (?, 'fp', 'boom', 'unresolved', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'guarded@1')`, ids[0]); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	if err := s.Delete("guarded@1", ids); !errors.Is(err, ErrIssueFirstRelease) {
		t.Fatalf("delete with issue = %v", err)
	}

	// A release with health data is also protected, even without issues.
	if err := s.Create(ids, "guarded@2", "", "", nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sdk_sessions (project_id, sid, release, started, status)
		VALUES (?, 'sid-1', 'guarded@2', '2026-01-01T00:00:00Z', 'ok')`, ids[0]); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := s.Delete("guarded@2", ids); !errors.Is(err, ErrReleaseHasHealth) {
		t.Fatalf("delete with health = %v", err)
	}

	// A clean release deletes cleanly, including attached records and maps.
	if err := s.Create(ids, "clean@1", "", "", nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.SetCommits(ids, "clean@1", []Commit{{ID: "abc"}}); err != nil {
		t.Fatalf("commits: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO source_maps (project_id, release, bundle_url, content, size_bytes)
		VALUES (?, 'clean@1', 'app.js', '{}', 2)`, ids[0]); err != nil {
		t.Fatalf("insert map: %v", err)
	}
	if err := s.Delete("clean@1", ids); err != nil {
		t.Fatalf("delete clean: %v", err)
	}
	for _, tc := range []struct{ table, version string }{
		{"releases", "clean@1"}, {"release_commits", "clean@1"}, {"source_maps", "clean@1"},
	} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+tc.table+` WHERE release = ?`, tc.version).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s rows = %d, err = %v", tc.table, n, err)
		}
	}
}

func TestChunks(t *testing.T) {
	s, _, _ := testStore(t)
	if err := s.PutChunk("sum", "chunk-a", `{"a.js.map":"map"}`); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.PutChunk("sum", "chunk-a", `{"a.js.map":"new"}`); err != nil {
		t.Fatalf("replace: %v", err)
	}
	parts, err := s.Chunks("sum", []string{"chunk-a"})
	if err != nil || len(parts) != 1 || parts[0] != `{"a.js.map":"new"}` {
		t.Fatalf("chunks = %v, err = %v", parts, err)
	}
	if _, err := s.Chunks("sum", []string{"missing"}); err == nil {
		t.Fatal("expected error for missing chunk")
	}
	if err := s.DeleteChunks("sum"); err != nil {
		t.Fatalf("delete chunks: %v", err)
	}
	if _, err := s.Chunks("sum", []string{"chunk-a"}); err == nil {
		t.Fatal("expected error after deleting chunks")
	}
}
