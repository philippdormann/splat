// Package forge links a project to its code repository and works with
// issues there: it creates external issues from Splat issues, closes them
// again when the Splat issue is resolved, and checks the connection,
// against four providers - GitHub, GitLab, Gitea, and Forgejo (which
// speaks Gitea's API).
//
// Only issue creation and closure are implemented, deliberately: this is
// the "file this bug where the code lives" bridge, not a git client.
// Tokens are stored alongside the repo config (see internal/database
// migrations) and masked in the API; custom base URLs pass the same SSRF
// validation as webhook URLs since a token-bearing request goes to them.
package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	ProviderGitHub  = "github"
	ProviderGitLab  = "gitlab"
	ProviderGitea   = "gitea"
	ProviderForgejo = "forgejo"

	// MaxBodyChars is GitHub's issue-body limit (65536 characters). Bodies
	// are measured in runes here; a code point that needs multiple UTF-16
	// units is unlikely to matter at this size, but truncation is always
	// rune-safe so a multibyte character is never cut in half.
	MaxBodyChars = 65536

	// maxLabels bounds the work done by ensureLabels on a misconfigured
	// template: a handful is plenty for real issue routing.
	maxLabels = 100
)

// ValidProvider reports whether p names a supported forge.
func ValidProvider(p string) bool {
	switch p {
	case ProviderGitHub, ProviderGitLab, ProviderGitea, ProviderForgejo:
		return true
	}
	return false
}

// DefaultBaseURL is the public API root used when no custom base URL is
// configured. Gitea/Forgejo are self-hosted by definition, so they have
// no default and require one.
func DefaultBaseURL(provider string) string {
	switch provider {
	case ProviderGitHub:
		return "https://api.github.com"
	case ProviderGitLab:
		return "https://gitlab.com"
	default:
		return ""
	}
}

// Config is one project's linked repository, with the effective issue
// template already merged (see repolink.Store.Config).
type Config struct {
	Provider string
	BaseURL  string // blank = provider default
	Owner    string
	Repo     string
	Token    string

	Labels      []string // attached to every created issue; created on the forge when missing
	TitlePrefix string   // prepended to every created issue title
	Footer      string   // appended to every created issue body
	Assignee    string   // forge login to assign, blank when the Splat assignee is unknown
}

// NormalizeLabels trims, deduplicates and bounds a label list. Both the
// instance template and per-project overrides go through it so an empty or
// duplicated entry never reaches a forge API.
func NormalizeLabels(labels []string) []string {
	out := make([]string, 0, len(labels))
	seen := make(map[string]bool, len(labels))
	for _, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" || seen[label] || len(out) >= maxLabels {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

// RepoSlug renders "owner/repo" for display.
func (c Config) RepoSlug() string { return c.Owner + "/" + c.Repo }

// baseURL resolves the effective API root. Custom hosts are validated
// against SSRF at save time (see the repo API: webhooks.ValidateURL),
// not here - mirroring how webhook delivery works: validate once when an
// admin pastes the URL, then call it on every use.
func (c Config) baseURL() (string, error) {
	base := strings.TrimSuffix(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL(c.Provider)
	}
	if base == "" {
		return "", fmt.Errorf("a base URL is required for %s (self-hosted)", c.Provider)
	}
	return base, nil
}

// Validate reports whether the config is complete enough to attempt API
// calls. It does not touch the network; use Check for that.
func (c Config) Validate() error {
	if !ValidProvider(c.Provider) {
		return fmt.Errorf("unknown provider %q (want github, gitlab, gitea or forgejo)", c.Provider)
	}
	if strings.TrimSpace(c.Owner) == "" || strings.TrimSpace(c.Repo) == "" {
		return fmt.Errorf("owner and repo are required")
	}
	if strings.TrimSpace(c.Token) == "" {
		return fmt.Errorf("an API token is required")
	}
	_, err := c.baseURL()
	return err
}

// Client posts to forge APIs with a bounded timeout.
type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{
		Timeout: 15 * time.Second,
		// Refuse to follow redirects: a validated base URL could otherwise
		// redirect into private/internal space (SSRF).
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// CreatedIssue is what came back from the forge.
type CreatedIssue struct {
	Number int64
	URL    string
	Title  string
}

func (c *Client) do(ctx context.Context, method, url, tokenHeader, token string, payload any) ([]byte, int, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set(tokenHeader, token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("forge request: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return b, resp.StatusCode, nil
}

// apiError extracts the forge's own error message (all four providers
// return a JSON "message" on failure) for display.
func apiError(provider string, status int, body []byte) error {
	var parsed struct {
		Message any `json:"message"`
	}
	msg := ""
	if json.Unmarshal(body, &parsed) == nil {
		switch m := parsed.Message.(type) {
		case string:
			msg = m
		case []any:
			// GitLab validation errors come back as {message: {field: [...]}}.
			b, _ := json.Marshal(m)
			msg = string(b)
		case map[string]any:
			b, _ := json.Marshal(m)
			msg = string(b)
		}
	}
	msg = strings.TrimSpace(msg)
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("%s API error %d: %s", provider, status, msg)
}

// TruncateBody caps a description at GitHub's body limit. It cuts on rune
// boundaries, closes a code fence left open by the cut, and marks the loss
// so a reader knows the exception dump was clipped.
func TruncateBody(body string) string {
	runes := []rune(body)
	if len(runes) <= MaxBodyChars {
		return body
	}
	const marker = "\n\n… [truncated]"
	reserve := len([]rune(marker)) + 8 // room for a closing fence
	cut := MaxBodyChars - reserve
	prefix := string(runes[:cut])
	if strings.Count(prefix, "```")%2 == 1 {
		prefix += "\n```"
	}
	return prefix + marker
}

// templateTitle/templateBody apply the effective template. A project that
// overrides prefix/footer replaces the instance value; blank means inherit.
func templateTitle(cfg Config, title string) string {
	title = strings.TrimSpace(title)
	if prefix := strings.TrimSpace(cfg.TitlePrefix); prefix != "" {
		title = strings.TrimSpace(prefix + " " + title)
	}
	return title
}

func templateBody(cfg Config, body string) string {
	body = strings.TrimRight(body, "\n")
	if footer := strings.TrimSpace(cfg.Footer); footer != "" {
		body = body + "\n\n" + footer
	}
	return TruncateBody(body)
}

// CreateIssue opens an issue on the linked repository and returns its
// number and web URL.
func (c *Client) CreateIssue(ctx context.Context, cfg Config, title, body string) (CreatedIssue, error) {
	if err := cfg.Validate(); err != nil {
		return CreatedIssue{}, err
	}
	title = templateTitle(cfg, title)
	if title == "" {
		return CreatedIssue{}, fmt.Errorf("title is required")
	}
	body = templateBody(cfg, body)
	base, _ := cfg.baseURL()
	labels := NormalizeLabels(cfg.Labels)
	switch cfg.Provider {
	case ProviderGitHub:
		// GitHub ignores unknown label names on issue creation, so create
		// missing ones first (best-effort: a label failure must not block
		// filing the issue itself).
		_ = c.ensureLabels(ctx, base, cfg, labels)
		endpoint := base + "/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo) + "/issues"
		payload := map[string]any{"title": title, "body": body}
		if len(labels) > 0 {
			payload["labels"] = labels
		}
		if login := strings.TrimSpace(cfg.Assignee); login != "" {
			payload["assignees"] = []string{login}
		}
		respBody, status, err := c.do(ctx, http.MethodPost, endpoint, "Authorization", "Bearer "+cfg.Token, payload)
		if err != nil {
			return CreatedIssue{}, err
		}
		if status < 200 || status >= 300 {
			return CreatedIssue{}, apiError("GitHub", status, respBody)
		}
		var out struct {
			Number  int64  `json:"number"`
			HTMLURL string `json:"html_url"`
			Title   string `json:"title"`
		}
		if err := json.Unmarshal(respBody, &out); err != nil {
			return CreatedIssue{}, fmt.Errorf("decode GitHub response: %w", err)
		}
		return CreatedIssue{Number: out.Number, URL: out.HTMLURL, Title: out.Title}, nil
	case ProviderGitLab:
		endpoint := base + "/api/v4/projects/" + url.PathEscape(cfg.Owner+"/"+cfg.Repo) + "/issues"
		// GitLab creates labels referenced by name on issue creation, so no
		// separate ensure step is needed here.
		payload := map[string]string{"title": title, "description": body}
		if len(labels) > 0 {
			payload["labels"] = strings.Join(labels, ",")
		}
		respBody, status, err := c.do(ctx, http.MethodPost, endpoint, "PRIVATE-TOKEN", cfg.Token, payload)
		if err != nil {
			return CreatedIssue{}, err
		}
		if status < 200 || status >= 300 {
			return CreatedIssue{}, apiError("GitLab", status, respBody)
		}
		var out struct {
			IID    int64  `json:"iid"`
			WebURL string `json:"web_url"`
			Title  string `json:"title"`
		}
		if err := json.Unmarshal(respBody, &out); err != nil {
			return CreatedIssue{}, fmt.Errorf("decode GitLab response: %w", err)
		}
		return CreatedIssue{Number: out.IID, URL: out.WebURL, Title: out.Title}, nil
	case ProviderGitea, ProviderForgejo:
		name := "Gitea"
		if cfg.Provider == ProviderForgejo {
			name = "Forgejo"
		}
		endpoint := base + "/api/v1/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo) + "/issues"
		payload := map[string]any{"title": title, "body": body}
		if len(labels) > 0 {
			payload["labels"] = labels // Gitea/Forgejo accept label names here
		}
		respBody, status, err := c.do(ctx, http.MethodPost, endpoint, "Authorization", "token "+cfg.Token, payload)
		if err != nil {
			return CreatedIssue{}, err
		}
		if status < 200 || status >= 300 {
			return CreatedIssue{}, apiError(name, status, respBody)
		}
		var out struct {
			Number  int64  `json:"number"`
			HTMLURL string `json:"html_url"`
			Title   string `json:"title"`
		}
		if err := json.Unmarshal(respBody, &out); err != nil {
			return CreatedIssue{}, fmt.Errorf("decode %s response: %w", name, err)
		}
		return CreatedIssue{Number: out.Number, URL: out.HTMLURL, Title: out.Title}, nil
	default:
		return CreatedIssue{}, fmt.Errorf("unknown provider %q", cfg.Provider)
	}
}

// CloseIssue closes an external issue by its number. All four providers
// treat closing an already-closed issue as a no-op, so callers may safely
// retry after a network failure. The number belongs to the repository in
// cfg; callers get it from the stored external-issue link.
func (c *Client) CloseIssue(ctx context.Context, cfg Config, number int64) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if number <= 0 {
		return fmt.Errorf("invalid issue number %d", number)
	}
	base, _ := cfg.baseURL()
	n := strconv.FormatInt(number, 10)
	var endpoint, method, tokenHeader, token string
	var payload map[string]string
	var name string
	switch cfg.Provider {
	case ProviderGitHub:
		name = "GitHub"
		endpoint = base + "/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo) + "/issues/" + n
		method, tokenHeader, token = http.MethodPatch, "Authorization", "Bearer "+cfg.Token
		payload = map[string]string{"state": "closed"}
	case ProviderGitLab:
		name = "GitLab"
		endpoint = base + "/api/v4/projects/" + url.PathEscape(cfg.Owner+"/"+cfg.Repo) + "/issues/" + n
		method, tokenHeader, token = http.MethodPut, "PRIVATE-TOKEN", cfg.Token
		payload = map[string]string{"state_event": "close"}
	case ProviderGitea, ProviderForgejo:
		name = "Gitea"
		if cfg.Provider == ProviderForgejo {
			name = "Forgejo"
		}
		endpoint = base + "/api/v1/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo) + "/issues/" + n
		method, tokenHeader, token = http.MethodPatch, "Authorization", "token "+cfg.Token
		payload = map[string]string{"state": "closed"}
	default:
		return fmt.Errorf("unknown provider %q", cfg.Provider)
	}
	respBody, status, err := c.do(ctx, method, endpoint, tokenHeader, token, payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiError(name, status, respBody)
	}
	return nil
}

// ensureLabels creates labels that are missing from a GitHub repository.
// Listing stops after a few pages (more than enough for a label vocabulary)
// and a 409/422 on creation means a concurrent request won the race.
func (c *Client) ensureLabels(ctx context.Context, base string, cfg Config, labels []string) error {
	existing := make(map[string]bool, len(labels))
	repoPath := "/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo)
	for page := 1; page <= 5; page++ {
		endpoint := fmt.Sprintf("%s%s/labels?per_page=100&page=%d", base, repoPath, page)
		b, status, err := c.do(ctx, http.MethodGet, endpoint, "Authorization", "Bearer "+cfg.Token, nil)
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return apiError("GitHub", status, b)
		}
		var got []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			return fmt.Errorf("decode GitHub labels: %w", err)
		}
		for _, l := range got {
			existing[l.Name] = true
		}
		if len(got) < 100 {
			break
		}
	}
	for _, name := range labels {
		if existing[name] {
			continue
		}
		b, status, err := c.do(ctx, http.MethodPost, base+repoPath+"/labels", "Authorization", "Bearer "+cfg.Token,
			map[string]string{"name": name, "color": "ededed"})
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 || status == http.StatusConflict || status == http.StatusUnprocessableEntity {
			continue
		}
		return apiError("GitHub", status, b)
	}
	return nil
}

// Check verifies the repo exists and the token can read it, without
// creating anything. Used by the "test connection" button.
func (c *Client) Check(ctx context.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	base, _ := cfg.baseURL()
	var endpoint, tokenHeader, token string
	switch cfg.Provider {
	case ProviderGitHub:
		endpoint = base + "/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo)
		tokenHeader, token = "Authorization", "Bearer "+cfg.Token
	case ProviderGitLab:
		endpoint = base + "/api/v4/projects/" + url.PathEscape(cfg.Owner+"/"+cfg.Repo)
		tokenHeader, token = "PRIVATE-TOKEN", cfg.Token
	case ProviderGitea, ProviderForgejo:
		endpoint = base + "/api/v1/repos/" + url.PathEscape(cfg.Owner) + "/" + url.PathEscape(cfg.Repo)
		tokenHeader, token = "Authorization", "token "+cfg.Token
	default:
		return fmt.Errorf("unknown provider %q", cfg.Provider)
	}
	respBody, status, err := c.do(ctx, http.MethodGet, endpoint, tokenHeader, token, nil)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiError(cfg.Provider, status, respBody)
	}
	return nil
}
