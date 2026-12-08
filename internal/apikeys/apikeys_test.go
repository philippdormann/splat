package apikeys

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

func setup(t *testing.T) (*Store, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := projects.NewStore(db).Create("P", "p", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return NewStore(db), p.ID
}

func TestCreateValidateRoundTrip(t *testing.T) {
	s, pid := setup(t)
	k, err := s.Create("ci", sql.NullInt64{Int64: pid, Valid: true}, []string{"ingest", "read"}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(k.Secret, "egt_") {
		t.Fatalf("secret missing prefix: %q", k.Secret)
	}
	if k.Prefix != k.Secret[:12] {
		t.Fatalf("prefix mismatch: %q vs %q", k.Prefix, k.Secret)
	}
	got, err := s.Validate(k.Secret)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got.Secret != "" {
		t.Fatal("reads must never return the secret")
	}
	if !got.HasScope(ScopeIngest) || !got.HasScope(ScopeRead) || got.HasScope(ScopeWrite) {
		t.Fatalf("scopes wrong: %v", got.Scopes)
	}
	if !got.ProjectID.Valid || got.ProjectID.Int64 != pid {
		t.Fatalf("project binding wrong: %+v", got.ProjectID)
	}
	if _, err := s.Validate("egt_" + strings.Repeat("0", 48)); err == nil {
		t.Fatal("want error on wrong secret")
	}
	if _, err := s.Validate(""); err == nil {
		t.Fatal("want error on empty secret")
	}
}

func TestDefaultScopeAndBadInput(t *testing.T) {
	s, _ := setup(t)
	k, err := s.Create("x", sql.NullInt64{}, nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(k.Scopes) != 1 || k.Scopes[0] != ScopeRead {
		t.Fatalf("default scopes = %v", k.Scopes)
	}
	if _, err := s.Create("x", sql.NullInt64{}, []string{"root"}, ""); err == nil {
		t.Fatal("want error on unknown scope")
	}
	if _, err := s.Create("x", sql.NullInt64{}, nil, "tomorrow-ish"); err == nil {
		t.Fatal("want error on bad expiry")
	}
}

func TestExpiryAndRevoke(t *testing.T) {
	s, _ := setup(t)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	k, err := s.Create("old", sql.NullInt64{}, []string{"read"}, past)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Validate(k.Secret); err == nil {
		t.Fatal("expired key must not validate")
	}
	live, err := s.Create("live", sql.NullInt64{}, []string{"read"}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.Revoke(live.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := s.Validate(live.Secret); err == nil {
		t.Fatal("revoked key must not validate")
	}
}

func TestRotate(t *testing.T) {
	s, pid := setup(t)
	k, err := s.Create("rot", sql.NullInt64{Int64: pid, Valid: true}, []string{"read", "write"}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	next, err := s.Rotate(k.ID)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if next.Secret == "" || next.Secret == k.Secret {
		t.Fatal("rotation must mint a fresh secret")
	}
	if _, err := s.Validate(k.Secret); err == nil {
		t.Fatal("old secret must die on rotation")
	}
	got, err := s.Validate(next.Secret)
	if err != nil {
		t.Fatalf("new secret must validate: %v", err)
	}
	if got.Name != "rot" || !got.ProjectID.Valid {
		t.Fatalf("rotation must preserve attributes: %+v", got)
	}
}

func TestListHidesSecrets(t *testing.T) {
	s, _ := setup(t)
	if _, err := s.Create("a", sql.NullInt64{}, nil, ""); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if list[0].Secret != "" {
		t.Fatal("list must never return secrets")
	}
}

func TestReleasesScopeNormalizesAliases(t *testing.T) {
	s, _ := setup(t)
	k, err := s.Create("automation", sql.NullInt64{}, []string{"ci", "release", "read"}, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, err := s.Validate(k.Secret)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if !got.HasScope(ScopeReleases) || !got.HasScope(ScopeRead) || len(got.Scopes) != 2 {
		t.Fatalf("scopes = %v, want canonical releases + read", got.Scopes)
	}
}

func parentKey(t *testing.T, s *Store, pid int64, expires string) Key {
	t.Helper()
	k, err := s.CreateWith(CreateOptions{
		Name:              "parent",
		ProjectID:         sql.NullInt64{Int64: pid, Valid: true},
		Scopes:            []string{ScopeRead, ScopeWrite, ScopeIngest, ScopeCreateTokens},
		PluginPermissions: []string{"releases", "alerts"},
		ExpiresAt:         expires,
	})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}
	return k
}

func TestChildNarrowing(t *testing.T) {
	s, pid := setup(t)
	parent := parentKey(t, s, pid, "")

	child, err := s.CreateWith(CreateOptions{
		Name:              "child",
		ProjectID:         sql.NullInt64{Int64: pid, Valid: true},
		Scopes:            []string{ScopeRead, ScopeCreateTokens},
		PluginPermissions: []string{"releases"},
		Parent:            &parent,
	})
	if err != nil {
		t.Fatalf("create child: %v", err)
	}
	got, err := s.Validate(child.Secret)
	if err != nil {
		t.Fatalf("validate child: %v", err)
	}
	if !got.CreatedBy.Valid || got.CreatedBy.Int64 != parent.ID {
		t.Fatalf("created_by = %+v, want %d", got.CreatedBy, parent.ID)
	}
	if !isSubset(got.PluginPermissions, parent.PluginPermissions) {
		t.Fatalf("permissions widened: %v", got.PluginPermissions)
	}

	project := sql.NullInt64{Int64: pid, Valid: true}
	bad := []struct {
		name string
		opts CreateOptions
	}{
		{"wider scopes", CreateOptions{Name: "x", ProjectID: project, Scopes: []string{ScopeWrite, "admin"}, Parent: &parent}},
		{"scope outside parent", CreateOptions{Name: "x", ProjectID: project, Scopes: []string{"admin"}, Parent: &parent}},
		{"wider permissions", CreateOptions{Name: "x", ProjectID: project, Scopes: []string{ScopeRead}, PluginPermissions: []string{"releases", "plugins"}, Parent: &parent}},
		{"cross project", CreateOptions{Name: "x", ProjectID: sql.NullInt64{Int64: pid + 99, Valid: true}, Scopes: []string{ScopeRead}, Parent: &parent}},
		{"unbound child", CreateOptions{Name: "x", Scopes: []string{ScopeRead}, Parent: &parent}},
	}
	for _, tc := range bad {
		if _, err := s.CreateWith(tc.opts); err == nil {
			t.Errorf("%s: want error", tc.name)
		}
	}

	// A parent without the creation scope cannot mint at all.
	plain, err := s.Create("plain", sql.NullInt64{}, []string{ScopeRead}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateWith(CreateOptions{Name: "x", Parent: &plain}); err == nil {
		t.Error("parent without tokens:create must be refused")
	}
}

func TestChildExpiryCeiling(t *testing.T) {
	s, pid := setup(t)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	later := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	parent := parentKey(t, s, pid, future)

	project := sql.NullInt64{Int64: pid, Valid: true}
	if _, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: project, Scopes: []string{ScopeRead}, ExpiresAt: later, Parent: &parent}); err == nil {
		t.Error("child expiry past parent must be refused")
	}
	if _, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: project, Scopes: []string{ScopeRead}, Parent: &parent}); err == nil {
		t.Error("never-expiring child of finite parent must be refused")
	}
	if _, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: project, Scopes: []string{ScopeRead}, ExpiresAt: future, Parent: &parent}); err != nil {
		t.Fatalf("equal expiry must be allowed: %v", err)
	}
}

func TestCascadeRevokeAndLineageInList(t *testing.T) {
	s, pid := setup(t)
	parent := parentKey(t, s, pid, "")
	project := sql.NullInt64{Int64: pid, Valid: true}
	child, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: project, Scopes: []string{ScopeRead, ScopeCreateTokens}, Parent: &parent})
	if err != nil {
		t.Fatal(err)
	}
	grand, err := s.CreateWith(CreateOptions{Name: "grand", ProjectID: project, Scopes: []string{ScopeRead}, Parent: &child})
	if err != nil {
		t.Fatal(err)
	}

	list, err := s.List()
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %d, %v", len(list), err)
	}
	for _, k := range list {
		if k.ID == parent.ID && k.CreatedBy.Valid {
			t.Fatal("root key must have no creator")
		}
		if k.ID == child.ID && (!k.CreatedBy.Valid || k.CreatedBy.Int64 != parent.ID || k.CreatedByName != "parent" || k.CreatedByPrefix != parent.Prefix) {
			t.Fatalf("child creator not shown: %+v", k)
		}
		if k.ID == grand.ID && (!k.CreatedBy.Valid || k.CreatedBy.Int64 != child.ID) {
			t.Fatalf("grandchild creator not shown: %+v", k)
		}
	}

	if err := s.Revoke(parent.ID); err != nil {
		t.Fatal(err)
	}
	for _, k := range []Key{parent, child, grand} {
		if _, err := s.Validate(k.Secret); err == nil {
			t.Errorf("key %d survived parent revoke", k.ID)
		}
	}
	list, err = s.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range list {
		if !k.Revoked {
			t.Errorf("key %d not marked revoked", k.ID)
		}
	}
}

func TestChildInvalidWhenParentCascadeWasBypassed(t *testing.T) {
	s, pid := setup(t)
	parent := parentKey(t, s, pid, "")
	child, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: sql.NullInt64{Int64: pid, Valid: true}, Scopes: []string{ScopeRead}, Parent: &parent})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(parent.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy row that escaped the cascade: the parent stays
	// revoked while the child is still marked live.
	if _, err := s.db.Exec(`UPDATE api_keys SET revoked = 0 WHERE id = ?`, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Validate(child.Secret); err == nil {
		t.Error("child of a revoked parent must not validate")
	}
}

func TestRotatePreservesLineageAndPermissions(t *testing.T) {
	s, pid := setup(t)
	parent := parentKey(t, s, pid, "")
	child, err := s.CreateWith(CreateOptions{
		Name: "child", ProjectID: sql.NullInt64{Int64: pid, Valid: true},
		Scopes: []string{ScopeRead}, PluginPermissions: []string{"releases"}, Parent: &parent,
	})
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.Rotate(child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !next.CreatedBy.Valid || next.CreatedBy.Int64 != parent.ID {
		t.Fatalf("rotation lost creator: %+v", next.CreatedBy)
	}
	if len(next.PluginPermissions) != 1 || next.PluginPermissions[0] != "releases" {
		t.Fatalf("rotation lost permissions: %v", next.PluginPermissions)
	}
	if _, err := s.Validate(next.Secret); err != nil {
		t.Fatalf("rotated child must validate: %v", err)
	}
	if _, err := s.Validate(child.Secret); err == nil {
		t.Error("old secret must die on rotation")
	}
	if _, err := s.Validate(parent.Secret); err != nil {
		t.Fatalf("rotating a child must not revoke its parent: %v", err)
	}
}

func TestDeleteCascadesToChildren(t *testing.T) {
	s, pid := setup(t)
	parent := parentKey(t, s, pid, "")
	child, err := s.CreateWith(CreateOptions{Name: "child", ProjectID: sql.NullInt64{Int64: pid, Valid: true}, Scopes: []string{ScopeRead}, Parent: &parent})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(parent.ID); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("delete left %d rows", len(list))
	}
	if _, err := s.Validate(child.Secret); err == nil {
		t.Error("deleted parent's child must not validate")
	}
}
