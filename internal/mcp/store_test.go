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
	created, err := s.Create(userID, "Claude Desktop", []string{"read"}, nil)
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

func TestInvalidInput(t *testing.T) {
	s, userID := testStore(t)
	if _, err := s.Create(userID, "", nil, nil); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := s.Create(userID, "assistant", []string{"admin"}, nil); err == nil {
		t.Fatal("unknown scope accepted")
	}
	defaulted, err := s.Create(userID, "assistant", nil, nil)
	if err != nil || len(defaulted.Scopes) != 1 || defaulted.Scopes[0] != ScopeRead {
		t.Fatalf("default scopes = %v, err = %v", defaulted.Scopes, err)
	}
}
