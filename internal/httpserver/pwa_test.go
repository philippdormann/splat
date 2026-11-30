package httpserver

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/philippdormann/splat/web"
)

func TestServiceWorkerHeadersAndReleaseKey(t *testing.T) {
	dist := fstest.MapFS{
		"sw.js": &fstest.MapFile{Data: []byte("const RELEASE = " + releasePlaceholder + ";")},
	}
	rec := httptest.NewRecorder()
	writeServiceWorker(rec, httptest.NewRequest("GET", "/sw.js", nil), dist, `v"1.2`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/javascript; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Service-Worker-Allowed"); got != "/" {
		t.Fatalf("Service-Worker-Allowed = %q, want /", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if want := `const RELEASE = "v\"1.2";`; rec.Body.String() != want {
		t.Fatalf("body = %q, want %q", rec.Body.String(), want)
	}
	if strings.Contains(rec.Body.String(), releasePlaceholder) {
		t.Fatal("release placeholder was not replaced")
	}
}

func TestServiceWorkerMissingIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	writeServiceWorker(rec, httptest.NewRequest("GET", "/sw.js", nil), fstest.MapFS{}, "v1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestPWAFilesHaveNoCacheHeaders(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
	}{
		{"manifest.webmanifest", "application/manifest+json"},
		{"offline.html", "text/html; charset=utf-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dist := fstest.MapFS{tc.name: &fstest.MapFile{Data: []byte("pwa file")}}
			rec := httptest.NewRecorder()
			servePWAFile(rec, httptest.NewRequest("GET", "/"+tc.name, nil), dist, tc.name, tc.contentType)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.contentType {
				t.Fatalf("Content-Type = %q, want %q", got, tc.contentType)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
				t.Fatalf("Cache-Control = %q", got)
			}
			if rec.Body.String() != "pwa file" {
				t.Fatalf("body = %q", rec.Body.String())
			}
		})
	}
}

func TestImmutableAssetsHeader(t *testing.T) {
	handler := immutableAssets(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/assets/index-AbCd1234.js", nil))
	if got := rec.Header().Get("Cache-Control"); got != assetsCacheControl {
		t.Fatalf("Cache-Control = %q, want %q", got, assetsCacheControl)
	}
}

func TestPWARoutesAreRegistered(t *testing.T) {
	s := testHealthServer(t)
	for _, path := range []string{"/manifest.webmanifest", "/offline.html", "/sw.js", "/icon-192.png", "/icon-512.png", "/assets/", "/"} {
		_, pattern := s.mux.Handler(httptest.NewRequest("GET", path, nil))
		if pattern == "" {
			t.Fatalf("GET %s: no route registered", path)
		}
	}
}

func TestEmbeddedPWAFilesAreServed(t *testing.T) {
	dist := web.Sub()
	if _, err := fs.Stat(dist, "sw.js"); err != nil {
		t.Skip("frontend has not been built into web/dist")
	}
	s := testHealthServer(t)
	s.Version = "v9.9.9"

	rec := httptest.NewRecorder()
	s.serveServiceWorker(rec, httptest.NewRequest("GET", "/sw.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("sw.js status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `const RELEASE = "v9.9.9";`) {
		t.Fatalf("sw.js did not get the stamped release: %q", rec.Body.String())
	}
	if rec.Header().Get("Service-Worker-Allowed") != "/" {
		t.Fatal("sw.js missing root scope header")
	}

	for _, path := range []string{"/manifest.webmanifest", "/offline.html"} {
		rec = httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s Cache-Control = %q", path, rec.Header().Get("Cache-Control"))
		}
	}
	for _, path := range []string{"/icon-192.png", "/icon-512.png"} {
		rec = httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "image/png" {
			t.Fatalf("%s Content-Type = %q", path, got)
		}
	}
}

func TestWorkerSourceOnlyCachesFingerprintedAssets(t *testing.T) {
	// Keep the committed worker honest: its caching rules are what keep
	// signed-in responses off the device, not just the Go headers above.
	data, err := os.ReadFile("../../frontend/public/sw.js")
	if err != nil {
		t.Fatalf("read sw.js: %v", err)
	}
	src := string(data)
	for _, want := range []string{
		"const RELEASE = " + releasePlaceholder + ";",
		`(api|auth)`,
		`request.mode === "navigate"`,
		`OFFLINE_URL`,
		`startsWith("/assets/")`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("sw.js missing %q", want)
		}
	}
}
