package mcp

import (
	"path/filepath"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/database"
)

func testStore(t *testing.T) (*Store, int64) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "mcp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	users := auth.NewStore(db, "test-session-secret-32-bytes-minimum!!")
	user, err := users.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(db), user.ID
}

func TestInstanceSwitchDefaultsOff(t *testing.T) {
	s, _ := testStore(t)
	if s.Enabled() {
		t.Fatal("mcp must be disabled by default")
	}
	if err := s.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !s.Enabled() {
		t.Fatal("mcp not enabled after SetEnabled(true)")
	}
	if err := s.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s.Enabled() {
		t.Fatal("mcp still enabled after SetEnabled(false)")
	}
}

func TestConnectionRoundTrip(t *testing.T) {
	s, userID := testStore(t)
	created, err := s.Create(userID, "Claude Desktop", []string{"read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if created.Token == "" || created.ID == 0 || created.Prefix == "" {
		t.Fatalf("incomplete connection: %+v", created)
	}

	validated, err := s.Validate(created.Token)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if validated.UserID != userID || validated.Name != "Claude Desktop" || len(validated.Scopes) != 1 || validated.Scopes[0] != ScopeRead {
		t.Fatalf("validated = %+v", validated)
	}
	if validated.Token != "" {
		t.Fatal("Validate must not return the secret")
	}
	if _, err := s.Validate("mcp_wrong"); err == nil {
		t.Fatal("wrong token accepted")
	}

	list, err := s.List(userID)
	if err != nil || len(list) != 1 || list[0].Token != "" {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	if err := s.Delete(created.ID, userID+1); err == nil {
		t.Fatal("another user could disconnect the assistant")
	}
	if err := s.Delete(created.ID, userID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := s.Validate(created.Token); err == nil {
		t.Fatal("deleted token still valid")
	}
}

func TestDeleteAllForUserRevokesEveryConnection(t *testing.T) {
	s, userID := testStore(t)
	a, err := s.Create(userID, "A", []string{"read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Create(userID, "B", []string{"write"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAllForUser(userID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Connection{a, b} {
		if _, err := s.Validate(c.Token); err == nil {
			t.Fatalf("connection %d still valid after DeleteAllForUser", c.ID)
		}
	}
}

func TestConnectionProjectScopes(t *testing.T) {
	s, userID := testStore(t)
	created, err := s.Create(userID, "Scoped", []string{"read"}, []int64{7, 8}, []ProjectScope{
		{ProjectID: 7, Scopes: []string{"read"}},
		{ProjectID: 8, Scopes: []string{"read", "write"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created.ProjectIDs) != 2 || len(created.ProjectScopes) != 2 {
		t.Fatalf("created = %+v", created)
	}

	validated, err := s.Validate(created.Token)
	if err != nil {
		t.Fatal(err)
	}
	if len(validated.ProjectScopes) != 2 || validated.ProjectScopes[1].ProjectID != 8 ||
		len(validated.ProjectScopes[1].Scopes) != 2 {
		t.Fatalf("validated project scopes = %+v", validated.ProjectScopes)
	}

	updated, err := s.Update(created.ID, userID, "Renamed", []string{"write"}, []int64{9}, []ProjectScope{
		{ProjectID: 9, Scopes: []string{"read"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Renamed" || len(updated.Scopes) != 1 || updated.Scopes[0] != ScopeWrite ||
		len(updated.ProjectIDs) != 1 || updated.ProjectIDs[0] != 9 ||
		len(updated.ProjectScopes) != 1 || updated.ProjectScopes[0].Scopes[0] != ScopeRead {
		t.Fatalf("updated = %+v", updated)
	}
	// The token is untouched by an update, so the assistant keeps working.
	revalidated, err := s.Validate(created.Token)
	if err != nil || revalidated.Name != "Renamed" {
		t.Fatalf("revalidated = %+v, err = %v", revalidated, err)
	}
	if _, err := s.Update(created.ID, userID+1, "Hijack", nil, nil, nil); err == nil {
		t.Fatal("another user could edit the assistant")
	}
}

func TestInvalidInput(t *testing.T) {
	s, userID := testStore(t)
	if _, err := s.Create(userID, "", nil, nil, nil); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := s.Create(userID, "assistant", []string{"admin"}, nil, nil); err == nil {
		t.Fatal("unknown scope accepted")
	}
	if _, err := s.Create(userID, "assistant", nil, nil, []ProjectScope{{ProjectID: 1, Scopes: []string{"admin"}}}); err == nil {
		t.Fatal("unknown project scope accepted")
	}
	if _, err := s.Create(userID, "assistant", nil, nil, []ProjectScope{{ProjectID: 0, Scopes: []string{"read"}}}); err == nil {
		t.Fatal("project scope without project id accepted")
	}
	if _, err := s.Create(userID, "assistant", nil, nil, []ProjectScope{{ProjectID: 1}}); err == nil {
		t.Fatal("empty project scope accepted")
	}
	defaulted, err := s.Create(userID, "assistant", nil, nil, nil)
	if err != nil || len(defaulted.Scopes) != 1 || defaulted.Scopes[0] != ScopeRead {
		t.Fatalf("default scopes = %v, err = %v", defaulted.Scopes, err)
	}
}
