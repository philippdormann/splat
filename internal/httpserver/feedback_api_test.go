package httpserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

// Regression test for feedback ingestion going through the real router:
// the ingestion handler built in routes() must carry the Feedback store,
// or feedback envelope items are silently dropped and the project's
// feedback list stays empty forever.
func TestFeedbackIngestionThroughRouter(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, _ := a.CreateUser("admin", "password123", auth.RoleAdmin)
	cookie := sessionCookie(t, a, admin.ID)
	p, err := ps.Create("Feedback project", "feedback-project", "production", "javascript", 90)
	if err != nil {
		t.Fatal(err)
	}

	// Ingest a plain error event so the feedback can link to its issue.
	const errorEventID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if code, _ := postEnvelope(t, s, p.ID, p.PublicKey, errorEventID); code != http.StatusOK {
		t.Fatalf("event envelope = %d", code)
	}
	rec := get(t, s, "/api/v1/issues?project="+itoa(p.ID), cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("issues = %d %s", rec.Code, rec.Body.String())
	}
	var issuesDoc struct {
		Issues []struct {
			ID int64 `json:"id"`
		} `json:"issues"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &issuesDoc)
	if len(issuesDoc.Issues) != 1 {
		t.Fatalf("issues = %s", rec.Body.String())
	}
	issueID := issuesDoc.Issues[0].ID

	// Feedback widget submission through the real envelope route.
	feedbackBody := `{"event_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","event_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
{"type":"feedback"}
{"event_id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","environment":"production","platform":"javascript","contexts":{"feedback":{"name":"Maya R.","email":"maya@example.com","message":"Widget broke","url":"https://example.com/checkout/","associated_event_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}
`
	req := httptest.NewRequest(http.MethodPost, "/api/"+itoa(p.ID)+"/envelope/", strings.NewReader(feedbackBody))
	req.Header.Set("X-Sentry-Auth", "Sentry sentry_version=7, sentry_key="+p.PublicKey)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("feedback envelope = %d %s", rec.Code, rec.Body.String())
	}

	rec = get(t, s, "/api/v1/projects/"+itoa(p.ID)+"/feedback", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("feedback list = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"associatedIssueId":`+itoa(issueID)) {
		t.Fatalf("feedback list missing linked issue %d: %s", issueID, rec.Body.String())
	}
	var doc struct {
		Items []struct {
			Name              string `json:"name"`
			Email             string `json:"email"`
			Message           string `json:"message"`
			URL               string `json:"url"`
			Environment       string `json:"environment"`
			AssociatedIssueID int64  `json:"associatedIssueId"`
		} `json:"items"`
	}
	jsonUnmarshal(t, rec.Body.Bytes(), &doc)
	if len(doc.Items) != 1 {
		t.Fatalf("items = %+v", doc.Items)
	}
	it := doc.Items[0]
	if it.Name != "Maya R." || it.Email != "maya@example.com" || it.Message != "Widget broke" ||
		it.URL != "https://example.com/checkout/" || it.Environment != "production" ||
		it.AssociatedIssueID != issueID {
		t.Fatalf("item = %+v, want issue %d", it, issueID)
	}
}
