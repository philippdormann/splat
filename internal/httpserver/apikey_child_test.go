package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
)

func bearerPost(t *testing.T, s *Server, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func decodeKey(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return out
}

func TestAPIKeyChildCreationConstraints(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := ps.Create("One", "one", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := ps.Create("Two", "two", "production", "python", 0)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	sooner := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	later := time.Now().Add(96 * time.Hour).UTC().Format(time.RFC3339)

	rec := postJSON(t, s, http.MethodPost, "/api/v1/api-keys", cookie, `{
		"name":"parent","scopes":["read","write","tokens:create"],
		"pluginPermissions":["releases"],"expiresAt":"`+future+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create parent = %d %s", rec.Code, rec.Body.String())
	}
	parent := decodeKey(t, rec)
	parentSecret, _ := parent["secret"].(string)
	if parent["createdBy"] != nil {
		t.Fatalf("admin-created key must be a root: %v", parent["createdBy"])
	}

	good := `{"name":"child","projectId":` + strconv.FormatInt(p1.ID, 10) + `,
		"scopes":["read","tokens:create"],"pluginPermissions":["releases"],
		"expiresAt":"` + sooner + `"}`
	rec = bearerPost(t, s, parentSecret, good)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create child = %d %s", rec.Code, rec.Body.String())
	}
	child := decodeKey(t, rec)
	if child["createdBy"] != parent["id"] || child["createdByName"] != "parent" {
		t.Fatalf("creator missing from response: %v", child)
	}
	childSecret, _ := child["secret"].(string)

	bad := []struct {
		name string
		body string
	}{
		{"wider scope", `{"name":"x","scopes":["root"]}`},
		{"wider permissions", `{"name":"x","scopes":["read"],"pluginPermissions":["plugins"]}`},
		{"other project", `{"name":"x","projectId":` + strconv.FormatInt(p2.ID, 10) + `,"scopes":["read"]}`},
		{"later expiry", `{"name":"x","scopes":["read"],"expiresAt":"` + later + `"}`},
		{"no expiry", `{"name":"x","scopes":["read"]}`},
	}
	for _, tc := range bad {
		rec := bearerPost(t, s, parentSecret, tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// A token without the creation scope cannot mint, nor can an anonymous caller.
	plain := postJSON(t, s, http.MethodPost, "/api/v1/api-keys", cookie, `{"name":"plain","scopes":["read"]}`)
	plainSecret, _ := decodeKey(t, plain)["secret"].(string)
	if rec := bearerPost(t, s, plainSecret, `{"name":"x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("unscoped token status = %d, want 403", rec.Code)
	}
	if rec := bearerPost(t, s, "", `{"name":"x"}`); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d, want 401", rec.Code)
	}

	// The dashboard list carries the lineage, and revoking the parent
	// takes the child with it.
	rec = get(t, s, "/api/v1/api-keys", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range list {
		if k["id"] == child["id"] {
			found = true
			if k["createdBy"] != parent["id"] || k["createdByName"] != "parent" || k["createdByPrefix"] != parent["prefix"] {
				t.Fatalf("list missing creator: %v", k)
			}
		}
	}
	if !found {
		t.Fatal("child missing from list")
	}
	if _, err := s.APIKeys.Validate(childSecret); err != nil {
		t.Fatalf("child must validate before revoke: %v", err)
	}
	parentID, _ := parent["id"].(float64)
	path := "/api/v1/api-keys/" + strconv.FormatInt(int64(parentID), 10) + "/revoke"
	rec = postJSON(t, s, http.MethodPost, path, cookie, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := s.APIKeys.Validate(childSecret); err == nil {
		t.Fatal("child must die when its parent is revoked")
	}
	if _, err := s.APIKeys.Validate(parentSecret); err == nil {
		t.Fatal("parent must be revoked")
	}
}

// A Bearer parent stays the parent even when a (non-admin) browser session
// rides along: the session must not turn the constrained token's child
// into an unrestricted root key.
func TestAPIKeyChildParentWithMemberSession(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.CreateUser("dev", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	p1, err := ps.Create("One", "one", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	sooner := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)

	rec := postJSON(t, s, http.MethodPost, "/api/v1/api-keys", adminCookie, `{
		"name":"parent","projectId":`+strconv.FormatInt(p1.ID, 10)+`,
		"scopes":["read","tokens:create"],"expiresAt":"`+future+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create parent = %d %s", rec.Code, rec.Body.String())
	}
	parent := decodeKey(t, rec)
	parentSecret, _ := parent["secret"].(string)

	postWithSessionAndBearer := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Cookie", memberCookie)
		req.Header.Set("Authorization", "Bearer "+parentSecret)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}

	// Wider than the parent (write is not a parent scope): must be refused
	// by the parent constraints, not minted as a root key.
	wider := `{"name":"x","projectId":` + strconv.FormatInt(p1.ID, 10) +
		`,"scopes":["read","write"],"expiresAt":"` + sooner + `"}`
	if rec := postWithSessionAndBearer(wider); rec.Code != http.StatusBadRequest {
		t.Fatalf("member session + bearer wider child = %d, want 400: %s", rec.Code, rec.Body.String())
	}

	// A child inside the parent's limits still works and records the parent.
	narrow := `{"name":"ok","projectId":` + strconv.FormatInt(p1.ID, 10) +
		`,"scopes":["read"],"expiresAt":"` + sooner + `"}`
	rec = postWithSessionAndBearer(narrow)
	if rec.Code != http.StatusCreated {
		t.Fatalf("member session + bearer narrow child = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if child := decodeKey(t, rec); child["createdBy"] != parent["id"] {
		t.Fatalf("child parent = %v, want %v", child["createdBy"], parent["id"])
	}
}

// The creator comes from the presented token; a body field naming a
// different parent must be ignored.
func TestAPIKeyChildCannotChooseParent(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	first := postJSON(t, s, http.MethodPost, "/api/v1/api-keys", cookie, `{"name":"a","scopes":["tokens:create"]}`)
	aKey := decodeKey(t, first)
	second := postJSON(t, s, http.MethodPost, "/api/v1/api-keys", cookie, `{"name":"b","scopes":["tokens:create"]}`)
	bKey := decodeKey(t, second)
	secret, _ := aKey["secret"].(string)
	otherID, _ := bKey["id"].(float64)

	rec := bearerPost(t, s, secret, `{"name":"child","createdBy":`+strconv.FormatInt(int64(otherID), 10)+`,"scopes":["tokens:create"]}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	child := decodeKey(t, rec)
	if child["createdBy"] != aKey["id"] {
		t.Fatalf("creator was taken from the body: %v", child)
	}
	stored, err := s.APIKeys.List()
	if err != nil {
		t.Fatal(err)
	}
	childID := int64(child["id"].(float64))
	for _, k := range stored {
		if k.ID == childID && (!k.CreatedBy.Valid || k.CreatedBy.Int64 != int64(aKey["id"].(float64))) {
			t.Fatalf("stored creator wrong: %+v", k)
		}
	}
}
