package httpserver

import (
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/notifications"
)

func TestIntegrationJSONMasksWebhookURLAndScrubsFailure(t *testing.T) {
	const hookURL = "https://hooks.slack.com/services/T000/B000/secret-path-token"
	in := notifications.Integration{
		Provider:    "slack",
		Credentials: map[string]any{"url": hookURL},
		LastFailure: "webhook request: Post " + hookURL + ": dial tcp: refused",
	}
	out := integrationJSON(in)
	url, _ := out["credentials"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(url, "https://hooks.slack.com/") || strings.Contains(url, "secret-path-token") {
		t.Fatalf("url not masked: %q", url)
	}
	lf, _ := out["lastFailure"].(string)
	if strings.Contains(lf, "secret-path-token") || !strings.Contains(lf, "[redacted]") {
		t.Fatalf("lastFailure not scrubbed: %q", lf)
	}
}

func TestMergeCredentialsKeepsStoredURLOnMask(t *testing.T) {
	const hookURL = "https://hooks.slack.com/services/T000/B000/secret-path-token"
	stored := map[string]any{"url": hookURL}
	merged, err := mergeCredentials("slack", map[string]any{"url": maskURL(hookURL)}, stored)
	if err != nil {
		t.Fatal(err)
	}
	if merged["url"] != hookURL {
		t.Fatalf("masked url must keep stored value, got %v", merged["url"])
	}
	if _, err := mergeCredentials("slack", map[string]any{"url": maskURL(hookURL)}, nil); err == nil {
		t.Fatal("mask with nothing stored must be rejected")
	}
}
