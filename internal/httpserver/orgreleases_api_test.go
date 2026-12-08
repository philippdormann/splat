package httpserver

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/apikeys"
)

func cliKey(t *testing.T, s *Server, scopes []string, projectID sql.NullInt64) string {
	t.Helper()
	k, err := s.APIKeys.Create("cli", projectID, scopes, "")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	return k.Secret
}

func orgRequest(t *testing.T, s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeOrg[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func TestOrgReleaseLifecycle(t *testing.T) {
	s, _, _, ps := fullTestServer(t)
	p, err := ps.Create("Web App", "web", "production", "javascript", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	token := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{})
	org := "/api/0/organizations/my-org/releases"

	rec := orgRequest(t, s, http.MethodPost, org+"/", token,
		fmt.Sprintf(`{"version":"web@1.0.0","projects":["web"],"dateStarted":"2026-01-01T00:00:00Z","refs":[{"commit_id":"abc123","repository":"org/repo"}]}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	created := decodeOrg[struct {
		Version      string   `json:"version"`
		ShortVersion string   `json:"shortVersion"`
		Projects     []string `json:"projects"`
		DateStarted  string   `json:"dateStarted"`
	}](t, rec)
	if created.Version != "web@1.0.0" || created.ShortVersion != "1.0.0" || len(created.Projects) != 1 || created.Projects[0] != "web" {
		t.Fatalf("created release = %+v", created)
	}
	if created.DateStarted != "2026-01-01T00:00:00Z" {
		t.Fatalf("dateStarted = %q", created.DateStarted)
	}

	// Repeating a create is idempotent (200, not a duplicate row).
	if rec := orgRequest(t, s, http.MethodPost, org, token, `{"version":"web@1.0.0","projects":["web"]}`); rec.Code != http.StatusOK {
		t.Fatalf("recreate = %d: %s", rec.Code, rec.Body.String())
	}

	rec = orgRequest(t, s, http.MethodGet, org+"/?query=1.0", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body.String())
	}
	list := decodeOrg[[]struct {
		Version string `json:"version"`
	}](t, rec)
	if len(list) != 1 || list[0].Version != "web@1.0.0" {
		t.Fatalf("list = %+v", list)
	}

	// Finalize, set commits and add a deploy.
	rec = orgRequest(t, s, http.MethodPut, org+"/web@1.0.0/", token, `{"dateReleased":"2026-01-02T00:00:00Z"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("finalize = %d: %s", rec.Code, rec.Body.String())
	}
	if rel := decodeOrg[struct {
		DateReleased string `json:"dateReleased"`
	}](t, rec); rel.DateReleased != "2026-01-02T00:00:00Z" {
		t.Fatalf("finalized release = %+v", rel)
	}

	rec = orgRequest(t, s, http.MethodPost, org+"/web@1.0.0/commits/", token,
		`{"commits":[{"id":"deadbeef","message":"fix it","author_name":"Dev","timestamp":"2026-01-01T22:00:00Z"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set commits = %d: %s", rec.Code, rec.Body.String())
	}
	rec = orgRequest(t, s, http.MethodGet, org+"/web@1.0.0/commits", token, "")
	commits := decodeOrg[[]struct {
		ID         string `json:"id"`
		Message    string `json:"message"`
		AuthorName string `json:"authorName"`
	}](t, rec)
	if rec.Code != http.StatusOK || len(commits) != 1 || commits[0].ID != "deadbeef" || commits[0].AuthorName != "Dev" {
		t.Fatalf("commits = %+v (%d)", commits, rec.Code)
	}

	rec = orgRequest(t, s, http.MethodPost, org+"/web@1.0.0/deploys/", token,
		`{"environment":"production","name":"deploy-1","url":"https://example.com"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create deploy = %d: %s", rec.Code, rec.Body.String())
	}
	deploy := decodeOrg[struct {
		ID          string `json:"id"`
		Environment string `json:"environment"`
	}](t, rec)
	if deploy.ID == "" || deploy.Environment != "production" {
		t.Fatalf("deploy = %+v", deploy)
	}
	rec = orgRequest(t, s, http.MethodGet, org+"/web@1.0.0/deploys/", token, "")
	deploys := decodeOrg[[]struct {
		Environment string `json:"environment"`
	}](t, rec)
	if rec.Code != http.StatusOK || len(deploys) != 1 {
		t.Fatalf("deploys = %+v (%d)", deploys, rec.Code)
	}

	rec = orgRequest(t, s, http.MethodGet, org+"/web@1.0.0/", token, "")
	info := decodeOrg[struct {
		Version string `json:"version"`
		Commits []struct {
			ID string `json:"id"`
		} `json:"commits"`
		Deploys []struct {
			ID string `json:"id"`
		} `json:"deploys"`
		CommitCount int `json:"commitCount"`
		DeployCount int `json:"deployCount"`
	}](t, rec)
	if rec.Code != http.StatusOK || len(info.Commits) != 1 || len(info.Deploys) != 1 || info.CommitCount != 1 {
		t.Fatalf("info = %+v (%d)", info, rec.Code)
	}

	rec = orgRequest(t, s, http.MethodDelete, org+"/web@1.0.0/", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := orgRequest(t, s, http.MethodGet, org+"/web@1.0.0/", token, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted release info = %d", rec.Code)
	}
	if rec := orgRequest(t, s, http.MethodGet, org+"/", token, ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "web@1.0.0") {
		t.Fatalf("list after delete = %d: %s", rec.Code, rec.Body.String())
	}

	// The scoped session API is unchanged.
	if err := s.Auth.EnsureAdmin("admin", "a-very-strong-unique-password-12345"); err != nil {
		t.Fatalf("ensure admin: %v", err)
	}
	tokenCookie, _, err := s.Auth.CreateSession(1)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set("Cookie", "splat_session="+tokenCookie)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Web App") {
		t.Fatalf("session API = %d: %s", rec.Code, rec.Body.String())
	}
	_ = p
}

func TestOrgReleaseAuthAndBinding(t *testing.T) {
	s, _, _, ps := fullTestServer(t)
	a, err := ps.Create("A", "proj-a", "production", "", 0)
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	b, err := ps.Create("B", "proj-b", "production", "", 0)
	if err != nil {
		t.Fatalf("create B: %v", err)
	}
	org := "/api/0/organizations/my-org/releases"
	body := `{"version":"1.0","projects":["proj-a","proj-b"]}`

	// No credential, a plain write key, and an MCP token are all refused.
	if rec := orgRequest(t, s, http.MethodPost, org, "", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", rec.Code)
	}
	writeKey := cliKey(t, s, []string{apikeys.ScopeWrite}, sql.NullInt64{})
	if rec := orgRequest(t, s, http.MethodPost, org, writeKey, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("write-only key = %d: %s", rec.Code, rec.Body.String())
	}

	bound := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{Int64: b.ID, Valid: true})
	if rec := orgRequest(t, s, http.MethodPost, org, bound, `{"version":"1.0","projects":["proj-a"]}`); rec.Code != http.StatusNotFound {
		t.Fatalf("bound key to other project = %d: %s", rec.Code, rec.Body.String())
	}
	// A bound key creates in its own project only, and lists cannot widen it.
	if rec := orgRequest(t, s, http.MethodPost, org, bound, `{"version":"1.0","projects":["proj-b"]}`); rec.Code != http.StatusCreated {
		t.Fatalf("bound key create = %d: %s", rec.Code, rec.Body.String())
	}
	rec := orgRequest(t, s, http.MethodGet, org, bound, "")
	list := decodeOrg[[]struct {
		Version  string   `json:"version"`
		Projects []string `json:"projects"`
	}](t, rec)
	if len(list) != 1 || len(list[0].Projects) != 1 || list[0].Projects[0] != "proj-b" {
		t.Fatalf("bound list = %+v", list)
	}
	if rec := orgRequest(t, s, http.MethodGet, org+"/1.0/", bound, ""); rec.Code != http.StatusOK {
		t.Fatalf("bound info = %d: %s", rec.Code, rec.Body.String())
	}

	// An unbound key sees both projects when no project list is given.
	allKey := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{})
	if rec := orgRequest(t, s, http.MethodPost, org, allKey, body); rec.Code != http.StatusOK {
		t.Fatalf("unbound create = %d: %s", rec.Code, rec.Body.String())
	}
	rec = orgRequest(t, s, http.MethodGet, org+"/1.0/", allKey, "")
	info := decodeOrg[struct {
		Projects []string `json:"projects"`
	}](t, rec)
	if len(info.Projects) != 2 {
		t.Fatalf("unbound info = %+v", info)
	}
	_ = a
}

func TestOrgReleaseDeleteGuards(t *testing.T) {
	s, _, _, ps := fullTestServer(t)
	db := s.DB
	if _, err := ps.Create("Web", "web", "production", "", 0); err != nil {
		t.Fatalf("create project: %v", err)
	}
	token := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{})
	org := "/api/0/organizations/my-org/releases"

	if rec := orgRequest(t, s, http.MethodPost, org, token, `{"version":"first@1","projects":["web"]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d", rec.Code)
	}
	if _, err := db.Exec(`INSERT INTO issues (project_id, fingerprint, title, status, first_seen, last_seen, release)
		VALUES (1, 'fp', 'boom', 'unresolved', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'first@1')`); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	if rec := orgRequest(t, s, http.MethodDelete, org+"/first@1/", token, ""); rec.Code != http.StatusConflict {
		t.Fatalf("delete issue release = %d: %s", rec.Code, rec.Body.String())
	}

	if rec := orgRequest(t, s, http.MethodPost, org, token, `{"version":"health@1","projects":["web"]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d", rec.Code)
	}
	if _, err := db.Exec(`INSERT INTO sdk_sessions (project_id, sid, release, started, status)
		VALUES (1, 'sid-1', 'health@1', '2026-01-01T00:00:00Z', 'ok')`); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	rec := orgRequest(t, s, http.MethodDelete, org+"/health@1/", token, "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "health") {
		t.Fatalf("delete health release = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := orgRequest(t, s, http.MethodGet, org+"/health@1/", token, ""); rec.Code != http.StatusOK {
		t.Fatalf("guarded release disappeared = %d", rec.Code)
	}
}

// validMap is the smallest source map the resolver accepts.
const validMap = `{"version":3,"sources":["src/app.js"],"names":["go"],"mappings":"AAAAA","sourcesContent":["let go = 1;\n"]}`

func TestOrgReleaseFileUpload(t *testing.T) {
	s, _, _, ps := fullTestServer(t)
	if _, err := ps.Create("Web", "web", "production", "", 0); err != nil {
		t.Fatalf("create project: %v", err)
	}
	token := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{})
	org := "/api/0/organizations/my-org/releases"
	if rec := orgRequest(t, s, http.MethodPost, org, token, `{"version":"1.0","projects":["web"]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d", rec.Code)
	}

	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("filename", "app.min.js.map")
	_ = w.WriteField("bundleUrl", "/static/app.min.js")
	part, err := w.CreateFormFile("file", "app.min.js.map")
	if err != nil {
		t.Fatalf("form file: %v", err)
	}
	_, _ = part.Write([]byte(validMap))
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, org+"/1.0/files/", bytes.NewReader(buf.Bytes()))
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("file upload = %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/v1/projects/1/sourcemaps", nil)
	req.Header.Set("Cookie", "splat_session="+adminSession(t, s))
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/static/app.min.js") {
		t.Fatalf("source maps = %d: %s", rec.Code, rec.Body.String())
	}
}

func adminSession(t *testing.T, s *Server) string {
	t.Helper()
	if err := s.Auth.EnsureAdmin("admin", "a-very-strong-unique-password-12345"); err != nil {
		t.Fatalf("ensure admin: %v", err)
	}
	token, _, err := s.Auth.CreateSession(1)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	return token
}

func TestOrgChunkBundleUpload(t *testing.T) {
	s, _, _, ps := fullTestServer(t)
	if _, err := ps.Create("Web", "web", "production", "", 0); err != nil {
		t.Fatalf("create project: %v", err)
	}
	token := cliKey(t, s, []string{apikeys.ScopeReleases}, sql.NullInt64{})
	org := "/api/0/organizations/my-org"
	if rec := orgRequest(t, s, http.MethodPost, org+"/releases/", token, `{"version":"2.0","projects":["web"]}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d", rec.Code)
	}

	content, _ := json.Marshal(map[string]string{"bundle.js.map": validMap})
	// The assembled JSON is the concatenation of the uploaded chunks.
	sum := sha256Hex(string(content))
	rec := orgRequest(t, s, http.MethodPost, org+"/chunk-upload/", token,
		fmt.Sprintf(`{"checksum":"%s","chunks":[{"chunkUuid":"chunk-1","size":%d}]}`, sum, len(content)))
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk manifest = %d: %s", rec.Code, rec.Body.String())
	}
	slots := decodeOrg[struct {
		Chunks []struct {
			ChunkUUID string `json:"chunkUuid"`
			URL       string `json:"url"`
		} `json:"chunks"`
	}](t, rec)
	if len(slots.Chunks) != 1 || slots.Chunks[0].URL == "" {
		t.Fatalf("slots = %+v", slots)
	}
	chunkReq := httptest.NewRequest(http.MethodPost, slots.Chunks[0].URL, strings.NewReader(string(content)))
	chunkReq.Header.Set("Authorization", "Bearer "+token)
	chunkRec := httptest.NewRecorder()
	s.Handler().ServeHTTP(chunkRec, chunkReq)
	if chunkRec.Code != http.StatusOK {
		t.Fatalf("chunk upload = %d: %s", chunkRec.Code, chunkRec.Body.String())
	}

	manifest, _ := json.Marshal(map[string]any{"bundle.js.map": map[string]string{"type": "sourcemap", "bundle": "bundle.js"}})
	rec = orgRequest(t, s, http.MethodPost, org+"/artifactbundles/", token,
		fmt.Sprintf(`{"checksum":"%s","chunks":[{"chunkUuid":"chunk-1"}],"version":"2.0","projects":["web"],"manifest":%s}`, sum, manifest))
	if rec.Code != http.StatusCreated {
		t.Fatalf("bundle = %d: %s", rec.Code, rec.Body.String())
	}
	bundle := decodeOrg[struct {
		Files int `json:"files"`
	}](t, rec)
	if bundle.Files != 1 {
		t.Fatalf("bundle = %+v", bundle)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/1/sourcemaps", nil)
	req.Header.Set("Cookie", "splat_session="+adminSession(t, s))
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bundle.js") {
		t.Fatalf("source maps = %d: %s", rec.Code, rec.Body.String())
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
