package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

func TestForgeTemplateSettingsAPI(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	member, _ := a.CreateUser("dev", "password123", auth.RoleMember)
	if _, err := ps.Create("App", "app", "production", "go", 0); err != nil {
		t.Fatal(err)
	}
	adminCookie := sessionCookie(t, a, admin.ID)
	memberCookie := sessionCookie(t, a, member.ID)

	// An unconfigured template must serialize as []/{}, not null: the UI
	// iterates over labels and assignees right after loading settings.
	defaultRec := get(t, s, "/api/v1/settings", adminCookie)
	var defaults struct {
		ForgeTemplate struct {
			Labels      []string          `json:"labels"`
			AssigneeMap map[string]string `json:"assigneeMap"`
		} `json:"forgeTemplate"`
	}
	if err := json.Unmarshal(defaultRec.Body.Bytes(), &defaults); err != nil {
		t.Fatal(err)
	}
	if defaults.ForgeTemplate.Labels == nil || defaults.ForgeTemplate.AssigneeMap == nil {
		t.Fatalf("unconfigured forge template = %s, want empty arrays/objects", defaultRec.Body.String())
	}

	if rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/forge", memberCookie,
		`{"labels":["bug"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member forge settings = %d, want 403", rec.Code)
	}
	rec := postJSON(t, s, http.MethodPut, "/api/v1/settings/forge", adminCookie,
		`{"labels":["bug","auto"],"titlePrefix":"[Splat]","footer":"From Splat","assigneeMap":{"jane":"jane-gh"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save forge template = %d %s", rec.Code, rec.Body.String())
	}
	var settings struct {
		ForgeTemplate struct {
			Labels      []string          `json:"labels"`
			TitlePrefix string            `json:"titlePrefix"`
			Footer      string            `json:"footer"`
			AssigneeMap map[string]string `json:"assigneeMap"`
		} `json:"forgeTemplate"`
	}
	rec = get(t, s, "/api/v1/settings", adminCookie)
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	tpl := settings.ForgeTemplate
	if strings.Join(tpl.Labels, ",") != "bug,auto" || tpl.TitlePrefix != "[Splat]" ||
		tpl.Footer != "From Splat" || tpl.AssigneeMap["jane"] != "jane-gh" {
		t.Fatalf("settings template = %+v", tpl)
	}

	// Per-project overrides round-trip through the repo API.
	rec = postJSON(t, s, http.MethodPut, "/api/v1/projects/1/repo", adminCookie,
		`{"provider":"github","owner":"o","repo":"r","token":"tok","labels":["frontend"],"titlePrefix":"[Web]"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save repo = %d %s", rec.Code, rec.Body.String())
	}
	var repo struct {
		Labels      []string `json:"labels"`
		TitlePrefix string   `json:"titlePrefix"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &repo); err != nil {
		t.Fatal(err)
	}
	if strings.Join(repo.Labels, ",") != "frontend" || repo.TitlePrefix != "[Web]" {
		t.Fatalf("repo overrides = %+v", repo)
	}
}
