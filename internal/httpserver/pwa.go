package httpserver

import (
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/philippdormann/splat/web"
)

// The built service worker carries this bare token; the Go server replaces
// it with the quoted build version so the asset cache is keyed to a release.
const releasePlaceholder = "__SPLAT_RELEASE__"

// Fingerprinted Vite assets are immutable; let the browser cache them as
// aggressively as the service worker does.
const assetsCacheControl = "public, max-age=31536000, immutable"

func (s *Server) serveManifest(w http.ResponseWriter, r *http.Request) {
	servePWAFile(w, r, web.Sub(), "manifest.webmanifest", "application/manifest+json")
}

func (s *Server) serveOffline(w http.ResponseWriter, r *http.Request) {
	servePWAFile(w, r, web.Sub(), "offline.html", "text/html; charset=utf-8")
}

func (s *Server) serveServiceWorker(w http.ResponseWriter, r *http.Request) {
	writeServiceWorker(w, r, web.Sub(), s.Version)
}

// The manifest's install icons are copied from frontend/public into dist;
// they are the only top-level images besides the favicons.
func (s *Server) serveIcon(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	data, err := fs.ReadFile(web.Sub(), name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// servePWAFile serves a small PWA file from the embedded build. These files
// must be revalidated on every visit: the worker and manifest change with a
// release, and the offline fallback should not go stale in the HTTP cache.
func servePWAFile(w http.ResponseWriter, r *http.Request, dist fs.FS, name, contentType string) {
	data, err := fs.ReadFile(dist, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func writeServiceWorker(w http.ResponseWriter, r *http.Request, dist fs.FS, version string) {
	script, err := renderServiceWorker(dist, version)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	// The worker is served from the root, so its default scope is already
	// "/". State it explicitly as well, so a future move cannot silently
	// narrow the scope and leave parts of the app uncontrolled.
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(script)
}

func renderServiceWorker(dist fs.FS, version string) ([]byte, error) {
	data, err := fs.ReadFile(dist, "sw.js")
	if err != nil {
		return nil, err
	}
	// strconv.Quote keeps a stamped version with quotes/backslashes from
	// breaking out of the JS string literal.
	return []byte(strings.ReplaceAll(string(data), releasePlaceholder, strconv.Quote(version))), nil
}

func immutableAssets(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", assetsCacheControl)
		next.ServeHTTP(w, r)
	})
}
