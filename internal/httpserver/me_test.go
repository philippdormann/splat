package httpserver

import (
	"net/http"
	"testing"

	"github.com/philippdormann/splat/internal/auth"
)

type meResponse struct {
	Authenticated bool  `json:"authenticated"`
	Clock24h      *bool `json:"clock24h"`
}

func TestMeClock24hRoundTrip(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	u, err := a.CreateUser("clockuser", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, u.ID)

	// Fresh users have no explicit preference: the SPA derives it from locale.
	var me meResponse
	jsonBody(t, get(t, s, "/api/v1/me", cookie).Body.Bytes(), &me)
	if !me.Authenticated || me.Clock24h != nil {
		t.Fatalf("initial me = %+v, want authenticated with null clock24h", me)
	}

	for _, tc := range []struct {
		body string
		want *bool
	}{
		{`{"clock24h":true}`, boolPtr(true)},
		{`{"clock24h":false}`, boolPtr(false)},
		{`{"clock24h":null}`, nil},
	} {
		rec := postJSON(t, s, http.MethodPatch, "/api/v1/me", cookie, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s", tc.body, rec.Code, rec.Body.String())
		}
		var saved meResponse
		jsonBody(t, rec.Body.Bytes(), &saved)
		if !boolPtrEqual(saved.Clock24h, tc.want) {
			t.Fatalf("PATCH %s returned clock24h = %v, want %v", tc.body, saved.Clock24h, tc.want)
		}
		// The value must persist, not just be echoed in the write response.
		jsonBody(t, get(t, s, "/api/v1/me", cookie).Body.Bytes(), &saved)
		if !boolPtrEqual(saved.Clock24h, tc.want) {
			t.Fatalf("GET after PATCH %s = %v, want %v", tc.body, saved.Clock24h, tc.want)
		}
	}

	// Omitting the field is a no-op, not an implicit reset.
	postJSON(t, s, http.MethodPatch, "/api/v1/me", cookie, `{"clock24h":true}`)
	rec := postJSON(t, s, http.MethodPatch, "/api/v1/me", cookie, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH {} = %d %s", rec.Code, rec.Body.String())
	}
	jsonBody(t, get(t, s, "/api/v1/me", cookie).Body.Bytes(), &me)
	if !boolPtrEqual(me.Clock24h, boolPtr(true)) {
		t.Fatalf("clock24h after empty PATCH = %v, want true", me.Clock24h)
	}
}

func TestMeUpdateRequiresSessionAndValidInput(t *testing.T) {
	s, a, _, _ := fullTestServer(t)
	u, err := a.CreateUser("clockuser2", "password123", auth.RoleMember)
	if err != nil {
		t.Fatal(err)
	}
	cookie := sessionCookie(t, a, u.ID)

	if rec := postJSON(t, s, http.MethodPatch, "/api/v1/me", "", `{"clock24h":true}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("PATCH without session = %d, want 401", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPatch, "/api/v1/me", cookie, `{`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH invalid JSON = %d, want 400", rec.Code)
	}
	if rec := postJSON(t, s, http.MethodPatch, "/api/v1/me", cookie, `{"clock24h":"yes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH non-boolean = %d, want 400", rec.Code)
	}
	// A rejected write must not change the stored value.
	var me meResponse
	jsonBody(t, get(t, s, "/api/v1/me", cookie).Body.Bytes(), &me)
	if me.Clock24h != nil {
		t.Fatalf("clock24h after rejected writes = %v, want null", me.Clock24h)
	}
}

func boolPtr(v bool) *bool { return &v }

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
