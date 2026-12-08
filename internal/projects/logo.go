package projects

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// A logo is stored in one TEXT column as either an http(s) URL or an inline
// data:image/...;base64 URI. Inlining is what makes uploads work on a
// single-binary SQLite install and on Postgres without a runtime upload
// directory; the data URI carries its own MIME type in the only column the
// schema gives us.
const (
	MaxLogoBytes   = 512 << 10
	maxLogoTextLen = MaxLogoBytes*4/3 + 128
)

var logoMIMEs = map[string]bool{
	"image/png":     true,
	"image/jpeg":    true,
	"image/gif":     true,
	"image/webp":    true,
	"image/svg+xml": true,
}

var ErrInvalidLogo = errors.New("invalid logo")

// NormalizeLogo validates a logo value and returns its canonical stored form.
// An empty value clears the logo. Data URIs are re-encoded so the database
// always holds the same compact form regardless of what the client sent.
func NormalizeLogo(value string) (string, error) {
	logo := strings.TrimSpace(value)
	if logo == "" {
		return "", nil
	}
	if len(logo) > maxLogoTextLen {
		return "", fmt.Errorf("%w: logo must be at most %d KiB", ErrInvalidLogo, MaxLogoBytes>>10)
	}
	if strings.HasPrefix(logo, "http://") || strings.HasPrefix(logo, "https://") {
		u, err := url.Parse(logo)
		if err != nil || u.Host == "" || u.User != nil {
			return "", fmt.Errorf("%w: logo URL must be http(s) with a host", ErrInvalidLogo)
		}
		return logo, nil
	}
	if !strings.HasPrefix(logo, "data:image/") {
		return "", fmt.Errorf("%w: logo must be an http(s) URL or an image data URI", ErrInvalidLogo)
	}
	comma := strings.IndexByte(logo, ',')
	if comma < 0 {
		return "", fmt.Errorf("%w: malformed logo data URI", ErrInvalidLogo)
	}
	meta := logo[len("data:"):comma]
	if !strings.HasSuffix(meta, ";base64") {
		return "", fmt.Errorf("%w: logo data URI must be base64 encoded", ErrInvalidLogo)
	}
	mime := strings.TrimSuffix(meta, ";base64")
	if !logoMIMEs[mime] {
		return "", fmt.Errorf("%w: unsupported logo image type %q", ErrInvalidLogo, mime)
	}
	decoded, err := base64.StdEncoding.DecodeString(logo[comma+1:])
	if err != nil || len(decoded) == 0 {
		return "", fmt.Errorf("%w: malformed logo image data", ErrInvalidLogo)
	}
	if len(decoded) > MaxLogoBytes {
		return "", fmt.Errorf("%w: logo image must be at most %d KiB", ErrInvalidLogo, MaxLogoBytes>>10)
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(decoded), nil
}
