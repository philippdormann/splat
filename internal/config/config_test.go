package config

import (
	"os"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestLoadReadsSplatEnv(t *testing.T) {
	t.Setenv("SPLAT_ADDR", ":9999")
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Addr != ":9999" {
		t.Fatalf("Addr = %q", c.Addr)
	}
	if c.DatabasePath != "data/splat.db" {
		t.Fatalf("DatabasePath = %q", c.DatabasePath)
	}
	if c.AutoResolveSweep != 5*time.Minute {
		t.Fatalf("AutoResolveSweep = %v, want 5m", c.AutoResolveSweep)
	}
}

func TestWebAuthnRP(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_PUBLIC_URL", "https://errors.example.com")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	rpID, origins, err := c.WebAuthnRP()
	if err != nil {
		t.Fatal(err)
	}
	if rpID != "errors.example.com" || !reflect.DeepEqual(origins, []string{"https://errors.example.com"}) {
		t.Fatalf("derived rp = %q, origins = %v", rpID, origins)
	}

	t.Setenv("SPLAT_PUBLIC_URL", "http://localhost:8080")
	c, _ = Load()
	rpID, origins, err = c.WebAuthnRP()
	if err != nil {
		t.Fatal(err)
	}
	if rpID != "localhost" || !reflect.DeepEqual(origins, []string{"http://localhost:8080"}) {
		t.Fatalf("local rp = %q, origins = %v", rpID, origins)
	}

	t.Setenv("SPLAT_WEBAUTHN_RPID", "splat.example.com")
	t.Setenv("SPLAT_WEBAUTHN_ORIGINS", "https://splat.example.com, https://alt.example.com")
	c, _ = Load()
	rpID, origins, err = c.WebAuthnRP()
	if err != nil {
		t.Fatal(err)
	}
	if rpID != "splat.example.com" || !slices.Equal(origins, []string{"https://splat.example.com", "https://alt.example.com"}) {
		t.Fatalf("overridden rp = %q, origins = %v", rpID, origins)
	}

	t.Setenv("SPLAT_PUBLIC_URL", "not-a-url")
	c, _ = Load()
	if _, _, err := c.WebAuthnRP(); err == nil {
		t.Fatal("expected an error for a non-absolute public URL")
	}
}

func TestLoadReadsBootstrapFile(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_BOOTSTRAP_FILE", "/run/secrets/splat-bootstrap.json")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.BootstrapFile != "/run/secrets/splat-bootstrap.json" {
		t.Fatalf("BootstrapFile = %q, want /run/secrets/splat-bootstrap.json", c.BootstrapFile)
	}

	t.Setenv("SPLAT_BOOTSTRAP_FILE", "")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.BootstrapFile != "" {
		t.Fatalf("BootstrapFile = %q, want empty when unset", c.BootstrapFile)
	}
}

func TestLoadReadsSelfDSN(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_SELF_DSN", " https://key@errors.example.com/1 ")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.SelfDSN != "https://key@errors.example.com/1" {
		t.Fatalf("SelfDSN = %q", c.SelfDSN)
	}
}

func TestLoadNPlusOneDefaultsAndOverrides(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_N_PLUS_ONE_ENABLED", "")
	t.Setenv("SPLAT_N_PLUS_ONE_MIN_QUERIES", "")
	t.Setenv("SPLAT_N_PLUS_ONE_MAX_SPANS", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.NPlusOneEnabled || c.NPlusOneMinQueries != 3 || c.NPlusOneMaxSpans != 500 {
		t.Fatalf("defaults = %v/%d/%d, want true/3/500", c.NPlusOneEnabled, c.NPlusOneMinQueries, c.NPlusOneMaxSpans)
	}

	t.Setenv("SPLAT_N_PLUS_ONE_ENABLED", "false")
	t.Setenv("SPLAT_N_PLUS_ONE_MIN_QUERIES", "7")
	t.Setenv("SPLAT_N_PLUS_ONE_MAX_SPANS", "42")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if c.NPlusOneEnabled || c.NPlusOneMinQueries != 7 || c.NPlusOneMaxSpans != 42 {
		t.Fatalf("overrides = %v/%d/%d", c.NPlusOneEnabled, c.NPlusOneMinQueries, c.NPlusOneMaxSpans)
	}

	// A non-positive or malformed threshold falls back instead of silently
	// turning detection into an always-on flood.
	t.Setenv("SPLAT_N_PLUS_ONE_MIN_QUERIES", "0")
	t.Setenv("SPLAT_N_PLUS_ONE_MAX_SPANS", "nope")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load invalid: %v", err)
	}
	if c.NPlusOneMinQueries != 3 || c.NPlusOneMaxSpans != 500 {
		t.Fatalf("fallbacks = %d/%d", c.NPlusOneMinQueries, c.NPlusOneMaxSpans)
	}
}

func TestLoadReadsOIDCAdditionalTrustedAudiences(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_ADDITIONAL_TRUSTED_AUDIENCES", " aud-one, aud-two ,, ")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"aud-one", "aud-two"}
	if !slices.Equal(c.OIDCAdditionalTrustedAudiences, want) {
		t.Fatalf("audiences = %v, want %v", c.OIDCAdditionalTrustedAudiences, want)
	}
}

func TestLoadOIDCAdditionalTrustedAudiencesAlias(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_ADDITIONAL_TRUSTED_AUDIENCES", "")
	t.Setenv("OIDC_ADDITIONAL_TRUSTED_AUDIENCES", "alias-aud")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"alias-aud"}
	if !slices.Equal(c.OIDCAdditionalTrustedAudiences, want) {
		t.Fatalf("audiences = %v, want %v", c.OIDCAdditionalTrustedAudiences, want)
	}
}

func TestLoadOIDCTrustProviderMFA(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_TRUST_PROVIDER_MFA", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.OIDCTrustProviderMFA {
		t.Fatal("provider MFA trust must default to false")
	}
	t.Setenv("SPLAT_OIDC_TRUST_PROVIDER_MFA", "true")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.OIDCTrustProviderMFA {
		t.Fatal("SPLAT_OIDC_TRUST_PROVIDER_MFA=true ignored")
	}
}

func TestLoadTrustedProxies(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_TRUSTED_PROXIES", "10.0.0.0/8, 192.0.2.1, fd00::/8")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.TrustedProxies) != 3 {
		t.Fatalf("TrustedProxies = %v, want 3 entries", c.TrustedProxies)
	}
	t.Setenv("SPLAT_TRUSTED_PROXIES", "10.0.0.0/8, bogus")
	if _, err := Load(); err == nil {
		t.Fatal("malformed SPLAT_TRUSTED_PROXIES must fail fast")
	}
}

func TestLoadRequiresSessionSecret(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing secret must fail")
	}
}

func TestLoadOIDCAdminGroups(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_ADMIN_GROUPS", " splat-admins , ops ; on-call ,, ")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"splat-admins", "ops", "on-call"}
	if !reflect.DeepEqual(c.OIDCAdminGroups, want) {
		t.Fatalf("OIDCAdminGroups = %q, want %q", c.OIDCAdminGroups, want)
	}
	if c.OIDCGroupsClaim != "groups" {
		t.Fatalf("OIDCGroupsClaim = %q, want groups", c.OIDCGroupsClaim)
	}
}

func TestLoadOIDCAdminGroupsAliases(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("OIDC_ADMIN_GROUPS", "admins;ops")
	t.Setenv("OIDC_GROUPS_CLAIM", "realm_groups")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"admins", "ops"}; !reflect.DeepEqual(c.OIDCAdminGroups, want) {
		t.Fatalf("OIDCAdminGroups = %q, want %q", c.OIDCAdminGroups, want)
	}
	if c.OIDCGroupsClaim != "realm_groups" {
		t.Fatalf("OIDCGroupsClaim = %q", c.OIDCGroupsClaim)
	}
}

func TestLoadOIDCAdminGroupsUnset(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_ADMIN_GROUPS", "")
	t.Setenv("OIDC_ADMIN_GROUPS", "")
	t.Setenv("SPLAT_OIDC_GROUPS_CLAIM", "")
	t.Setenv("OIDC_GROUPS_CLAIM", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.OIDCAdminGroups) != 0 {
		t.Fatalf("OIDCAdminGroups = %q, want empty", c.OIDCAdminGroups)
	}
	if c.OIDCGroupsClaim != "groups" {
		t.Fatalf("OIDCGroupsClaim = %q, want groups", c.OIDCGroupsClaim)
	}
}

func TestLoadAllowPrivateForwarding(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_ALLOW_PRIVATE_FORWARDING", "")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.AllowPrivateForwarding {
		t.Fatal("private forwarding must be off by default")
	}
	t.Setenv("SPLAT_ALLOW_PRIVATE_FORWARDING", "1")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.AllowPrivateForwarding {
		t.Fatal("SPLAT_ALLOW_PRIVATE_FORWARDING=1 must enable the opt-in")
	}
}

func TestOIDCGroupProjectsAndAutoProvisionEnv(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "test-secret-0123456789abcdef01234567")
	t.Setenv("SPLAT_OIDC_GROUP_PROJECTS", "shop-team=storefront,api;platform=Viewer@storefront;bogus-entry;empty=")
	t.Setenv("SPLAT_OIDC_AUTO_PROVISION", "false")
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []GroupProjectMapping{
		{Group: "shop-team", Projects: []string{"storefront", "api"}},
		{Group: "platform", Projects: []string{"storefront"}},
	}
	if !reflect.DeepEqual(c.OIDCGroupProjects, want) {
		t.Fatalf("group projects = %+v, want %+v", c.OIDCGroupProjects, want)
	}
	if c.OIDCAutoProvision {
		t.Fatal("auto-provision must be off when set false")
	}
	// Unset: on.
	t.Setenv("SPLAT_OIDC_AUTO_PROVISION", "")
	os.Unsetenv("OIDC_AUTO_PROVISION")
	c, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.OIDCAutoProvision {
		t.Fatal("auto-provision must default on")
	}
}
