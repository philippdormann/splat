package savedviews

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

func testStore(t *testing.T) (*Store, *projects.Store, int64, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "views.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	a := auth.NewStore(db, "test-session-secret-for-2fa-tests")
	one, err := a.CreateUser("one", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	two, err := a.CreateUser("two", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db), projects.NewStore(db), one.ID, two.ID
}

func TestCreateListFilters(t *testing.T) {
	s, _, one, two := testStore(t)
	filters := map[string]string{"q": "timeout", "status": "unresolved", "sort": "event_count"}
	created, err := s.Create(one, ScopeIssues, 0, "Timeouts", filters, true)
	if err != nil {
		t.Fatal(err)
	}
	if created.Scope != ScopeIssues || created.Name != "Timeouts" || !created.Shared || created.Username != "one" {
		t.Fatalf("created view = %+v", created)
	}
	if len(created.Filters) != len(filters) || created.Filters["q"] != "timeout" {
		t.Fatalf("filters = %+v", created.Filters)
	}
	if _, err := s.Create(one, ScopeIssues, 0, "Mine", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(two, ScopeIssues, 0, "Theirs", nil, false); err != nil {
		t.Fatal(err)
	}

	// Each user sees their own views plus shared ones, personal first.
	for _, userID := range []int64{one, two} {
		views, err := s.List(userID, ScopeIssues, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(views) != 2 {
			t.Fatalf("user %d sees %d views, want 2", userID, len(views))
		}
		names := map[string]bool{}
		for _, v := range views {
			names[v.Name] = v.Shared
		}
		if len(names) != 2 || !names["Timeouts"] {
			t.Fatalf("user %d sees %+v, want own view + shared Timeouts", userID, names)
		}
		if views[0].UserID != userID || views[0].Shared {
			t.Fatalf("first view for user %d = %+v, want own personal view", userID, views[0])
		}
	}
}

func TestProjectScoping(t *testing.T) {
	s, projectsStore, one, two := testStore(t)
	p1, err := projectsStore.Create("One", "one", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := projectsStore.Create("Two", "two", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(one, ScopeLogs, p1.ID, "Errors", map[string]string{"level": "error"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(two, ScopeLogs, p2.ID, "Errors", nil, true); err != nil {
		t.Fatal(err)
	}
	v1, err := s.List(one, ScopeLogs, p1.ID)
	if err != nil || len(v1) != 1 || v1[0].ProjectID != p1.ID {
		t.Fatalf("project one views = %+v, err = %v", v1, err)
	}
	v2, err := s.List(one, ScopeLogs, p2.ID)
	if err != nil || len(v2) != 1 || v2[0].UserID != two {
		t.Fatalf("project two views = %+v, err = %v", v2, err)
	}
}

func TestUpdateDeleteOwnership(t *testing.T) {
	s, _, one, two := testStore(t)
	v, err := s.Create(one, ScopeIssues, 0, "Before", map[string]string{"q": "old"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(v.ID, two, "Stolen", nil, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign update err = %v, want ErrNotFound", err)
	}
	if err := s.Delete(v.ID, two); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign delete err = %v, want ErrNotFound", err)
	}
	updated, err := s.Update(v.ID, one, " After ", map[string]string{"q": "new"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "After" || updated.Filters["q"] != "new" || !updated.Shared {
		t.Fatalf("updated view = %+v", updated)
	}
	if err := s.Delete(v.ID, one); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(v.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted err = %v, want ErrNotFound", err)
	}
}

func TestValidation(t *testing.T) {
	s, _, one, _ := testStore(t)
	if _, err := s.Create(one, "other", 0, "Name", nil, false); !errors.Is(err, ErrInvalidScope) {
		t.Fatalf("invalid scope err = %v", err)
	}
	if _, err := s.Create(one, ScopeIssues, 0, "  ", nil, false); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("empty name err = %v", err)
	}
	if _, err := s.Create(one, ScopeIssues, 0, strings.Repeat("x", maxNameLen+1), nil, false); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("long name err = %v", err)
	}
	if _, err := s.Create(one, ScopeIssues, 0, "Huge", map[string]string{"q": strings.Repeat("x", maxFiltersLength)}, false); !errors.Is(err, ErrFiltersLarge) {
		t.Fatalf("large filters err = %v", err)
	}
	if _, err := s.Create(one, ScopeIssues, 0, "Dup", nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(one, ScopeIssues, 0, "Dup", nil, false); err == nil || !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Fatalf("duplicate name err = %v", err)
	}
}
