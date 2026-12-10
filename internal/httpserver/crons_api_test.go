package httpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

func TestProjectCronsAPI(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Cron project", "cron-project", "production", "go", 90)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + itoa(p.ID) + "/crons"

	rec := postJSON(t, s, http.MethodPost, base, cookie, `{"slug":"nightly","name":"Nightly","scheduleType":"crontab","scheduleValue":"0 2 * * *","timezone":"Europe/Berlin","checkinMargin":5,"maxRuntime":30}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID           int64  `json:"id"`
		Slug         string `json:"slug"`
		NextRunAt    string `json:"nextRunAt"`
		Timezone     string `json:"timezone"`
		Environments []any  `json:"environments"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &created)
	if created.ID == 0 || created.Slug != "nightly" || created.NextRunAt == "" || created.Timezone != "Europe/Berlin" {
		t.Fatalf("created = %+v", created)
	}
	// The dashboard reads camelCase keys; Go's decoder matches field names
	// case-insensitively, so assert the wire format directly - a bare
	// Monitor struct once serialized as PascalCase and broke the UI.
	if body := rec.Body.String(); !strings.Contains(body, `"slug":"nightly"`) || strings.Contains(body, `"Slug"`) {
		t.Fatalf("create body not camelCase: %s", body)
	}

	rec = get(t, s, base, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body.String())
	}
	var list []struct {
		ID int64 `json:"id"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &list)
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"scheduleType":"crontab"`) || strings.Contains(body, `"ScheduleType"`) {
		t.Fatalf("list body not camelCase: %s", body)
	}

	item := base + "/" + itoa(created.ID)
	rec = postJSON(t, s, http.MethodPatch, item, cookie, `{"slug":"nightly","name":"Renamed","scheduleType":"interval","scheduleValue":"1h","timezone":"UTC"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update = %d %s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, s, http.MethodPost, item+"/mute", cookie, `{"minutes":30}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("mute = %d %s", rec.Code, rec.Body.String())
	}
	rec = get(t, s, item+"/checkins", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("check-ins = %d %s", rec.Code, rec.Body.String())
	}
	rec = postJSON(t, s, http.MethodDelete, item, cookie, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body.String())
	}
	rec = get(t, s, base, cookie)
	jsonUnmarshal(t, rec.Body.Bytes(), &list)
	if len(list) != 0 {
		t.Fatalf("list after delete = %+v", list)
	}
}

func TestProjectCronsAPIValidationAndAccess(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	member, _ := a.CreateUser("dev", "password123", auth.RoleMember)
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)
	p, _ := ps.Create("C", "c", "production", "go", 90)
	base := "/api/v1/projects/" + itoa(p.ID) + "/crons"

	if rec := postJSON(t, s, http.MethodPost, base, adminCookie, `{"slug":"","scheduleType":"interval","scheduleValue":"1h"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad create = %d, want 400", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPost, base, adminCookie, `{"slug":"x","scheduleType":"crontab","scheduleValue":"* * *"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad schedule = %d, want 400", rec.Code)
	}
	if rec := get(t, s, base, memberCookie); rec.Code != http.StatusNotFound {
		t.Fatalf("ungranted member list = %d, want 404", rec.Code)
	}
}
