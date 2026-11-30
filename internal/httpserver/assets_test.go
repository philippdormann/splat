package httpserver

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const assetBody = "hello precompressed assets\n"

// brotliFixture is the brotli quality-11 encoding of assetBody produced by
// the Vite build step with node's zlib.brotliCompressSync. Go's stdlib has no
// brotli codec, so the fixed bytes stand in for the build artifact; the
// frontend's compression round-trip is checked by `bun run test`.
var brotliFixture = []byte{
	0x0b, 0x0d, 0x80, 0x68, 0x65, 0x6c, 0x6c, 0x6f, 0x20, 0x70, 0x72, 0x65,
	0x63, 0x6f, 0x6d, 0x70, 0x72, 0x65, 0x73, 0x73, 0x65, 0x64, 0x20, 0x61,
	0x73, 0x73, 0x65, 0x74, 0x73, 0x0a, 0x03,
}

func gzipFixture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(assetBody)); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func testAssets(t *testing.T) http.Handler {
	t.Helper()
	fsys := fstest.MapFS{
		"app.js":    {Data: []byte(assetBody)},
		"app.js.br": {Data: brotliFixture},
		"app.js.gz": {Data: gzipFixture(t)},
		"plain.js":  {Data: []byte(assetBody)}, // no precompressed siblings
	}
	return newAssetsHandler(fsys)
}

func requestAsset(t *testing.T, h http.Handler, path string, acceptEncoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertCommonHeaders(t *testing.T, rec *httptest.ResponseRecorder, encoding string, wantLen int) {
	t.Helper()
	if got := rec.Header().Get("Vary"); got != "Accept-Encoding" {
		t.Errorf("Vary = %q, want Accept-Encoding", got)
	}
	if got := rec.Header().Get("Content-Encoding"); got != encoding {
		t.Errorf("Content-Encoding = %q, want %q", got, encoding)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("Content-Type = %q, want a JavaScript type", ct)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(wantLen) {
		t.Errorf("Content-Length = %q, want %d", got, wantLen)
	}
}

func TestAssetsIdentityIsByteIdentical(t *testing.T) {
	rec := requestAsset(t, testAssets(t), "/app.js", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	assertCommonHeaders(t, rec, "", len(assetBody))
	if got := rec.Body.String(); got != assetBody {
		t.Fatalf("body = %q, want %q", got, assetBody)
	}
}

func TestAssetsBrotliIsByteIdentical(t *testing.T) {
	rec := requestAsset(t, testAssets(t), "/app.js", "br")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	assertCommonHeaders(t, rec, "br", len(brotliFixture))
	if !bytes.Equal(rec.Body.Bytes(), brotliFixture) {
		t.Fatalf("body is not the emitted .br bytes verbatim")
	}
}

func TestAssetsGzipDecompressesToOriginal(t *testing.T) {
	gz := gzipFixture(t)
	rec := requestAsset(t, testAssets(t), "/app.js", "gzip")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	assertCommonHeaders(t, rec, "gzip", len(gz))
	if !bytes.Equal(rec.Body.Bytes(), gz) {
		t.Fatalf("body is not the emitted .gz bytes verbatim")
	}
	zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gzip read: %v", err)
	}
	if string(plain) != assetBody {
		t.Fatalf("decompressed body = %q, want %q", plain, assetBody)
	}
}

func TestAssetsEncodingNegotiation(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{"gzip, br", "br"},
		{"br, gzip", "br"},
		{"gzip;q=1, br;q=0.5", "gzip"},
		{"br;q=0, gzip", "gzip"},
		{"*", "br"},
		{"*;q=0", ""},
		{"deflate", ""},
	}
	for _, tc := range cases {
		t.Run(tc.header, func(t *testing.T) {
			rec := requestAsset(t, testAssets(t), "/app.js", tc.header)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			wantLen := len(assetBody)
			switch tc.want {
			case "br":
				wantLen = len(brotliFixture)
			case "gzip":
				wantLen = len(gzipFixture(t))
			}
			assertCommonHeaders(t, rec, tc.want, wantLen)
			if tc.want == "br" && !bytes.Equal(rec.Body.Bytes(), brotliFixture) {
				t.Fatalf("body is not the .br variant")
			}
			if tc.want == "gzip" && !bytes.Equal(rec.Body.Bytes(), gzipFixture(t)) {
				t.Fatalf("body is not the .gz variant")
			}
			if tc.want == "" && rec.Body.String() != assetBody {
				t.Fatalf("body = %q, want identity", rec.Body.String())
			}
		})
	}
}

func TestAssetsFallsBackWithoutVariant(t *testing.T) {
	rec := requestAsset(t, testAssets(t), "/plain.js", "br, gzip")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	assertCommonHeaders(t, rec, "", len(assetBody))
	if got := rec.Body.String(); got != assetBody {
		t.Fatalf("body = %q, want %q", got, assetBody)
	}
}

func TestAssetsRejectsMissingAndInvalidPaths(t *testing.T) {
	h := testAssets(t)
	for _, path := range []string{"/missing.js", "/../secret.js", "/"} {
		rec := requestAsset(t, h, path, "br")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}
