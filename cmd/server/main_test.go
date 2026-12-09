package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

const bootstrapTestPassword = "a-very-strong-unique-password-12345"

func bootstrapTestStores(t *testing.T) (*auth.Store, *projects.Store) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "splat.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return auth.NewStore(db, "test-session-secret-0123456789abcdef"), projects.NewStore(db)
}

func writeBootstrapFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bootstrap.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// The bootstrap admin email must land on the seeded account. This is the
// regression test for the old behavior, which parsed the email and then
// discarded it ("_ = cfg.Admin.Email"), so EmailOf/FindByEmail saw nothing.
func TestRunBootstrapSeedsAdminWithEmailAndProjects(t *testing.T) {
	authStore, projectStore := bootstrapTestStores(t)
	path := writeBootstrapFile(t, `{
		"admin": {"username": "admin", "password": "`+bootstrapTestPassword+`", "email": "Admin@Example.com"},
		"projects": [{"name": "App", "slug": "app", "platform": "python-django", "defaultEnvironment": "production", "retentionDays": 30, "logo": "https://example.com/logo.png"}]
	}`)

	if err := runBootstrap(discardLogger(), authStore, projectStore, path); err != nil {
		t.Fatalf("runBootstrap: %v", err)
	}

	id, err := authStore.Authenticate("admin", bootstrapTestPassword)
	if err != nil {
		t.Fatalf("authenticate seeded admin: %v", err)
	}
	if role := authStore.RoleOf(id); role != auth.RoleAdmin {
		t.Fatalf("seeded admin role = %q, want %q", role, auth.RoleAdmin)
	}
	if got := authStore.EmailOf(id); got != "admin@example.com" {
		t.Fatalf("seeded admin email = %q, want %q (bootstrap email was discarded?)", got, "admin@example.com")
	}
	byEmail, err := authStore.FindByEmail("admin@example.com")
	if err != nil {
		t.Fatalf("FindByEmail: %v", err)
	}
	if byEmail.ID != id {
		t.Fatalf("FindByEmail returned user %d, want %d", byEmail.ID, id)
	}

	p, err := projectStore.GetBySlug("app")
	if err != nil {
		t.Fatalf("GetBySlug: %v", err)
	}
	if p.Name != "App" || p.Platform != "python-django" || p.DefaultEnvironment != "production" || p.RetentionDays != 30 || p.Logo != "https://example.com/logo.png" {
		t.Fatalf("seeded project = %+v", p)
	}

	// Idempotent: a second run (every startup re-applies the file) must not
	// duplicate the admin or the project.
	if err := runBootstrap(discardLogger(), authStore, projectStore, path); err != nil {
		t.Fatalf("second runBootstrap: %v", err)
	}
	users, err := authStore.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 {
		t.Fatalf("users after second run = %d, want 1", len(users))
	}
	if got := authStore.EmailOf(id); got != "admin@example.com" {
		t.Fatalf("admin email after second run = %q, want admin@example.com", got)
	}
	again, err := projectStore.GetBySlug("app")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != p.ID {
		t.Fatalf("project duplicated on second run: %d != %d", again.ID, p.ID)
	}
}

// When the admin already exists (created from SPLAT_ADMIN_USERNAME/PASSWORD
// or a previous run), the bootstrap file's email is applied to the account
// with the same username; its password is left untouched.
func TestRunBootstrapAppliesEmailToExistingAdmin(t *testing.T) {
	authStore, projectStore := bootstrapTestStores(t)
	if err := authStore.EnsureAdmin("admin", bootstrapTestPassword); err != nil {
		t.Fatal(err)
	}
	id, err := authStore.Authenticate("admin", bootstrapTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if got := authStore.EmailOf(id); got != "" {
		t.Fatalf("precondition: email = %q, want empty", got)
	}

	path := writeBootstrapFile(t, `{
		"admin": {"username": "admin", "password": "another-strong-bootstrap-password-99", "email": "ops@example.com"}
	}`)
	if err := runBootstrap(discardLogger(), authStore, projectStore, path); err != nil {
		t.Fatalf("runBootstrap: %v", err)
	}
	if got := authStore.EmailOf(id); got != "ops@example.com" {
		t.Fatalf("existing admin email = %q, want ops@example.com", got)
	}
	// The file's password must not replace the existing account's password.
	if _, err := authStore.Authenticate("admin", bootstrapTestPassword); err != nil {
		t.Fatalf("existing password no longer works: %v", err)
	}
	if _, err := authStore.Authenticate("admin", "another-strong-bootstrap-password-99"); err == nil {
		t.Fatal("bootstrap password replaced the existing admin password")
	}
}

// A partial admin section (e.g. only an email) is a configuration error,
// not something to silently skip.
func TestRunBootstrapRejectsPartialAdmin(t *testing.T) {
	authStore, projectStore := bootstrapTestStores(t)
	path := writeBootstrapFile(t, `{"admin": {"email": "admin@example.com"}}`)
	if err := runBootstrap(discardLogger(), authStore, projectStore, path); err == nil {
		t.Fatal("expected an error for an admin section without username/password")
	}
	users, err := authStore.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 0 {
		t.Fatalf("users = %d, want 0", len(users))
	}
}
