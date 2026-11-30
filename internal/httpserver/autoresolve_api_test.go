package httpserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

func autoResolveSetting(t *testing.T, body []byte, list bool) int {
	t.Helper()
	if list {
		var rows []struct {
			AutoResolve int `json:"autoResolveAfterSeconds"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("project list = %s, want one row", body)
		}
		return rows[0].AutoResolve
	}
	var detail struct {
		Project struct {
			AutoResolve int `json:"autoResolveAfterSeconds"`
		} `json:"project"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	return detail.Project.AutoResolve
}

func TestProjectAutoResolveSettingAPI(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Demo", "demo", "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	path := "/api/v1/projects/" + strconv.FormatInt(p.ID, 10)

	if rec := get(t, s, path, cookie); rec.Code != http.StatusOK {
		t.Fatalf("detail = %d %s", rec.Code, rec.Body.String())
	} else if got := autoResolveSetting(t, rec.Body.Bytes(), false); got != 0 {
		t.Fatalf("default auto-resolve = %d, want 0 (off)", got)
	}
	if rec := get(t, s, "/api/v1/projects", cookie); rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	} else if got := autoResolveSetting(t, rec.Body.Bytes(), true); got != 0 {
		t.Fatalf("list auto-resolve = %d, want 0", got)
	}

	rec := postJSON(t, s, http.MethodPatch, path, cookie, `{"autoResolveAfterSeconds":86400}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d %s", rec.Code, rec.Body.String())
	}
	if got := autoResolveSetting(t, rec.Body.Bytes(), false); got != 86400 {
		t.Fatalf("saved auto-resolve = %d, want 86400", got)
	}

	// A sub-hour value is outside the supported range: reject it instead
	// of silently applying a value the sweeper was not designed for.
	rec = postJSON(t, s, http.MethodPatch, path, cookie, `{"autoResolveAfterSeconds":60}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid patch = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := get(t, s, path, cookie); rec.Code != http.StatusOK {
		t.Fatalf("detail after rejection = %d", rec.Code)
	} else if got := autoResolveSetting(t, rec.Body.Bytes(), false); got != 86400 {
		t.Fatalf("auto-resolve after rejection = %d, want 86400", got)
	}

	// Omitting the field leaves the saved setting untouched.
	rec = postJSON(t, s, http.MethodPatch, path, cookie, `{"name":"Renamed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch name = %d %s", rec.Code, rec.Body.String())
	}
	if got := autoResolveSetting(t, rec.Body.Bytes(), false); got != 86400 {
		t.Fatalf("auto-resolve after unrelated patch = %d, want 86400", got)
	}
}
