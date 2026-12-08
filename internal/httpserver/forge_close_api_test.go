package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/issues"
)

type closerStub struct {
	singles []int64
	batches [][]int64
	err     error
}

func (c *closerStub) EnqueueIssue(_ context.Context, id int64) error {
	c.singles = append(c.singles, id)
	return c.err
}

func (c *closerStub) EnqueueIssues(_ context.Context, ids []int64) error {
	c.batches = append(c.batches, append([]int64(nil), ids...))
	return c.err
}

func closeTestSetup(t *testing.T) (*Server, string, []int64, *closerStub) {
	t.Helper()
	s, a, _, ps := fullTestServer(t)
	admin, err := a.CreateUser("close-admin", "password123", auth.RoleAdmin)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	cookie := sessionCookie(t, a, admin.ID)
	project, err := ps.Create("Close Project", "close-project", "production", "", 0)
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	ids := make([]int64, 0, 3)
	for _, fp := range []string{"close-1", "close-2", "close-3"} {
		res, err := s.Issues.Upsert(context.Background(), project.ID, fp, "t", "T", "v", "c", "error", "production", "", time.Now())
		if err != nil {
			t.Fatalf("upsert: %v", err)
		}
		ids = append(ids, res.Issue.ID)
	}
	closer := &closerStub{}
	s.Closer = closer
	return s, cookie, ids, closer
}

func TestResolveEnqueuesExternalClose(t *testing.T) {
	s, cookie, ids, closer := closeTestSetup(t)

	rec := postJSON(t, s, http.MethodPost,
		fmt.Sprintf("/api/v1/issues/%d/status", ids[0]), cookie, `{"status":"resolved"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve = %d %s", rec.Code, rec.Body.String())
	}
	if len(closer.batches) != 1 || len(closer.batches[0]) != 1 || closer.batches[0][0] != ids[0] {
		t.Fatalf("enqueued = %v, want [[%d]]", closer.batches, ids[0])
	}

	// Release-pinned resolves count as resolutions too.
	rec = postJSON(t, s, http.MethodPost,
		fmt.Sprintf("/api/v1/issues/%d/status", ids[1]), cookie, `{"status":"resolved","statusDetails":{"inNextRelease":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve in release = %d %s", rec.Code, rec.Body.String())
	}
	if len(closer.batches) != 2 || closer.batches[1][0] != ids[1] {
		t.Fatalf("enqueued = %v, want a second job", closer.batches)
	}

	before := len(closer.batches)
	for _, status := range []string{"ignored", "unresolved", "muted"} {
		rec = postJSON(t, s, http.MethodPost,
			fmt.Sprintf("/api/v1/issues/%d/status", ids[2]), cookie, fmt.Sprintf(`{"status":%q}`, status))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", status, rec.Code, rec.Body.String())
		}
	}
	if len(closer.batches) != before {
		t.Fatalf("non-resolve statuses must not enqueue: %v", closer.batches)
	}
}

func TestBulkResolveEnqueuesExternalCloseBestEffort(t *testing.T) {
	s, cookie, ids, closer := closeTestSetup(t)
	closer.err = errors.New("queue unavailable")

	body := fmt.Sprintf(`{"ids":[%d,%d],"status":"resolved"}`, ids[0], ids[1])
	if rec := postJSON(t, s, http.MethodPost, "/api/v1/issues/bulk", cookie, body); rec.Code != http.StatusOK {
		t.Fatalf("bulk resolve = %d %s", rec.Code, rec.Body.String())
	}
	if len(closer.batches) != 1 || len(closer.batches[0]) != 2 {
		t.Fatalf("enqueued = %v, want one batch of two", closer.batches)
	}
	for _, id := range ids[:2] {
		got, err := s.Issues.Get(id)
		if err != nil || got.Status != issues.StatusResolved {
			t.Fatalf("issue %d = %v, %v; want resolved", id, got, err)
		}
	}

	before := len(closer.batches)
	body = fmt.Sprintf(`{"ids":[%d],"status":"ignored"}`, ids[2])
	if rec := postJSON(t, s, http.MethodPost, "/api/v1/issues/bulk", cookie, body); rec.Code != http.StatusOK {
		t.Fatalf("bulk ignore = %d %s", rec.Code, rec.Body.String())
	}
	if len(closer.batches) != before {
		t.Fatalf("non-resolve bulk must not enqueue: %v", closer.batches)
	}
}
