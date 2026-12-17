package httpserver

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The OpenAPI doc is hand-maintained; this pins the paths the router
// actually serves so the two can't drift apart silently.
func TestOpenAPICoversRoutes(t *testing.T) {
	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(openAPIDoc, &doc); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("openapi version = %q", doc.OpenAPI)
	}
	for _, tc := range []struct{ method, path string }{
		{"post", "/api/v1/login"},
		{"post", "/api/v1/login/2fa"},
		{"get", "/api/v1/passkeys/config"},
		{"get", "/api/v1/passkeys/status"},
		{"post", "/api/v1/passkeys/register/begin"},
		{"post", "/api/v1/passkeys/register/finish"},
		{"delete", "/api/v1/passkeys/{id}"},
		{"post", "/api/v1/passkeys/login/begin"},
		{"post", "/api/v1/passkeys/login/finish"},
		{"post", "/api/v1/passkeys/login/recovery"},
		{"post", "/api/v1/passkeys/passwordless/enable"},
		{"post", "/api/v1/passkeys/passwordless/disable"},
		{"post", "/api/v1/passkeys/recovery-codes/regenerate"},
		{"post", "/api/v1/users/{id}/passkeys/reset"},
		{"get", "/api/v1/2fa/status"},
		{"post", "/api/v1/2fa/setup/begin"},
		{"post", "/api/v1/2fa/setup/confirm"},
		{"post", "/api/v1/2fa/disable"},
		{"post", "/api/v1/2fa/recovery-codes/regenerate"},
		{"post", "/api/v1/users/{id}/2fa/reset"},
		{"get", "/api/v1/settings/security"},
		{"put", "/api/v1/settings/security"},
		{"get", "/api/v1/settings/quotas"},
		{"put", "/api/v1/settings/quotas"},
		{"get", "/api/v1/projects/{id}/quota"},
		{"put", "/api/v1/projects/{id}/quota"},
		{"get", "/api/v1/sso/config"},
		{"get", "/api/v1/sso/login"},
		{"get", "/api/v1/sso/callback"},
		{"get", "/api/v1/settings/sso"},
		{"put", "/api/v1/settings/sso"},
		{"get", "/api/v1/audit-log"},
		{"get", "/api/v1/me"},
		{"patch", "/api/v1/me"},
		{"get", "/api/v1/dashboard"},
		{"get", "/api/v1/saved-views"},
		{"post", "/api/v1/saved-views"},
		{"put", "/api/v1/saved-views/{id}"},
		{"delete", "/api/v1/saved-views/{id}"},
		{"get", "/api/v1/issues"},
		{"post", "/api/v1/issues/bulk"},
		{"post", "/api/v1/issues/merge"},
		{"get", "/api/v1/issues/{id}"},
		{"post", "/api/v1/issues/{id}/status"},
		{"get", "/api/v1/issues/{id}/notes"},
		{"post", "/api/v1/issues/{id}/notes"},
		{"delete", "/api/v1/issues/{id}/notes/{noteId}"},
		{"get", "/api/v1/projects"},
		{"post", "/api/v1/projects"},
		{"get", "/api/v1/projects/{id}"},
		{"patch", "/api/v1/projects/{id}"},
		{"delete", "/api/v1/projects/{id}"},
		{"post", "/api/v1/projects/{id}/rotate"},
		{"get", "/api/v1/platforms"},
		{"get", "/api/v1/projects/{id}/overview"},
		{"get", "/api/v1/projects/{id}/releases"},
		{"get", "/api/v1/projects/{id}/releases/{release}"},
		{"get", "/api/v1/projects/{id}/feedback"},
		{"get", "/api/v1/projects/{id}/logs"},
		{"get", "/api/v1/projects/{id}/traces"},
		{"get", "/api/v1/projects/{id}/traces/{traceId}"},
		{"get", "/api/v1/projects/{id}/transactions/{txnId}"},
		{"get", "/api/v1/projects/{id}/spans"},
		{"get", "/api/v1/projects/{id}/latency"},
		{"get", "/api/v1/projects/{id}/performance"},
		{"get", "/api/v1/projects/{id}/queries"},
		{"get", "/api/v1/projects/{id}/queries/{hash}"},
		{"get", "/api/v1/projects/{id}/endpoints"},
		{"get", "/api/v1/projects/{id}/sessions/summary"},
		{"get", "/api/v1/projects/{id}/metrics"},
		{"get", "/api/v1/projects/{id}/metrics/overview"},
		{"get", "/api/v1/projects/{id}/metrics/timeseries"},
		{"get", "/api/v1/projects/{id}/metrics/aggregates"},
		{"get", "/api/v1/projects/{id}/metrics/samples"},
		{"get", "/api/v1/projects/{id}/metrics/samples/{sampleId}"},
		{"get", "/api/v1/projects/{id}/metrics/attributes"},
		{"get", "/api/v1/projects/{id}/metric-monitors"},
		{"post", "/api/v1/projects/{id}/metric-monitors"},
		{"get", "/api/v1/projects/{id}/metric-monitors/{monitorId}"},
		{"put", "/api/v1/projects/{id}/metric-monitors/{monitorId}"},
		{"delete", "/api/v1/projects/{id}/metric-monitors/{monitorId}"},
		{"post", "/api/v1/projects/{id}/test-event"},
		{"get", "/api/v1/projects/{id}/sourcemaps"},
		{"post", "/api/v1/projects/{id}/sourcemaps"},
		{"delete", "/api/v1/projects/{id}/sourcemaps/{mapId}"},
		{"get", "/api/v1/settings"},
		{"put", "/api/v1/settings/tracing"},
		{"put", "/api/v1/settings/forge"},
		{"get", "/api/v1/settings/mcp"},
		{"put", "/api/v1/settings/mcp"},
		{"get", "/api/v1/mcp/connections"},
		{"post", "/api/v1/mcp/connections"},
		{"put", "/api/v1/mcp/connections/{id}"},
		{"delete", "/api/v1/mcp/connections/{id}"},
		{"post", "/mcp"},
		{"get", "/api/v1/integrations"},
		{"post", "/api/v1/integrations"},
		{"put", "/api/v1/integrations/{id}"},
		{"delete", "/api/v1/integrations/{id}"},
		{"post", "/api/v1/integrations/{id}/test"},
		{"get", "/api/v1/rules"},
		{"post", "/api/v1/rules"},
		{"put", "/api/v1/rules/{id}"},
		{"delete", "/api/v1/rules/{id}"},
		{"get", "/api/v1/storage"},
		{"post", "/api/v1/storage/sweep"},
		{"post", "/api/v1/storage/vacuum"},
		{"get", "/api/v1/api-keys"},
		{"post", "/api/v1/api-keys"},
		{"post", "/api/v1/api-keys/{id}/rotate"},
		{"post", "/api/v1/api-keys/{id}/revoke"},
		{"delete", "/api/v1/api-keys/{id}"},
		{"get", "/api/v1/users"},
		{"post", "/api/v1/users"},
		{"delete", "/api/v1/users/{id}"},
		{"put", "/api/v1/users/{id}/role"},
		{"put", "/api/v1/users/{id}/password"},
		{"get", "/api/v1/teams"},
		{"post", "/api/v1/teams"},
		{"delete", "/api/v1/teams/{id}"},
		{"post", "/api/v1/teams/{id}/members"},
		{"delete", "/api/v1/teams/{id}/members/{userId}"},
		{"post", "/api/v1/teams/{id}/projects"},
		{"delete", "/api/v1/teams/{id}/projects/{projectId}"},
		{"get", "/api/v1/projects/{id}/access"},
		{"post", "/api/v1/projects/{id}/access/members"},
		{"delete", "/api/v1/projects/{id}/access/members/{userId}"},
		{"get", "/api/v1/projects/{id}/forwarding"},
		{"put", "/api/v1/projects/{id}/forwarding"},
		{"delete", "/api/v1/projects/{id}/forwarding"},
		{"get", "/api/v1/projects/{id}/repo"},
		{"put", "/api/v1/projects/{id}/repo"},
		{"delete", "/api/v1/projects/{id}/repo"},
		{"post", "/api/v1/projects/{id}/repo/test"},
		{"get", "/api/v1/issues/{id}/links"},
		{"post", "/api/v1/issues/{id}/links"},
		{"delete", "/api/v1/issues/{id}/links/{linkId}"},
		{"get", "/api/v1/openapi.json"},
		{"post", "/api/0/organizations/{org}/releases"},
		{"get", "/api/0/organizations/{org}/releases"},
		{"get", "/api/0/organizations/{org}/releases/{version}"},
		{"put", "/api/0/organizations/{org}/releases/{version}"},
		{"delete", "/api/0/organizations/{org}/releases/{version}"},
		{"post", "/api/0/organizations/{org}/releases/{version}/commits"},
		{"get", "/api/0/organizations/{org}/releases/{version}/commits"},
		{"post", "/api/0/organizations/{org}/releases/{version}/deploys"},
		{"get", "/api/0/organizations/{org}/releases/{version}/deploys"},
		{"post", "/api/0/organizations/{org}/releases/{version}/files"},
		{"post", "/api/0/organizations/{org}/chunk-upload"},
		{"post", "/api/0/organizations/{org}/artifactbundles"},
		{"get", "/healthz"},
		{"get", "/robots.txt"},
		{"get", "/favicon.png"},
		{"get", "/favicon.svg"},
		{"get", "/readyz"},
		{"get", "/api/v1/meta"},
		{"get", "/metrics"},
	} {
		ops, ok := doc.Paths[tc.path]
		if !ok {
			t.Errorf("openapi.json missing path %s", tc.path)
			continue
		}
		if _, ok := ops[tc.method]; !ok {
			t.Errorf("openapi.json path %s missing method %s", tc.path, tc.method)
		}
	}
}

// TestOpenAPIMatchesMux is the bidirectional counterpart of the pinned
// list above: every API route the mux serves must be in the spec, and
// every spec operation must correspond to a served route. net/http does
// not expose mux patterns, so registrations are extracted from source:
// literal "METHOD /path" patterns, the org-release route table in
// orgreleases_api.go, and methodless Handle literals ("/mcp") which
// satisfy any method in the reverse direction. Non-API routes (SPA
// shell, static assets) are out of scope for the forward direction.
func TestOpenAPIMatchesMux(t *testing.T) {
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(openAPIDoc, &doc); err != nil {
		t.Fatalf("openapi.json does not parse: %v", err)
	}
	norm := func(p string) string {
		p = strings.TrimSuffix(p, "/")
		var b strings.Builder
		for {
			i := strings.Index(p, "{")
			if i < 0 {
				b.WriteString(p)
				break
			}
			j := strings.Index(p[i:], "}")
			b.WriteString(p[:i] + "{}")
			p = p[i+j+1:]
		}
		return b.String()
	}
	type opKey struct{ method, path string }
	served := map[opKey]bool{}
	servedPaths := map[string]bool{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	patRe := regexp.MustCompile(`"(GET|POST|PUT|PATCH|DELETE|HEAD) (/[^"]*)"`)
	anyPathRe := regexp.MustCompile(`\.Handle(?:Func)?\("(/[^"]*)"`)
	orgBaseRe := regexp.MustCompile(`base := "(/api/0/organizations/\{org\}/releases)"`)
	orgRowRe := regexp.MustCompile(`\{http\.Method(Get|Post|Put|Delete|Patch), "([^"]*)"`)
	orgPathRe := regexp.MustCompile(`\{\s*"(/api/0/organizations/\{org\}/[^"]*)"`)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range patRe.FindAllStringSubmatch(string(src), -1) {
			served[opKey{strings.ToLower(m[1]), norm(m[2])}] = true
		}
		for _, m := range anyPathRe.FindAllStringSubmatch(string(src), -1) {
			servedPaths[norm(m[1])] = true
		}
		if base := orgBaseRe.FindStringSubmatch(string(src)); base != nil {
			for _, m := range orgRowRe.FindAllStringSubmatch(string(src), -1) {
				served[opKey{strings.ToLower(m[1]), norm(base[1] + m[2])}] = true
			}
		}
		for _, m := range orgPathRe.FindAllStringSubmatch(string(src), -1) {
			served[opKey{"post", norm(m[1])}] = true
		}
	}
	if len(served) < 100 {
		t.Fatalf("route extraction found only %d routes; test is likely broken", len(served))
	}
	spec := map[opKey]bool{}
	for path, ops := range doc.Paths {
		for method := range ops {
			if method == "parameters" {
				continue
			}
			spec[opKey{strings.ToLower(method), norm(path)}] = true
		}
	}
	for o := range served {
		if !strings.HasPrefix(o.path, "/api/") && o.path != "/mcp" {
			continue
		}
		if !spec[o] {
			t.Errorf("route %s %s is served but missing from openapi.json", o.method, o.path)
		}
	}
	for o := range spec {
		if served[o] || servedPaths[o.path] {
			continue
		}
		t.Errorf("openapi.json documents %s %s but no route serves it", o.method, o.path)
	}
}

func TestOpenAPIEndpointServesDoc(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/openapi.json", nil)
	s.apiOpenAPI(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("response does not parse: %v", err)
	}
}
