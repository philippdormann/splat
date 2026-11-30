package config

import (
	"slices"
	"testing"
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

func TestLoadRequiresSessionSecret(t *testing.T) {
	t.Setenv("SPLAT_SESSION_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("missing secret must fail")
	}
}
