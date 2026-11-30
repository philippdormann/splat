package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
)

type statusDetailsResponse struct {
	Issue struct {
		Status        string `json:"status"`
		StatusDetails struct {
			InNextRelease bool   `json:"inNextRelease"`
			InRelease     string `json:"inRelease"`
		} `json:"statusDetails"`
	} `json:"issue"`
}

func TestStatusDetailsJSONRoundTrip(t *testing.T) {
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("status-admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Status Project", "status-project", "production", "", 90)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	issue, err := s.Issues.Upsert(context.Background(), project.ID, "fp-status", "t", "T", "v", "c", "error", "production", "app@1.0.0", time.Now())
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	path := fmt.Sprintf("/api/v1/issues/%d", issue.Issue.ID)

	rec := postJSON(t, s, http.MethodPost, path+"/status", cookie,
		`{"status":"resolved","statusDetails":{"inNextRelease":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	rec = get(t, s, path, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail = %d, body %s", rec.Code, rec.Body.String())
	}
	var got statusDetailsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if got.Issue.Status != "resolved" || got.Issue.StatusDetails.InRelease != "app@1.0.0" {
		t.Fatalf("statusDetails = %+v", got.Issue)
	}

	second, err := s.Issues.Upsert(context.Background(), project.ID, "fp-status-2", "t", "T", "v", "c", "error", "production", "app@1.0.0", time.Now())
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	rec = postJSON(t, s, http.MethodPost, "/api/v1/issues/bulk", cookie,
		fmt.Sprintf(`{"ids":[%d,%d],"status":"resolved","statusDetails":{"inRelease":"app@3.0.0"}}`, issue.Issue.ID, second.Issue.ID))
	if rec.Code != http.StatusOK {
		t.Fatalf("bulk = %d, body %s", rec.Code, rec.Body.String())
	}
	for _, id := range []int64{issue.Issue.ID, second.Issue.ID} {
		stored, err := s.Issues.Get(id)
		if err != nil {
			t.Fatalf("get %d: %v", id, err)
		}
		if stored.ResolvedInRelease != "app@3.0.0" {
			t.Fatalf("issue %d pin = %q", id, stored.ResolvedInRelease)
		}
	}
}
