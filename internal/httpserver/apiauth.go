package httpserver

import (
	"net/http"
	"slices"

	"github.com/philippdormann/splat/internal/apikeys"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/mcp"
)

// apiAuth is the resolved caller of a management-API request: either a
// session cookie (a user with an instance role), a Bearer API key, or a
// Bearer token from a browser-approved MCP connection. Session wins when
// multiple credentials are present.
type apiAuth struct {
	admin            bool // instance admin: bypasses every access check
	userID           int64
	key              *apikeys.Key
	mcp              bool               // browser-approved assistant token, not a session
	mcpScopes        []string           // delegated scopes, checked even for admins
	mcpProjectIDs    []int64            // nil = all projects the user may access
	mcpProjectScopes map[int64][]string // per-project scope overrides
}

func (s *Server) authenticate(r *http.Request) apiAuth {
	if s.Auth != nil {
		if userID, ok := s.Auth.ValidateSession(auth.SessionTokenFromRequest(r)); ok {
			return apiAuth{admin: s.Auth.RoleOf(userID) == auth.RoleAdmin, userID: userID}
		}
	}
	return s.authenticateBearer(r)
}

// authenticateBearer resolves a Bearer credential without consulting the
// session cookie. /mcp is a machine-to-machine endpoint and must follow
// the presented token's identity even if a browser cookie happens to be
// attached to the request.
func (s *Server) authenticateBearer(r *http.Request) apiAuth {
	secret := apikeys.BearerToken(r)
	if secret == "" {
		return apiAuth{}
	}
	if s.APIKeys != nil {
		if k, err := s.APIKeys.Validate(secret); err == nil {
			s.APIKeys.TouchLastUsed(k.ID)
			return apiAuth{key: &k}
		}
	}
	if s.MCP != nil {
		if c, err := s.MCP.Validate(secret); err == nil {
			s.MCP.TouchLastUsed(c.ID)
			projectScopes := make(map[int64][]string, len(c.ProjectScopes))
			for _, ps := range c.ProjectScopes {
				projectScopes[ps.ProjectID] = ps.Scopes
			}
			a := apiAuth{userID: c.UserID, mcp: true, mcpScopes: c.Scopes, mcpProjectIDs: c.ProjectIDs, mcpProjectScopes: projectScopes}
			if s.Auth != nil {
				a.admin = s.Auth.RoleOf(c.UserID) == auth.RoleAdmin
			}
			return a
		}
	}
	return apiAuth{}
}

// ok reports any recognized credential (scope checks happen per endpoint).
func (a apiAuth) ok() bool { return a.admin || a.userID != 0 || a.key != nil }

// scopeAllows reports whether a scope set covers need. Write implies read:
// an assistant allowed to change data must be able to see what it changes.
func scopeAllows(scopes []string, need string) bool {
	for _, scope := range scopes {
		if scope == need || (need == mcp.ScopeRead && scope == mcp.ScopeWrite) {
			return true
		}
	}
	return false
}

// mcpProjectAllows reports whether the assistant token may use project id
// with the needed scope. A per-project override replaces the global scopes
// for that project; projects without one inherit them.
func (a apiAuth) mcpProjectAllows(id int64, need string) bool {
	if scopes, ok := a.mcpProjectScopes[id]; ok {
		return scopeAllows(scopes, need)
	}
	return scopeAllows(a.mcpScopes, need)
}

// canRead reports whether the caller may read somewhere. For assistant
// tokens a per-project grant counts; the project itself is checked later.
func (a apiAuth) canRead() bool {
	if a.mcp {
		if scopeAllows(a.mcpScopes, mcp.ScopeRead) {
			return true
		}
		for _, scopes := range a.mcpProjectScopes {
			if scopeAllows(scopes, mcp.ScopeRead) {
				return true
			}
		}
		return false
	}
	return a.admin || a.userID != 0 || (a.key != nil && a.key.HasScope(apikeys.ScopeRead))
}

func (a apiAuth) canWrite() bool {
	if a.mcp {
		if scopeAllows(a.mcpScopes, mcp.ScopeWrite) {
			return true
		}
		for _, scopes := range a.mcpProjectScopes {
			if scopeAllows(scopes, mcp.ScopeWrite) {
				return true
			}
		}
		return false
	}
	return a.admin || a.userID != 0 || (a.key != nil && a.key.HasScope(apikeys.ScopeWrite))
}

// inProject reports whether a Bearer key may touch project id (session
// callers use canAccessProject, which additionally consults team grants).
func (a apiAuth) inProject(id int64) bool {
	if a.admin || a.key == nil {
		return a.admin
	}
	return !a.key.ProjectID.Valid || a.key.ProjectID.Int64 == id
}

// canAccessProject reports whether the caller may touch project id:
// admins go everywhere, Bearer keys stay inside their binding, and member
// sessions need a direct grant or a team grant (see internal/teams).
func (s *Server) canAccessProject(r *http.Request, id int64) bool {
	a := s.authenticate(r)
	if a.mcp {
		if len(a.mcpProjectIDs) > 0 && !slices.Contains(a.mcpProjectIDs, id) {
			return false
		}
		need := mcp.ScopeRead
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			need = mcp.ScopeWrite
		}
		if !a.mcpProjectAllows(id, need) {
			return false
		}
		if a.admin {
			return true
		}
		if a.userID == 0 || s.Teams == nil {
			return false
		}
		ok, err := s.Teams.CanAccess(a.userID, id)
		return err == nil && ok
	}
	if a.admin {
		return true
	}
	if a.key != nil {
		return a.inProject(id)
	}
	if a.userID == 0 || s.Teams == nil {
		return false
	}
	ok, err := s.Teams.CanAccess(a.userID, id)
	return err == nil && ok
}

// accessScope returns the project ids the caller may touch, or nil when
// the caller is unscoped (admin or instance-wide Bearer key). A
// project-bound Bearer key is scoped to its project. The second return is
// false when a member has no grants at all, letting list endpoints return
// empty instead of leaking.
func (s *Server) accessScope(r *http.Request) ([]int64, bool) {
	a := s.authenticate(r)
	if a.key != nil {
		if a.key.ProjectID.Valid {
			return []int64{a.key.ProjectID.Int64}, true
		}
		return nil, true
	}
	if a.mcp {
		if a.admin {
			if len(a.mcpProjectIDs) > 0 {
				return a.mcpProjectIDs, true
			}
			return nil, true
		}
		if a.userID == 0 {
			return nil, false
		}
		if s.Teams == nil {
			if len(a.mcpProjectIDs) > 0 {
				return a.mcpProjectIDs, true
			}
			return nil, true
		}
		userIDs, err := s.Teams.AccessibleProjects(a.userID)
		if err != nil {
			return nil, false
		}
		if len(a.mcpProjectIDs) == 0 {
			return userIDs, true
		}
		set := map[int64]bool{}
		for _, id := range userIDs {
			set[id] = true
		}
		out := []int64{}
		for _, id := range a.mcpProjectIDs {
			if set[id] {
				out = append(out, id)
			}
		}
		return out, true
	}
	if a.admin {
		return nil, true
	}
	if a.userID == 0 {
		return nil, false
	}
	if s.Teams == nil {
		// No RBAC store wired (tests): legacy single-admin behaviour.
		return nil, true
	}
	ids, err := s.Teams.AccessibleProjects(a.userID)
	if err != nil {
		return nil, false
	}
	return ids, true
}

// instanceOnly reports whether the caller may touch instance-level
// concerns (settings, rules, storage, key management, project
// create/delete/rotate): admin sessions only. Project-bound keys are
// confined to their project's data no matter their scopes.
func (a apiAuth) instanceOnly() bool {
	// Delegated assistant tokens stay in project data, even when the
	// approving user is an admin: settings stay a browser/API-key action.
	if a.mcp {
		return false
	}
	if a.admin {
		return true
	}
	return a.key != nil && !a.key.ProjectID.Valid
}

// sessionUser resolves a browser session, ignoring Bearer credentials.
func (s *Server) sessionUser(r *http.Request) (int64, bool) {
	if s.Auth == nil {
		return 0, false
	}
	return s.Auth.ValidateSession(auth.SessionTokenFromRequest(r))
}

// requireSession restricts an endpoint to signed-in browser users. Used
// for approving and disconnecting assistants: an automation token must
// never be able to mint another delegated credential.
func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.sessionUser(r); !ok {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAPIAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authenticate(r).ok() {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

// requireScope enforces read (GET/HEAD) vs write (everything else) API-key
// scopes on top of requireAPIAuth. Session callers bypass it.
func (s *Server) requireScope(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAPIAuth(func(w http.ResponseWriter, r *http.Request) {
		a := s.authenticate(r)
		// Viewers are read-only however they authenticate: as a session
		// user, or through an assistant token belonging to a viewer.
		// Assistant tokens replay through here, so this also gates MCP
		// write tools for viewer-owned connections.
		if !a.admin && a.userID != 0 && s.Auth != nil &&
			s.Auth.RoleOf(a.userID) == auth.RoleViewer &&
			r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeAPIError(w, http.StatusForbidden, "viewers are read-only")
			return
		}
		if !a.mcp && (a.admin || a.userID != 0) {
			next(w, r)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if !a.canRead() {
				writeAPIError(w, http.StatusForbidden, "key lacks read scope")
				return
			}
		} else if !a.canWrite() {
			writeAPIError(w, http.StatusForbidden, "key lacks write scope")
			return
		}
		next(w, r)
	})
}

// requireInstance restricts an endpoint to the admin session plus unbound
// keys (scope already enforced by requireScope): project-bound keys are
// confined to their project's data.
func (s *Server) requireInstance(next http.HandlerFunc) http.HandlerFunc {
	return s.requireScope(func(w http.ResponseWriter, r *http.Request) {
		a := s.authenticate(r)
		if !a.mcp && (a.admin || a.instanceOnly()) {
			next(w, r)
			return
		}
		writeAPIError(w, http.StatusForbidden, "instance settings require an admin")
	})
}

// requireAdmin restricts an endpoint to the admin session cookie. Used
// for API key management: keys must never rotate, revoke or delete keys,
// or a leaked automation key could entrench itself.
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := s.Auth.ValidateSession(auth.SessionTokenFromRequest(r))
		if !ok || s.Auth.RoleOf(userID) != auth.RoleAdmin {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

// requireKeyCreate guards the key-creation endpoint: an admin session or a
// Bearer key carrying tokens:create. Other key-management routes stay
// admin-only. The handler derives the parent from the presenting token;
// the store enforces that every child capability is a subset.
func (s *Server) requireKeyCreate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A presented Bearer token is the caller even beside a session:
		// the handler derives the parent from it, so a session must not
		// shortcut past its tokens:create check (and an admin session
		// beside a constrained token must not mint a root key).
		if apikeys.BearerToken(r) != "" {
			a := s.authenticateBearer(r)
			if a.key == nil {
				writeAPIError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			if !a.key.HasScope(apikeys.ScopeCreateTokens) {
				writeAPIError(w, http.StatusForbidden, "key lacks tokens:create scope")
				return
			}
			next(w, r)
			return
		}
		if s.Auth != nil {
			if userID, ok := s.Auth.ValidateSession(auth.SessionTokenFromRequest(r)); ok && s.Auth.RoleOf(userID) == auth.RoleAdmin {
				next(w, r)
				return
			}
		}
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
	}
}
