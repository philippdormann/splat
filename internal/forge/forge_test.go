package forge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestValidate(t *testing.T) {
	if err := (Config{Provider: "github", Owner: "o", Repo: "r", Token: "t"}).Validate(); err != nil {
		t.Fatalf("github default base: %v", err)
	}
	if err := (Config{Provider: "gitea", Owner: "o", Repo: "r", Token: "t"}).Validate(); err == nil {
		t.Fatal("gitea without base URL must fail")
	}
	if err := (Config{Provider: "nope", Owner: "o", Repo: "r", Token: "t"}).Validate(); err == nil {
		t.Fatal("unknown provider must fail")
	}
	if err := (Config{Provider: "github", Owner: "", Repo: "r", Token: "t"}).Validate(); err == nil {
		t.Fatal("missing owner must fail")
	}
	if err := (Config{Provider: "github", Owner: "o", Repo: "r", Token: ""}).Validate(); err == nil {
		t.Fatal("missing token must fail")
	}
}

// TestCreateIssuePerProvider drives the full client (paths, auth headers,
// payload keys, response parsing) against local stubs for all four
// providers.
func TestCreateIssuePerProvider(t *testing.T) {
	cases := []struct {
		provider   string
		pathSuffix string
		authHeader string
		authValue  string
		titleKey   string
		createBody string
		number     int64
		url        string
	}{
		{"github", "/repos/o/r/issues", "Authorization", "Bearer tok", "body",
			`{"number": 12, "html_url": "https://github.com/o/r/issues/12", "title": "Bug"}`,
			12, "https://github.com/o/r/issues/12"},
		{"gitlab", "/api/v4/projects/o/r/issues", "PRIVATE-TOKEN", "tok", "description",
			`{"iid": 7, "web_url": "https://gitlab.com/o/r/-/issues/7", "title": "Bug"}`,
			7, "https://gitlab.com/o/r/-/issues/7"},
		{"gitea", "/api/v1/repos/o/r/issues", "Authorization", "token tok", "body",
			`{"number": 3, "html_url": "https://git.example.com/o/r/issues/3", "title": "Bug"}`,
			3, "https://git.example.com/o/r/issues/3"},
		{"forgejo", "/api/v1/repos/o/r/issues", "Authorization", "token tok", "body",
			`{"number": 4, "html_url": "https://code.example.com/o/r/issues/4", "title": "Bug"}`,
			4, "https://code.example.com/o/r/issues/4"},
	}
	for _, tc := range cases {
		var gotAuth, gotTitle, gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/labels") {
				w.Write([]byte(`[]`))
				return
			}
			if !strings.HasSuffix(r.URL.Path, tc.pathSuffix) {
				t.Errorf("%s: path = %s", tc.provider, r.URL.Path)
			}
			gotAuth = r.Header.Get(tc.authHeader)
			var payload map[string]string
			json.NewDecoder(r.Body).Decode(&payload)
			gotTitle, gotBody = payload["title"], payload[tc.titleKey]
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(tc.createBody))
		}))
		cfg := Config{Provider: tc.provider, BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok"}
		created, err := NewClient().CreateIssue(context.Background(), cfg, "Bug", "boom")
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.provider, err)
		}
		if created.Number != tc.number || created.URL != tc.url {
			t.Fatalf("%s: created = %+v", tc.provider, created)
		}
		if gotAuth != tc.authValue || gotTitle != "Bug" || gotBody == "" {
			t.Fatalf("%s: auth=%q title=%q body=%q", tc.provider, gotAuth, gotTitle, gotBody)
		}
	}
}

func TestCreateIssueTemplateLabelsAndAssignee(t *testing.T) {
	var labelCreates []string
	var createdLabels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/labels"):
			// "bug" exists, "triage" must be created.
			w.Write([]byte(`[{"name":"bug"}]`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			var l struct {
				Name  string `json:"name"`
				Color string `json:"color"`
			}
			json.NewDecoder(r.Body).Decode(&l)
			labelCreates = append(labelCreates, l.Name)
			if l.Color == "" {
				t.Error("created label must have a color")
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues"):
			var payload map[string]any
			json.NewDecoder(r.Body).Decode(&payload)
			vals, _ := payload["labels"].([]any)
			for _, v := range vals {
				createdLabels = append(createdLabels, v.(string))
			}
			if payload["title"] != "[Splat] Crash" || payload["body"] != "boom\n\nFrom Splat" {
				t.Errorf("title/body = %v / %v", payload["title"], payload["body"])
			}
			assignees, _ := payload["assignees"].([]any)
			if len(assignees) != 1 || assignees[0] != "octocat" {
				t.Errorf("assignees = %v", payload["assignees"])
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"number":1,"html_url":"u","title":"[Splat] Crash"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg := Config{
		Provider: "github", BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok",
		TitlePrefix: "[Splat]", Footer: "From Splat",
		Labels: []string{"bug", "triage", "triage"}, Assignee: "octocat",
	}
	if _, err := NewClient().CreateIssue(context.Background(), cfg, "  Crash  ", "boom\n"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if len(labelCreates) != 1 || labelCreates[0] != "triage" {
		t.Fatalf("label creates = %v", labelCreates)
	}
	if strings.Join(createdLabels, ",") != "bug,triage" {
		t.Fatalf("issue labels = %v", createdLabels)
	}
}

func TestTruncateBody(t *testing.T) {
	body := "```text\n" + strings.Repeat("a", MaxBodyChars) + "\n```"
	got := TruncateBody(body)
	if len([]rune(got)) > MaxBodyChars {
		t.Fatalf("body length = %d", len([]rune(got)))
	}
	if !strings.Contains(got, "[truncated]") || strings.Count(got, "```")%2 != 0 {
		t.Fatalf("truncated body lost its marker or code fence: %q", got[len(got)-80:])
	}
	short := TruncateBody("short")
	if short != "short" {
		t.Fatalf("short body changed: %q", short)
	}
	// Multibyte characters must not be cut in half.
	long := strings.Repeat("ü", MaxBodyChars+10)
	if got := TruncateBody(long); !utf8.ValidString(got) {
		t.Fatal("truncated body is not valid UTF-8")
	}
}

func TestNormalizeLabels(t *testing.T) {
	got := NormalizeLabels([]string{" bug ", "", "bug", "triage"})
	if strings.Join(got, ",") != "bug,triage" {
		t.Fatalf("labels = %v", got)
	}
}

func TestCreateIssueErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"message": "Not Found"}`))
	}))
	defer srv.Close()
	cfg := Config{Provider: "github", BaseURL: srv.URL, Owner: "o", Repo: "missing", Token: "tok"}
	_, err := NewClient().CreateIssue(context.Background(), cfg, "Bug", "boom")
	if err == nil || !strings.Contains(err.Error(), "Not Found") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewClient().CreateIssue(context.Background(), cfg, "  ", "boom"); err == nil {
		t.Fatal("empty title must fail")
	}
}

// TestCloseIssuePerProvider drives closure against local stubs for all four
// providers: each has its own path, verb, auth header and state field.
func TestCloseIssuePerProvider(t *testing.T) {
	cases := []struct {
		provider   string
		number     int64
		method     string
		pathSuffix string
		authHeader string
		authValue  string
		stateKey   string
		stateValue string
	}{
		{"github", 12, http.MethodPatch, "/repos/o/r/issues/12", "Authorization", "Bearer tok", "state", "closed"},
		{"gitlab", 7, http.MethodPut, "/api/v4/projects/o/r/issues/7", "PRIVATE-TOKEN", "tok", "state_event", "close"},
		{"gitea", 3, http.MethodPatch, "/api/v1/repos/o/r/issues/3", "Authorization", "token tok", "state", "closed"},
		{"forgejo", 4, http.MethodPatch, "/api/v1/repos/o/r/issues/4", "Authorization", "token tok", "state", "closed"},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth, gotState string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				gotAuth = r.Header.Get(tc.authHeader)
				var payload map[string]string
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode payload: %v", err)
				}
				gotState = payload[tc.stateKey]
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			cfg := Config{Provider: tc.provider, BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok"}
			if err := NewClient().CloseIssue(context.Background(), cfg, tc.number); err != nil {
				t.Fatalf("close: %v", err)
			}
			if gotMethod != tc.method || gotPath != tc.pathSuffix {
				t.Fatalf("request = %s %s, want %s %s", gotMethod, gotPath, tc.method, tc.pathSuffix)
			}
			if gotAuth != tc.authValue || gotState != tc.stateValue {
				t.Fatalf("auth/state = %q / %q", gotAuth, gotState)
			}
		})
	}
}

func TestCloseIssueErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message": "Forbidden"}`))
	}))
	defer srv.Close()
	cfg := Config{Provider: "github", BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok"}
	if err := NewClient().CloseIssue(context.Background(), cfg, 12); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("forge error = %v", err)
	}
	if err := NewClient().CloseIssue(context.Background(), cfg, 0); err == nil {
		t.Fatal("zero issue number must fail")
	}
	if err := NewClient().CloseIssue(context.Background(), Config{}, 12); err == nil {
		t.Fatal("invalid config must fail")
	}
}

func TestCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/repos/o/r") {
			t.Errorf("check path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		w.Write([]byte(`{"full_name": "o/r"}`))
	}))
	defer srv.Close()
	cfg := Config{Provider: "github", BaseURL: srv.URL, Owner: "o", Repo: "r", Token: "tok"}
	if err := NewClient().Check(context.Background(), cfg); err != nil {
		t.Fatalf("check: %v", err)
	}
}
