package httpserver

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// assetsHandler serves fingerprinted frontend files from an fs.FS. The Vite
// build emits .br/.gz siblings at the highest compression levels, so a
// negotiated request is answered with those bytes verbatim: no compression
// happens at request time.
type assetsHandler struct {
	fsys  fs.FS
	files http.FileSystem
}

func newAssetsHandler(fsys fs.FS) http.Handler {
	// http.FS wraps files with Seek, which http.ServeContent needs to set
	// Content-Length and support range requests.
	return assetsHandler{fsys: fsys, files: http.FS(fsys)}
}

func (h assetsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The mux strips /assets/ before calling us, so r.URL.Path is "/app.js".
	name := strings.TrimPrefix(r.URL.Path, "/")
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}

	// Always advertise the negotiation dimension, including on identity
	// replies, so caches key responses on Accept-Encoding.
	w.Header().Set("Vary", "Accept-Encoding")

	enc := preferredEncoding(r.Header.Get("Accept-Encoding"))
	variant := name
	if enc != "" {
		candidate := name + "." + assetSuffix(enc)
		if info, err := fs.Stat(h.fsys, candidate); err == nil && !info.IsDir() {
			variant = candidate
		} else {
			enc = ""
		}
	}

	file, err := h.files.Open(variant)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	// Type comes from the original name, never from the .br/.gz extension.
	contentType := mime.TypeByExtension(path.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	if enc != "" {
		w.Header().Set("Content-Encoding", enc)
	}
	// ServeContent skips Content-Length when Content-Encoding is set (to avoid
	// breaking on-the-fly gzip wrappers). Here the encoded size is known, so
	// set it explicitly; ServeContent still overrides it for range responses.
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))

	// ServeContent handles conditional/range requests and writes the bytes.
	http.ServeContent(w, r, name, info.ModTime(), file)
}

// assetSuffix maps a Content-Encoding to the extension emitted by the build
// step (Brotli uses .br, gzip uses .gz rather than .gzip).
func assetSuffix(enc string) string {
	if enc == "gzip" {
		return "gz"
	}
	return enc
}

// preferredEncoding returns the strongest precompressed encoding the client
// accepts, or "" when only the identity encoding is acceptable. q=0 excludes
// an encoding; brotli wins ties because it compresses better.
func preferredEncoding(header string) string {
	br := acceptQuality(header, "br")
	gzip := acceptQuality(header, "gzip")
	if br <= 0 && gzip <= 0 {
		return ""
	}
	if br >= gzip {
		return "br"
	}
	return "gzip"
}

// acceptQuality reads a token's q-value from an Accept-Encoding header,
// falling back to the wildcard entry when the token is not named explicitly.
func acceptQuality(header, token string) float64 {
	var quality, wildcard float64
	explicit := false
	for _, part := range strings.Split(header, ",") {
		fields := strings.Split(part, ";")
		value := 1.0
		for _, field := range fields[1:] {
			field = strings.TrimSpace(strings.ToLower(field))
			if strings.HasPrefix(field, "q=") {
				if q, err := strconv.ParseFloat(field[2:], 64); err == nil {
					value = q
				}
			}
		}
		switch strings.TrimSpace(strings.ToLower(fields[0])) {
		case token:
			quality, explicit = value, true
		case "*":
			wildcard = value
		}
	}
	if explicit {
		return quality
	}
	return wildcard
}
