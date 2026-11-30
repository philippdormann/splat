package httpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

func projectIDsInList(t *testing.T, body []byte) map[float64]bool {
	t.Helper()
	var rows []map[string]any
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	out := map[float64]bool{}
	for _, row := range rows {
		if id, ok := row["id"].(float64); ok {
			out[id] = true
		}
	}
	return out
}

func TestProjectDeleteReturnsImmediatelyAndSecondIs404(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Doomed", "doomed", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	path := "/api/v1/projects/" + itoa(p.ID)

	if rec := postJSON(t, s, http.MethodDelete, path, cookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	if rec := postJSON(t, s, http.MethodDelete, path, cookie, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", rec.Code)
	}
	if rec := get(t, s, "/api/v1/projects/"+itoa(p.ID), cookie); rec.Code != http.StatusNotFound {
		t.Fatalf("detail after delete = %d, want 404", rec.Code)
	}

	list := get(t, s, "/api/v1/projects", cookie)
	if list.Code != http.StatusOK || projectIDsInList(t, list.Body.Bytes())[float64(p.ID)] {
		t.Fatalf("deleted project still in list: %d %s", list.Code, list.Body.String())
	}
	storage := get(t, s, "/api/v1/storage/projects", cookie)
	if storage.Code != http.StatusOK || projectIDsInList(t, storage.Body.Bytes())[float64(p.ID)] {
		t.Fatalf("deleted project still in storage: %d %s", storage.Code, storage.Body.String())
	}

	// The name and slug are free while the old row awaits cleanup.
	rec := postJSON(t, s, http.MethodPost, "/api/v1/projects", cookie, `{"name":"Doomed","slug":"doomed"}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("recreate with same name/slug = %d %s", rec.Code, rec.Body.String())
	}
}
