package projects

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"

	"github.com/philippdormann/splat/internal/database"
)

func TestNormalizeLogo(t *testing.T) {
	png := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("fake png bytes"))
	tooBig := "data:image/png;base64," + base64.StdEncoding.EncodeToString(make([]byte, MaxLogoBytes+1))
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "empty clears", input: "  ", want: ""},
		{name: "https url", input: " https://example.com/logo.png ", want: "https://example.com/logo.png"},
		{name: "http url", input: "http://localhost:8080/logo.svg", want: "http://localhost:8080/logo.svg"},
		{name: "data uri", input: png, want: png},
		{name: "relative url", input: "/logo.png", wantErr: true},
		{name: "script url", input: "javascript:alert(1)", wantErr: true},
		{name: "url without host", input: "https:///logo.png", wantErr: true},
		{name: "html data uri", input: "data:text/html;base64,PHNjcmlwdD4=", wantErr: true},
		{name: "unsupported image type", input: "data:image/bmp;base64,Qk02", wantErr: true},
		{name: "non base64 data", input: "data:image/png;base64,not base64!", wantErr: true},
		{name: "missing comma", input: "data:image/png;base64", wantErr: true},
		{name: "too large", input: tooBig, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeLogo(tc.input)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidLogo) {
					t.Fatalf("NormalizeLogo(%q) error = %v, want ErrInvalidLogo", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeLogo(%q): %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeLogo(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestSetLogoRoundTrip(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logo.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	store := NewStore(db)
	p, err := store.Create("Logo", "logo", "production", "", 90)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	logo := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte("<svg xmlns='http://www.w3.org/2000/svg'></svg>"))
	if err := store.SetLogo(p.ID, logo); err != nil {
		t.Fatalf("set logo: %v", err)
	}

	for name, get := range map[string]func() (*Project, error){
		"Get":            func() (*Project, error) { return store.Get(p.ID) },
		"GetBySlug":      func() (*Project, error) { return store.GetBySlug(p.Slug) },
		"GetByPublicKey": func() (*Project, error) { return store.GetByPublicKey(p.PublicKey) },
	} {
		got, err := get()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Logo != logo {
			t.Fatalf("%s logo = %q, want %q", name, got.Logo, logo)
		}
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].Logo != logo {
		t.Fatalf("list = %v, %v, want one project with logo", list, err)
	}

	if err := store.SetLogo(p.ID, ""); err != nil {
		t.Fatalf("clear logo: %v", err)
	}
	got, err := store.Get(p.ID)
	if err != nil || got.Logo != "" {
		t.Fatalf("logo after clear = %q, %v", got.Logo, err)
	}
}
