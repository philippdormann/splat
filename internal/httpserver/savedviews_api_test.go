package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

type savedViewAPI struct {
	ID        int64             `json:"id"`
	Scope     string            `json:"scope"`
	ProjectID int64             `json:"projectId"`
	Name      string            `json:"name"`
	Filters   map[string]string `json:"filters"`
	Shared    bool              `json:"shared"`
	CanEdit   bool              `json:"canEdit"`
}

func viewsFrom(t *testing.T, rec *httptest.ResponseRecorder) []savedViewAPI {
	t.Helper()
	var out struct {
		Views []savedViewAPI `json:"views"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode views: %v", err)
	}
	return out.Views
}

func createView(t *testing.T, s *Server, cookie, body string) savedViewAPI {
	t.Helper()
	rec := postJSON(t, s, http.MethodPost, "/api/v1/saved-views", cookie, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create view: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var v savedViewAPI
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode created view: %v", err)
	}
	return v
}

func TestSavedViewsAPI(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.CreateUser("dev", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)

	if rec := get(t, s, "/api/v1/saved-views?scope=issues", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list status = %d", rec.Code)
	}
	if rec := get(t, s, "/api/v1/saved-views?scope=bogus", adminCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid scope status = %d", rec.Code)
	}

	personal := createView(t, s, adminCookie, `{"scope":"issues","name":"Mine","filters":{"status":"unresolved"}}`)
	shared := createView(t, s, adminCookie, `{"scope":"issues","name":"Team","shared":true,"filters":{"q":"timeout"}}`)
	if !personal.CanEdit || !shared.Shared || shared.Filters["q"] != "timeout" {
		t.Fatalf("created views = %+v, %+v", personal, shared)
	}
	mine := createView(t, s, memberCookie, `{"scope":"issues","name":"Mine"}`)

	views := viewsFrom(t, get(t, s, "/api/v1/saved-views?scope=issues", memberCookie))
	if len(views) != 2 {
		t.Fatalf("member sees %d views, want own + shared: %+v", len(views), views)
	}
	byID := map[int64]savedViewAPI{}
	for _, v := range views {
		byID[v.ID] = v
	}
	if !byID[shared.ID].Shared || byID[shared.ID].CanEdit || !byID[mine.ID].CanEdit {
		t.Fatalf("visibility = %+v", byID)
	}

	// A shared view is readable but never writable by another user.
	body := `{"name":"Stolen","filters":{}}`
	if rec := postJSON(t, s, http.MethodPut, "/api/v1/saved-views/"+strconv.FormatInt(shared.ID, 10), memberCookie, body); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign update status = %d", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodDelete, "/api/v1/saved-views/"+strconv.FormatInt(shared.ID, 10), memberCookie, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign delete status = %d", rec.Code)
	}

	updated := postJSON(t, s, http.MethodPut, "/api/v1/saved-views/"+strconv.FormatInt(mine.ID, 10), memberCookie,
		`{"name":"Renamed","filters":{"q":"oom"},"shared":true}`)
	if updated.Code != http.StatusOK {
		t.Fatalf("update own view: status = %d, body = %s", updated.Code, updated.Body.String())
	}
	var changed savedViewAPI
	if err := json.Unmarshal(updated.Body.Bytes(), &changed); err != nil {
		t.Fatal(err)
	}
	if changed.Name != "Renamed" || changed.Filters["q"] != "oom" || !changed.Shared {
		t.Fatalf("updated view = %+v", changed)
	}

	if rec := postJSON(t, s, http.MethodDelete, "/api/v1/saved-views/"+strconv.FormatInt(personal.ID, 10), adminCookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete own view status = %d", rec.Code)
	}
	if views := viewsFrom(t, get(t, s, "/api/v1/saved-views?scope=issues", adminCookie)); len(views) != 2 {
		t.Fatalf("admin sees %d views after delete, want own shared + member's shared", len(views))
	}
}

func TestSavedViewsLogsProjectAccess(t *testing.T) {
	s, a, tm, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	member, err := a.CreateUser("dev", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)
	p, err := ps.Create("One", "one", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/saved-views?scope=logs&projectId=" + strconv.FormatInt(p.ID, 10)
	body := fmt.Sprintf(`{"scope":"logs","projectId":%d,"name":"Errors","shared":true,"filters":{"level":"error"}}`, p.ID)
	shared := createView(t, s, adminCookie, body)

	// No grant: the project (and its saved views) is invisible.
	if rec := get(t, s, path, memberCookie); rec.Code != http.StatusNotFound {
		t.Fatalf("ungated list status = %d", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPost, "/api/v1/saved-views", memberCookie, body); rec.Code != http.StatusNotFound {
		t.Fatalf("ungated create status = %d", rec.Code)
	}
	if err := tm.AddProjectMember(p.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	views := viewsFrom(t, get(t, s, path, memberCookie))
	if len(views) != 1 || views[0].ID != shared.ID || views[0].CanEdit {
		t.Fatalf("granted list = %+v", views)
	}
	if rec := get(t, s, "/api/v1/saved-views?scope=logs", adminCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing projectId status = %d", rec.Code)
	}
}
