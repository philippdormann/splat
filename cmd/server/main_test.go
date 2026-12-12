package main

import (
	"database/sql"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/apikeys"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/projects"
)

const bootstrapTestPassword = "a-very-strong-unique-password-12345"

func bootstrapTestStores(t *testing.T) (*auth.Store, *projects.Store, *apikeys.Store) {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "splat.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return auth.NewStore(db, "test-session-secret-0123456789abcdef"), projects.NewStore(db), apikeys.NewStore(db)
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
	authStore, projectStore, apiKeyStore := bootstrapTestStores(t)
	path := writeBootstrapFile(t, `{
		"admin": {"username": "admin", "password": "`+bootstrapTestPassword+`", "email": "Admin@Example.com"},
		"projects": [{"name": "App", "slug": "app", "platform": "python-django", "defaultEnvironment": "production", "retentionDays": 30, "logo": "https://example.com/logo.png"}]
	}`)

	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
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
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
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
	authStore, projectStore, apiKeyStore := bootstrapTestStores(t)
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
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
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
	authStore, projectStore, apiKeyStore := bootstrapTestStores(t)
	path := writeBootstrapFile(t, `{"admin": {"email": "admin@example.com"}}`)
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err == nil {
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

// Declared tokens are the file's source of truth: created from a secret
// file, rotated in place when the value changes, revoked when the entry
// disappears - while dashboard-created tokens are never touched.
func TestRunBootstrapTokensReconcile(t *testing.T) {
	authStore, projectStore, apiKeyStore := bootstrapTestStores(t)
	tokenPath := filepath.Join(t.TempDir(), "ci_token")
	secret1 := "ci-secret-one-0123456789"
	secret2 := "ci-secret-two-0123456789"
	if err := os.WriteFile(tokenPath, []byte(secret1+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(tokens string) string {
		return writeBootstrapFile(t, `{
			"admin": {"username": "admin", "password": "`+bootstrapTestPassword+`"},
			"projects": [{"name": "App", "slug": "app"}],
			"tokens": `+tokens+`
		}`)
	}
	declared := func(secretFile, scopes string) string {
		return `[{"name": "ci", "token_file": "` + secretFile + `", "scopes": [` + scopes + `], "projectSlug": "app"}]`
	}

	path := write(declared(tokenPath, `"read"`))
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
		t.Fatalf("runBootstrap: %v", err)
	}
	key, err := apiKeyStore.Validate(secret1)
	if err != nil {
		t.Fatalf("validate seeded token: %v", err)
	}
	app, err := projectStore.GetBySlug("app")
	if err != nil {
		t.Fatal(err)
	}
	if !key.ProjectID.Valid || key.ProjectID.Int64 != app.ID {
		t.Fatalf("token project = %+v, want bound to app", key.ProjectID)
	}
	if len(key.Scopes) != 1 || key.Scopes[0] != apikeys.ScopeRead {
		t.Fatalf("token scopes = %v, want [read]", key.Scopes)
	}
	firstID := key.ID

	// Idempotent re-run keeps the same key.
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
		t.Fatalf("second runBootstrap: %v", err)
	}
	if again, ok := apiKeyStore.FindByName("bootstrap:ci"); !ok || again.ID != firstID {
		t.Fatalf("token after second run = %+v ok=%v, want same id %d", again, ok, firstID)
	}

	// A dashboard-created token must survive every reconciliation.
	dash, err := apiKeyStore.Create("mine", sql.NullInt64{Int64: app.ID, Valid: true}, []string{apikeys.ScopeRead}, "")
	if err != nil {
		t.Fatalf("create dashboard token: %v", err)
	}

	// Rotation: new secret value and scopes apply in place.
	if err := os.WriteFile(tokenPath, []byte(secret2), 0o600); err != nil {
		t.Fatal(err)
	}
	path = write(declared(tokenPath, `"read","write"`))
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
		t.Fatalf("rotation runBootstrap: %v", err)
	}
	if _, err := apiKeyStore.Validate(secret1); err == nil {
		t.Fatal("rotated-away secret still validates")
	}
	key, err = apiKeyStore.Validate(secret2)
	if err != nil {
		t.Fatalf("validate rotated token: %v", err)
	}
	if key.ID != firstID {
		t.Fatalf("rotated token id = %d, want same %d", key.ID, firstID)
	}
	if len(key.Scopes) != 2 {
		t.Fatalf("rotated scopes = %v, want [read write]", key.Scopes)
	}

	// Removal revokes the declared token but not the dashboard one.
	path = write(`[]`)
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
		t.Fatalf("removal runBootstrap: %v", err)
	}
	if _, err := apiKeyStore.Validate(secret2); err == nil {
		t.Fatal("removed token still validates")
	}
	if _, err := apiKeyStore.Validate(dash.Secret); err != nil {
		t.Fatalf("dashboard token was touched by reconciliation: %v", err)
	}
}

// The admin password may come from a secret file; setting both forms is
// an error that must not echo either value.
func TestRunBootstrapAdminPasswordFile(t *testing.T) {
	authStore, projectStore, apiKeyStore := bootstrapTestStores(t)
	pwPath := filepath.Join(t.TempDir(), "admin_password")
	if err := os.WriteFile(pwPath, []byte(bootstrapTestPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeBootstrapFile(t, `{"admin": {"username": "admin", "password_file": "`+pwPath+`"}}`)
	if err := runBootstrap(discardLogger(), authStore, projectStore, apiKeyStore, path); err != nil {
		t.Fatalf("runBootstrap: %v", err)
	}
	if _, err := authStore.Authenticate("admin", bootstrapTestPassword); err != nil {
		t.Fatalf("authenticate with password_file admin: %v", err)
	}

	authStore2, projectStore2, apiKeyStore2 := bootstrapTestStores(t)
	both := writeBootstrapFile(t, `{"admin": {"username": "admin", "password": "`+bootstrapTestPassword+`", "password_file": "`+pwPath+`"}}`)
	err := runBootstrap(discardLogger(), authStore2, projectStore2, apiKeyStore2, both)
	if err == nil {
		t.Fatal("expected error when both password and password_file are set")
	}
	if strings.Contains(err.Error(), bootstrapTestPassword) {
		t.Fatalf("error echoes the secret: %v", err)
	}
}
