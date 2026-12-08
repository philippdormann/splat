package httpserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

func TestProjectLogoAPI(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Logo", "logo", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	path := "/api/v1/projects/" + itoa(p.ID)
	logo := "https://example.com/logo.png"

	if rec := postJSON(t, s, http.MethodPatch, path, cookie, `{"logo":`+strconv.Quote(logo)+`}`); rec.Code != http.StatusOK {
		t.Fatalf("set logo = %d %s", rec.Code, rec.Body.String())
	}

	detail := get(t, s, path, cookie)
	if detail.Code != http.StatusOK {
		t.Fatalf("detail = %d %s", detail.Code, detail.Body.String())
	}
	var body struct {
		Project struct {
			Logo string `json:"logo"`
		} `json:"project"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if body.Project.Logo != logo {
		t.Fatalf("detail logo = %q, want %q", body.Project.Logo, logo)
	}

	list := get(t, s, "/api/v1/projects", cookie)
	var rows []map[string]any
	if list.Code != http.StatusOK || json.Unmarshal(list.Body.Bytes(), &rows) != nil {
		t.Fatalf("list = %d %s", list.Code, list.Body.String())
	}
	if len(rows) != 1 || rows[0]["logo"] != logo {
		t.Fatalf("list logo = %v, want %q", rows, logo)
	}

	if rec := postJSON(t, s, http.MethodPatch, path, cookie, `{"logo":"javascript:alert(1)"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid logo = %d, want 400", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPatch, path, cookie, `{"logo":""}`); rec.Code != http.StatusOK {
		t.Fatalf("clear logo = %d %s", rec.Code, rec.Body.String())
	}
	cleared := get(t, s, path, cookie)
	if err := json.Unmarshal(cleared.Body.Bytes(), &body); err != nil || body.Project.Logo != "" {
		t.Fatalf("logo after clear = %q, %v", body.Project.Logo, err)
	}
}

func TestProjectCreateAcceptsLogo(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	logo := "https://example.com/created.png"
	rec := postJSON(t, s, http.MethodPost, "/api/v1/projects", cookie,
		`{"name":"With Logo","slug":"with-logo","logo":`+strconv.Quote(logo)+`}`)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Project struct {
			Logo string `json:"logo"`
		} `json:"project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Project.Logo != logo {
		t.Fatalf("created logo = %q, %v", body.Project.Logo, err)
	}
}
