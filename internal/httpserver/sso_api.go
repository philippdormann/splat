package httpserver

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/sso"
)

// --- SSO (generic OIDC) ---
//
// Password login stays the default; SSO is an additional door wired to
// one provider from SPLAT_OIDC_* env vars. First login auto-provisions
// a member: an existing issuer+subject links straight in, otherwise the
// verified email matches (and links) a pre-created account, otherwise a
// fresh member is created. By default local TOTP is bypassed for SSO
// sessions — MFA, if any, lives at the identity provider. With
// SPLAT_OIDC_TRUST_PROVIDER_MFA on, an ID token that does not assert MFA
// (amr/acr) must finish a local TOTP step before a session is issued.

// errSSONotProvisioned: auto-provisioning is off and no pre-created
// account matched this identity.
var errSSONotProvisioned = errors.New("single sign-on account is not provisioned")

// errSSOIdentityConflict: the email belongs to an account already linked
// to a different SSO identity; a linked passwordless account belongs to
// its identity and cannot be entered by email from another one.
var errSSOIdentityConflict = errors.New("single sign-on identity conflict")

// errSSOEmailUnverified: the identity is not subject-linked yet and the
// provider did not positively verify the email address, so the email
// must not be trusted for account linking or provisioning.
var errSSOEmailUnverified = errors.New("single sign-on email is not verified")

// ssoEnabled reports whether SSO can actually be used: a configured
// provider is only exposed after its metadata has been discovered.
func (s *Server) ssoEnabled() bool { return s.SSO != nil && s.SSO.Discovered() }

func (s *Server) apiSSOConfig(w http.ResponseWriter, r *http.Request) {
	name := ""
	issuer := ""
	if s.SSO != nil {
		name, issuer = s.SSO.Name(), s.SSO.Issuer()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":               s.ssoEnabled(),
		"name":                  name,
		"issuer":                issuer,
		"passwordLoginDisabled": s.Auth.PasswordLoginDisabled(),
		"autoProvision":         !s.OIDCDisableAutoProvision,
		"groupProjects":         s.OIDCGroupProjects,
	})
}

func (s *Server) apiSSOLogin(w http.ResponseWriter, r *http.Request) {
	if !s.ssoEnabled() {
		writeAPIError(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}
	redirect, _, err := s.SSO.AuthURL(r.Context())
	if err != nil {
		s.Logger.Error("sso auth url", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "single sign-on is unavailable")
		return
	}
	http.Redirect(w, r, redirect, http.StatusFound)
}

// ssoFail bounces the browser back to the login page with a code the UI
// turns into a message (the callback is a navigation, not an API call).
func (s *Server) ssoFail(w http.ResponseWriter, r *http.Request, code string) {
	s.auditAs(0, "", s.clientIP(r), audit.LoginFailed, "user", "", `{"via":"sso","error":"`+code+`"}`)
	http.Redirect(w, r, "/login?ssoError="+code, http.StatusFound)
}

func (s *Server) apiSSOCallback(w http.ResponseWriter, r *http.Request) {
	if !s.ssoEnabled() {
		writeAPIError(w, http.StatusNotFound, "single sign-on is not configured")
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		s.ssoFail(w, r, "provider")
		return
	}
	nonce, verifier, ok := s.SSO.VerifyFlow(q.Get("state"))
	if !ok {
		s.ssoFail(w, r, "state")
		return
	}
	idToken, accessToken, err := s.SSO.Exchange(r.Context(), q.Get("code"), verifier)
	if err != nil {
		s.Logger.Error("sso exchange", "error", err)
		s.ssoFail(w, r, "exchange")
		return
	}
	claims, err := s.SSO.VerifyIDToken(r.Context(), idToken, nonce)
	if err != nil {
		s.Logger.Error("sso verify", "error", err)
		s.ssoFail(w, r, "verify")
		return
	}
	if err := s.SSO.FillEmail(r.Context(), &claims, accessToken); err != nil {
		s.Logger.Error("sso email", "error", err)
		s.ssoFail(w, r, "email")
		return
	}
	user, err := s.ssoResolveUser(r, &claims)
	if err != nil {
		if errors.Is(err, errSSONotProvisioned) {
			s.ssoFail(w, r, "notprovisioned")
			return
		}
		if errors.Is(err, errSSOIdentityConflict) {
			s.ssoFail(w, r, "conflict")
			return
		}
		s.Logger.Error("sso provision", "error", err)
		s.ssoFail(w, r, "server")
		return
	}
	s.syncSSORole(r, &user, &claims)
	s.syncSSOProjectGrants(r, &user, &claims)
	if s.OIDCTrustProviderMFA && !claims.MFAAsserted() {
		// No session yet: the signed challenge carries the SSO proof to
		// the local 2FA step (or to inline enrollment if no factor exists).
		challenge, err := s.Auth.IssueLoginChallenge(user.ID)
		if err != nil {
			s.Logger.Error("sso second factor", "error", err)
			s.ssoFail(w, r, "server")
			return
		}
		q := url.Values{"challenge": {challenge}, "username": {user.Username}}
		if !s.Auth.TOTPEnabled(user.ID) {
			q.Set("enroll", "1")
		}
		http.Redirect(w, r, "/login?"+q.Encode(), http.StatusFound)
		return
	}
	token, expires, err := s.Auth.CreateSession(user.ID)
	if err != nil {
		s.Logger.Error("sso session", "error", err)
		s.ssoFail(w, r, "server")
		return
	}
	auth.SetSessionCookie(w, token, expires, s.CookieSecure)
	s.auditAs(user.ID, user.Username, s.clientIP(r), audit.SSOLogin, "user", strconv.FormatInt(user.ID, 10), "{}")
	http.Redirect(w, r, "/", http.StatusFound)
}

// ssoResolveUser links or provisions the SSO identity.
func (s *Server) ssoResolveUser(r *http.Request, claims *sso.Claims) (auth.User, error) {
	issuer := s.SSO.Issuer()
	if u, err := s.Auth.FindBySSO(issuer, claims.Subject); err == nil {
		return u, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, err
	}
	if !claims.EmailVerified {
		return auth.User{}, errSSOEmailUnverified
	}
	if u, err := s.Auth.FindByEmail(claims.Email); err == nil {
		if u.SSO && s.Auth.IsSSOPasswordless(u.ID) {
			// Already linked to a different identity (FindBySSO above
			// missed): a passwordless SSO account belongs to its
			// identity, so never relink it by email alone. Accounts
			// with a real password keep the historical email linking.
			return auth.User{}, errSSOIdentityConflict
		}
		if err := s.Auth.LinkSSO(u.ID, claims.Email, issuer, claims.Subject); err != nil {
			return auth.User{}, err
		}
		s.auditAs(u.ID, u.Username, s.clientIP(r), audit.SSOLinked, "user", strconv.FormatInt(u.ID, 10), "{}")
		u.Email = claims.Email
		u.SSO = true
		return u, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return auth.User{}, err
	}
	if s.OIDCDisableAutoProvision {
		return auth.User{}, errSSONotProvisioned
	}
	u, err := s.Auth.CreateSSOUser(ssoUsername(s.Auth, claims), claims.Email, issuer, claims.Subject)
	if err != nil {
		return auth.User{}, err
	}
	s.auditAs(u.ID, u.Username, s.clientIP(r), audit.UserCreated, "user", strconv.FormatInt(u.ID, 10), `{"via":"sso"}`)
	return u, nil
}

// syncSSORole reconciles the global role with the IdP groups on every
// login. With no admin groups configured, roles are left alone; SetRole
// refuses to demote the break-glass primary admin (or the last admin),
// so a refused demotion is logged and leaves the current role intact.
// Sync only toggles admin<->member: a locally assigned viewer is never
// upgraded by a login that simply lacks an admin group.
func (s *Server) syncSSORole(r *http.Request, u *auth.User, claims *sso.Claims) {
	if !s.SSO.AdminGroupsEnabled() {
		return
	}
	if u.Role == auth.RoleViewer {
		return
	}
	role := auth.RoleMember
	if s.SSO.IsAdmin(*claims) {
		role = auth.RoleAdmin
	}
	if u.Role == role {
		return
	}
	if err := s.Auth.SetRole(u.ID, role); err != nil {
		s.Logger.Warn("sso role sync", "user", u.ID, "error", err)
		return
	}
	s.auditAs(u.ID, u.Username, s.clientIP(r), audit.UserRoleChanged, "user",
		strconv.FormatInt(u.ID, 10), `{"via":"sso","role":"`+role+`"}`)
	u.Role = role
}

// syncSSOProjectGrants reconciles direct project grants with the IdP
// groups on every login, for mapped projects only: a mapped project is
// granted when any mapped group for it is present and its direct grant
// is removed when none is. Grants on unmapped projects and team grants
// are never touched. Unknown slugs are logged and skipped.
func (s *Server) syncSSOProjectGrants(r *http.Request, u *auth.User, claims *sso.Claims) {
	if len(s.OIDCGroupProjects) == 0 || s.Teams == nil || s.Projects == nil {
		return
	}
	groups := map[string]bool{}
	for _, g := range claims.Groups {
		groups[g] = true
	}
	desired := map[string]bool{} // slug -> grant?
	var slugs []string
	seen := map[string]bool{}
	for _, m := range s.OIDCGroupProjects {
		for _, slug := range m.Projects {
			if !seen[slug] {
				seen[slug] = true
				slugs = append(slugs, slug)
			}
			if groups[m.Group] {
				desired[slug] = true
			}
		}
	}
	for _, slug := range slugs {
		project, err := s.Projects.GetBySlug(slug)
		if err != nil {
			s.Logger.Warn("sso group project sync: unknown project slug", "slug", slug, "error", err)
			continue
		}
		if desired[slug] {
			if err := s.Teams.AddProjectMember(project.ID, u.ID); err != nil {
				s.Logger.Warn("sso group project sync grant", "user", u.ID, "project", slug, "error", err)
			}
		} else {
			if err := s.Teams.RemoveProjectMember(project.ID, u.ID); err != nil {
				s.Logger.Warn("sso group project sync revoke", "user", u.ID, "project", slug, "error", err)
			}
		}
	}
}

var ssoUsernameClean = regexp.MustCompile(`[^a-z0-9._-]+`)

// ssoUsername derives a unique username from the claims (preferred
// handle, else mail local part), sanitized to a safe alphabet.
func ssoUsername(store *auth.Store, claims *sso.Claims) string {
	base := ssoUsernameClean.ReplaceAllString(strings.ToLower(strings.TrimSpace(claims.PreferredUsername)), "")
	if base == "" {
		if at := strings.Index(claims.Email, "@"); at > 0 {
			base = ssoUsernameClean.ReplaceAllString(strings.ToLower(claims.Email[:at]), "")
		}
	}
	base = strings.Trim(base, "._-")
	if base == "" {
		base = "sso-user"
	}
	if len(base) > 32 {
		base = base[:32]
	}
	name := base
	for i := 2; store.UsernameTaken(name); i++ {
		name = base + "-" + strconv.Itoa(i)
	}
	return name
}

func (s *Server) apiSSOSettingsGet(w http.ResponseWriter, r *http.Request) {
	name := ""
	issuer := ""
	if s.SSO != nil {
		name, issuer = s.SSO.Name(), s.SSO.Issuer()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":               s.ssoEnabled(),
		"name":                  name,
		"issuer":                issuer,
		"passwordLoginDisabled": s.Auth.PasswordLoginDisabled(),
		"autoProvision":         !s.OIDCDisableAutoProvision,
		"groupProjects":         s.OIDCGroupProjects,
	})
}

func (s *Server) apiSSOSettingsSave(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PasswordLoginDisabled bool `json:"passwordLoginDisabled"`
	}
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	// Refuse SSO-only mode without a working provider: this is the one
	// setting that can lock every password user out at once.
	if input.PasswordLoginDisabled && !s.ssoEnabled() {
		writeAPIError(w, http.StatusBadRequest, "configure single sign-on before disabling password login")
		return
	}
	if err := s.Auth.SetPasswordLoginDisabled(input.PasswordLoginDisabled); err != nil {
		s.Logger.Error("save sso settings", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SecurityChanged, "security", "", `{"passwordLoginDisabled":`+strconv.FormatBool(input.PasswordLoginDisabled)+`}`)
	s.apiSSOSettingsGet(w, r)
}
