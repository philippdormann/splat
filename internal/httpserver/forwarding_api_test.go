package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/secretbox"
)

func TestProjectForwardingAPI(t *testing.T) {
	s, a, teamsStore, ps := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	member, _ := a.CreateUser("dev", "password123", auth.RoleMember)
	p, err := ps.Create("App", "app", "production", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	team, err := teamsStore.Create("Devs", "devs")
	if err != nil {
		t.Fatal(err)
	}
	if err := teamsStore.AddMember(team.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := teamsStore.GrantProject(team.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)
	path := fmt.Sprintf("/api/v1/projects/%d/forwarding", p.ID)

	type forwardingView struct {
		HasDsn   bool   `json:"hasDsn"`
		Endpoint string `json:"endpoint"`
	}
	decodeView := func(rec *httptest.ResponseRecorder) forwardingView {
		t.Helper()
		var v forwardingView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
		return v
	}

	rec := get(t, s, path, memberCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("initial GET = %d %s", rec.Code, rec.Body.String())
	}
	if v := decodeView(rec); v.HasDsn || v.Endpoint != "" {
		t.Fatalf("initial view = %+v", v)
	}

	// Writing the DSN is admin-only, like the project's other secrets.
	if rec := postJSON(t, s, http.MethodPut, path, memberCookie, `{"dsn":"https://key@8.8.8.8/42"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("member PUT = %d, want 401", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodDelete, path, memberCookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("member DELETE = %d, want 401", rec.Code)
	}

	// The same SSRF guard as alert URLs applies to the target host.
	if rec := postJSON(t, s, http.MethodPut, path, adminCookie, `{"dsn":"http://key@127.0.0.1/42"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("private DSN PUT = %d, want 400", rec.Code)
	}
	rec = postJSON(t, s, http.MethodPut, path, adminCookie, `{"dsn":"https://remotekey@8.8.8.8/42"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PUT = %d %s", rec.Code, rec.Body.String())
	}
	if v := decodeView(rec); !v.HasDsn || v.Endpoint != "8.8.8.8/42" {
		t.Fatalf("saved view = %+v", v)
	}

	// Members can see that forwarding is on, but never the stored key.
	rec = get(t, s, path, memberCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	if v := decodeView(rec); !v.HasDsn || v.Endpoint != "8.8.8.8/42" {
		t.Fatalf("GET view = %+v", v)
	}
	if strings.Contains(rec.Body.String(), "remotekey") {
		t.Errorf("GET leaked the key: %s", rec.Body.String())
	}

	var stored string
	if err := s.DB.QueryRow(`SELECT forward_dsn FROM projects WHERE id = ?`, p.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !secretbox.IsEncrypted(stored) || strings.Contains(stored, "remotekey") {
		t.Errorf("DSN not sealed at rest: %q", stored)
	}

	entries, total, err := s.Audit.List(50, 0, "projects.forwarding_changed")
	if err != nil || total != 1 {
		t.Fatalf("audit entries = %d, %v", total, err)
	}
	if entries[0].EntityID != fmt.Sprint(p.ID) {
		t.Errorf("audit entity = %q", entries[0].EntityID)
	}

	if rec := postJSON(t, s, http.MethodDelete, path, adminCookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin DELETE = %d %s", rec.Code, rec.Body.String())
	}
	rec = get(t, s, path, memberCookie)
	if v := decodeView(rec); v.HasDsn || v.Endpoint != "" {
		t.Fatalf("view after clear = %+v", v)
	}
}
