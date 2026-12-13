package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/apikeys"
	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/auth"
	"github.com/philippdormann/splat/internal/releases"
)

// This file implements the wire-compatible, org-level release route used by
// release automation and bundler plugins. It is intentionally separate from
// the scoped session API: credentials are Bearer automation keys with the
// dedicated "releases" scope (or an admin browser session), and project
// binding on a key is enforced here just as it is on /api/v1.

const maxOrgReleaseBodyBytes = 8 << 20 // bundles can be larger than a JSON API call

// maxAssembledBundleBytes bounds a fully assembled chunk bundle before it
// is joined in memory: four single-upload bodies' worth, so a handful of
// chunks still assembles while a manifest repeating one chunk many times
// cannot balloon memory.
const maxAssembledBundleBytes = 4 * maxOrgReleaseBodyBytes

type releaseCaller struct {
	projectID *int64 // nil = every project
	keyName   string // non-empty for Bearer automation keys
	userID    int64  // non-zero for an admin session
}

type releaseCallerContextKey struct{}

func (s *Server) withReleaseCaller(r *http.Request, c releaseCaller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), releaseCallerContextKey{}, c))
}

func releaseCallerFrom(r *http.Request) releaseCaller {
	c, _ := r.Context().Value(releaseCallerContextKey{}).(releaseCaller)
	return c
}

func writeOrgError(w http.ResponseWriter, status int, msg string) {
	// Both shapes are common on this wire; sending both keeps simple clients
	// and generated SDKs happy without duplicating the status code.
	writeJSON(w, status, map[string]string{"detail": msg, "error": msg})
}

type orgError struct {
	code int
	msg  string
}

func (e orgError) Error() string { return e.msg }

func orgBadRequest(msg string) error { return orgError{http.StatusBadRequest, msg} }
func orgNotFound(msg string) error   { return orgError{http.StatusNotFound, msg} }

func writeOrgErr(w http.ResponseWriter, err error) {
	var oe orgError
	if errors.As(err, &oe) {
		writeOrgError(w, oe.code, oe.msg)
		return
	}
	switch {
	case errors.Is(err, releases.ErrNotFound):
		writeOrgError(w, http.StatusNotFound, "release not found")
	case errors.Is(err, releases.ErrIssueFirstRelease):
		writeOrgError(w, http.StatusConflict, "release is the first release of an issue")
	case errors.Is(err, releases.ErrReleaseHasHealth):
		writeOrgError(w, http.StatusConflict, "release has session health data")
	default:
		writeOrgError(w, http.StatusBadRequest, err.Error())
	}
}

// releaseAuth resolves the caller of an org-level route. A Bearer token wins
// over a browser cookie: if one is presented but invalid, the request fails
// closed rather than silently falling back to a session.
func (s *Server) releaseAuth(r *http.Request) (releaseCaller, error) {
	if secret := apikeys.BearerToken(r); secret != "" {
		if s.APIKeys == nil {
			return releaseCaller{}, orgError{http.StatusUnauthorized, "unauthorized"}
		}
		k, err := s.APIKeys.Validate(secret)
		if err != nil || !k.HasScope(apikeys.ScopeReleases) {
			return releaseCaller{}, orgError{http.StatusUnauthorized, "unauthorized"}
		}
		s.APIKeys.TouchLastUsed(k.ID)
		c := releaseCaller{keyName: k.Name}
		if k.ProjectID.Valid {
			id := k.ProjectID.Int64
			c.projectID = &id
		}
		return c, nil
	}
	if s.Auth != nil {
		if id, ok := s.sessionUser(r); ok && s.Auth.RoleOf(id) == auth.RoleAdmin {
			return releaseCaller{userID: id}, nil
		}
	}
	return releaseCaller{}, orgError{http.StatusUnauthorized, "unauthorized"}
}

func (s *Server) requireReleaseAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.releaseAuth(r)
		if err != nil {
			writeOrgErr(w, err)
			return
		}
		next(w, s.withReleaseCaller(r, c))
	}
}

// orgAudit records management actions. Automation keys have no user row, so
// they are named in the denormalized username column instead.
func (s *Server) orgAudit(r *http.Request, action, version, detail string) {
	c := releaseCallerFrom(r)
	if c.userID != 0 {
		s.audit(r, action, "release", version, detail)
		return
	}
	s.auditAs(0, "api-key:"+c.keyName, s.clientIP(r), action, "release", version, detail)
}

// orgProjects returns the projects a caller may touch. A bound key sees only
// its project; requested slugs (from a create/upload payload) are intersected
// with that scope so a key can never widen itself.
func (s *Server) orgProjects(c releaseCaller, requested []string) ([]int64, error) {
	allowed, err := s.orgAllowedProjects(c)
	if err != nil {
		return nil, err
	}
	if len(requested) == 0 {
		return allowed, nil
	}
	allowedSet := make(map[int64]bool, len(allowed))
	for _, id := range allowed {
		allowedSet[id] = true
	}
	out := []int64{}
	seen := map[int64]bool{}
	for _, slug := range requested {
		slug = strings.TrimSpace(slug)
		if slug == "" {
			continue
		}
		if s.Projects == nil {
			return nil, orgError{http.StatusServiceUnavailable, "projects not configured"}
		}
		p, err := s.Projects.GetBySlug(slug)
		if err != nil {
			// Some tools send numeric project ids in the projects list.
			if id, parseErr := strconv.ParseInt(slug, 10, 64); parseErr == nil {
				p, err = s.Projects.Get(id)
			}
		}
		if err != nil {
			return nil, orgBadRequest("unknown project " + slug)
		}
		if !allowedSet[p.ID] || seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, p.ID)
	}
	if len(out) == 0 {
		return nil, orgNotFound("no accessible project")
	}
	return out, nil
}

func (s *Server) orgAllowedProjects(c releaseCaller) ([]int64, error) {
	if c.projectID != nil {
		return []int64{*c.projectID}, nil
	}
	if s.Projects == nil {
		return nil, orgError{http.StatusServiceUnavailable, "projects not configured"}
	}
	list, err := s.Projects.List()
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(list))
	for _, p := range list {
		ids = append(ids, p.ID)
	}
	return ids, nil
}

func (s *Server) orgReleases() *releases.Store {
	if s.Releases != nil {
		return s.Releases
	}
	if s.DB != nil {
		// Constructors wire this already; this fallback only serves tests
		// and embedders that build a Server literal directly.
		return releases.NewStore(s.DB)
	}
	return nil
}

func (s *Server) orgVersion(r *http.Request) (string, error) {
	version := strings.TrimSpace(r.PathValue("version"))
	if version == "" {
		return "", orgBadRequest("missing release version")
	}
	return version, nil
}

// orgVersionProjects resolves the projects a version is registered for,
// restricted to the caller's scope.
func (s *Server) orgVersionProjects(r *http.Request, version string) ([]int64, error) {
	allowed, err := s.orgAllowedProjects(releaseCallerFrom(r))
	if err != nil {
		return nil, err
	}
	store := s.orgReleases()
	if store == nil {
		return nil, orgError{http.StatusServiceUnavailable, "releases not configured"}
	}
	ids, err := store.Projects(version, allowed)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, orgNotFound("release not found")
	}
	return ids, nil
}

type rawRef struct {
	CommitID    string `json:"commit_id"`
	CommitIDAlt string `json:"commitId"`
	Commit      string `json:"commit"`
	Repository  string `json:"repository"`
}

// parseRefs accepts both the object form ({"commit_id":..., "repository":...})
// and a plain list of commit ids, which some clients send for simple builds.
func parseRefs(raw json.RawMessage) []releases.Ref {
	if len(raw) == 0 {
		return []releases.Ref{}
	}
	var objects []rawRef
	if err := json.Unmarshal(raw, &objects); err == nil {
		out := make([]releases.Ref, 0, len(objects))
		for _, r := range objects {
			id := r.CommitID
			if id == "" {
				id = r.CommitIDAlt
			}
			if id == "" {
				id = r.Commit
			}
			if id != "" {
				out = append(out, releases.Ref{CommitID: id, Repository: r.Repository})
			}
		}
		return out
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err == nil {
		out := make([]releases.Ref, 0, len(ids))
		for _, id := range ids {
			if id != "" {
				out = append(out, releases.Ref{CommitID: id})
			}
		}
		return out
	}
	return []releases.Ref{}
}

// orgReleaseRoutes mounts the wire-compatible release API. Both slash and
// slashless forms are registered: automation tools are inconsistent about
// trailing slashes, and Go's router treats them as distinct paths.
func (s *Server) orgReleaseRoutes() {
	base := "/api/0/organizations/{org}/releases"
	routes := []struct {
		method, suffix string
		handler        http.HandlerFunc
	}{
		{http.MethodPost, "", s.orgReleaseCreate},
		{http.MethodGet, "", s.orgReleaseList},
		{http.MethodGet, "/{version}", s.orgReleaseInfo},
		{http.MethodPut, "/{version}", s.orgReleaseFinalize},
		{http.MethodDelete, "/{version}", s.orgReleaseDelete},
		{http.MethodPost, "/{version}/commits", s.orgReleaseCommitsSet},
		{http.MethodGet, "/{version}/commits", s.orgReleaseCommitsList},
		{http.MethodPost, "/{version}/deploys", s.orgReleaseDeployCreate},
		{http.MethodGet, "/{version}/deploys", s.orgReleaseDeployList},
		{http.MethodPost, "/{version}/files", s.orgReleaseFiles},
	}
	for _, route := range routes {
		h := s.requireReleaseAuth(route.handler)
		s.mux.HandleFunc(route.method+" "+base+route.suffix, h)
		s.mux.HandleFunc(route.method+" "+base+route.suffix+"/", h)
	}
	for _, route := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/api/0/organizations/{org}/chunk-upload", s.orgChunkUpload},
		{"/api/0/organizations/{org}/artifactbundles", s.orgArtifactBundle},
	} {
		h := s.requireReleaseAuth(route.handler)
		s.mux.HandleFunc(http.MethodPost+" "+route.path, h)
		s.mux.HandleFunc(http.MethodPost+" "+route.path+"/", h)
	}
}

// parseProjectSlugs accepts a plain list of slugs/ids or a list of project
// objects, both of which appear in release payloads from different tools.
func parseProjectSlugs(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var objects []struct {
		Slug string          `json:"slug"`
		ID   json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(raw, &objects); err != nil {
		return nil
	}
	out := []string{}
	for _, o := range objects {
		if o.Slug != "" {
			out = append(out, o.Slug)
			continue
		}
		var id string
		if err := json.Unmarshal(o.ID, &id); err == nil && id != "" {
			out = append(out, id)
			continue
		}
		var n int64
		if err := json.Unmarshal(o.ID, &n); err == nil {
			out = append(out, strconv.FormatInt(n, 10))
		}
	}
	return out
}

// --- releases ---

func (s *Server) orgReleaseCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version       string          `json:"version"`
		Name          string          `json:"name"`
		Projects      json.RawMessage `json:"projects"`
		DateStarted   string          `json:"dateStarted"`
		DateStartedS  string          `json:"date_started"`
		DateReleased  string          `json:"dateReleased"`
		DateReleasedS string          `json:"date_released"`
		Refs          json.RawMessage `json:"refs"`
	}
	if !decodeJSON(r, &in) {
		writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	version := strings.TrimSpace(in.Version)
	if version == "" {
		version = strings.TrimSpace(in.Name)
	}
	if version == "" {
		writeOrgError(w, http.StatusBadRequest, "release version is required")
		return
	}
	if in.DateStarted == "" {
		in.DateStarted = in.DateStartedS
	}
	if in.DateReleased == "" {
		in.DateReleased = in.DateReleasedS
	}
	ids, err := s.orgProjects(releaseCallerFrom(r), parseProjectSlugs(in.Projects))
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	store := s.orgReleases()
	if store == nil {
		writeOrgError(w, http.StatusServiceUnavailable, "releases not configured")
		return
	}
	_, err = store.Get(version, ids)
	if err != nil && !errors.Is(err, releases.ErrNotFound) {
		writeOrgErr(w, err)
		return
	}
	existed := err == nil
	if err := store.Create(ids, version, in.DateStarted, in.DateReleased, parseRefs(in.Refs)); err != nil {
		writeOrgErr(w, err)
		return
	}
	rel, err := store.Get(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	s.orgAudit(r, audit.ReleaseCreated, version, fmt.Sprintf(`{"projects":%d}`, len(ids)))
	status := http.StatusCreated
	if existed {
		status = http.StatusOK
	}
	writeJSON(w, status, rel)
}

func (s *Server) orgReleaseList(w http.ResponseWriter, r *http.Request) {
	allowed, err := s.orgAllowedProjects(releaseCallerFrom(r))
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	store := s.orgReleases()
	if store == nil {
		writeOrgError(w, http.StatusServiceUnavailable, "releases not configured")
		return
	}
	all, err := store.List(allowed)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	q := r.URL.Query()
	query := strings.ToLower(q.Get("query"))
	exact := q.Get("version")
	if query != "" {
		filtered := all[:0]
		for _, rel := range all {
			if strings.Contains(strings.ToLower(rel.Version), query) || strings.Contains(strings.ToLower(rel.ShortVersion), query) {
				filtered = append(filtered, rel)
			}
		}
		all = filtered
	}
	if exact != "" {
		filtered := all[:0]
		for _, rel := range all {
			if rel.Version == exact {
				filtered = append(filtered, rel)
			}
		}
		all = filtered
	}
	limit, offset := 0, 0
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 {
		limit = n
	}
	if n, err := strconv.Atoi(q.Get("offset")); err == nil && n > 0 {
		offset = n
	}
	if offset >= len(all) {
		all = []releases.Release{}
	} else {
		all = all[offset:]
		if limit > 0 && limit < len(all) {
			all = all[:limit]
		}
	}
	writeJSON(w, http.StatusOK, all)
}

type releaseInfo struct {
	releases.Release
	Commits []releases.Commit `json:"commits"`
	Deploys []releases.Deploy `json:"deploys"`
}

func (s *Server) orgReleaseInfo(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	store := s.orgReleases()
	rel, err := store.Get(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	commits, err := store.Commits(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	deploys, err := store.Deploys(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, releaseInfo{Release: *rel, Commits: commits, Deploys: deploys})
}

func (s *Server) orgReleaseFinalize(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	var in struct {
		DateReleased  string `json:"dateReleased"`
		DateReleasedS string `json:"date_released"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !decodeJSON(r, &in) {
			writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if in.DateReleased == "" {
		in.DateReleased = in.DateReleasedS
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	store := s.orgReleases()
	if err := store.Finalize(ids, version, in.DateReleased); err != nil {
		writeOrgErr(w, err)
		return
	}
	rel, err := store.Get(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	s.orgAudit(r, audit.ReleaseFinalized, version, "")
	writeJSON(w, http.StatusOK, rel)
}

func (s *Server) orgReleaseDelete(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	if err := s.orgReleases().Delete(version, ids); err != nil {
		writeOrgErr(w, err)
		return
	}
	s.orgAudit(r, audit.ReleaseDeleted, version, fmt.Sprintf(`{"projects":%d}`, len(ids)))
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "deleted": true})
}

// --- commits ---

type rawCommit struct {
	ID           string `json:"id"`
	CommitID     string `json:"commitId"`
	CommitIDAlt  string `json:"commit_id"`
	Commit       string `json:"commit"`
	Message      string `json:"message"`
	AuthorName   string `json:"authorName"`
	AuthorNameS  string `json:"author_name"`
	AuthorEmail  string `json:"authorEmail"`
	AuthorEmailS string `json:"author_email"`
	Timestamp    string `json:"timestamp"`
	DateCreated  string `json:"dateCreated"`
}

func (c rawCommit) normalize() releases.Commit {
	id := c.ID
	if id == "" {
		id = c.CommitID
	}
	if id == "" {
		id = c.CommitIDAlt
	}
	if id == "" {
		id = c.Commit
	}
	name := c.AuthorName
	if name == "" {
		name = c.AuthorNameS
	}
	email := c.AuthorEmail
	if email == "" {
		email = c.AuthorEmailS
	}
	ts := c.Timestamp
	if ts == "" {
		ts = c.DateCreated
	}
	return releases.Commit{ID: id, Message: c.Message, AuthorName: name, AuthorEmail: email, Timestamp: ts}
}

func (s *Server) orgReleaseCommitsSet(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	var in struct {
		Commits []rawCommit     `json:"commits"`
		Commit  *rawCommit      `json:"commit"`
		Refs    json.RawMessage `json:"refs"`
	}
	if !decodeJSON(r, &in) {
		writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	commits := make([]releases.Commit, 0, len(in.Commits)+1)
	for _, c := range in.Commits {
		if n := c.normalize(); n.ID != "" {
			commits = append(commits, n)
		}
	}
	if in.Commit != nil {
		if n := in.Commit.normalize(); n.ID != "" {
			commits = append(commits, n)
		}
	}
	for _, ref := range parseRefs(in.Refs) {
		commits = append(commits, releases.Commit{ID: ref.CommitID})
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	store := s.orgReleases()
	if err := store.SetCommits(ids, version, commits); err != nil {
		writeOrgErr(w, err)
		return
	}
	s.orgAudit(r, audit.ReleaseCommitsSet, version, fmt.Sprintf(`{"commits":%d}`, len(commits)))
	writeJSON(w, http.StatusOK, map[string]any{"version": version, "commits": commits})
}

func (s *Server) orgReleaseCommitsList(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	commits, err := s.orgReleases().Commits(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, commits)
}

// --- deploys ---

func (s *Server) orgReleaseDeployCreate(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	var in struct {
		Environment   string `json:"environment"`
		Name          string `json:"name"`
		URL           string `json:"url"`
		DateStarted   string `json:"dateStarted"`
		DateStartedS  string `json:"date_started"`
		DateFinished  string `json:"dateFinished"`
		DateFinishedS string `json:"date_finished"`
	}
	if !decodeJSON(r, &in) {
		writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(in.Environment) == "" {
		writeOrgError(w, http.StatusBadRequest, "deploy environment is required")
		return
	}
	if in.DateStarted == "" {
		in.DateStarted = in.DateStartedS
	}
	if in.DateFinished == "" {
		in.DateFinished = in.DateFinishedS
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	deploy, err := s.orgReleases().CreateDeploy(ids, version, releases.Deploy{
		Environment: in.Environment, Name: in.Name, URL: in.URL,
		DateStarted: in.DateStarted, DateFinished: in.DateFinished,
	})
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	s.orgAudit(r, audit.ReleaseDeployCreated, version, `{"environment":"`+in.Environment+`"}`)
	writeJSON(w, http.StatusCreated, deploy)
}

func (s *Server) orgReleaseDeployList(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	deploys, err := s.orgReleases().Deploys(version, ids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deploys)
}

// --- source map uploads from bundler plugins ---

func (s *Server) orgReleaseFiles(w http.ResponseWriter, r *http.Request) {
	version, err := s.orgVersion(r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	ids, err := s.orgVersionProjects(r, version)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	if s.SourceMaps == nil {
		writeOrgError(w, http.StatusServiceUnavailable, "source maps not configured")
		return
	}
	filename, bundleURL, content, err := s.orgUploadedFile(w, r)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	if bundleURL == "" {
		bundleURL = filename
	}
	for _, id := range ids {
		if _, err := s.SourceMaps.Upload(id, version, bundleURL, content); err != nil {
			writeOrgErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": filename, "name": filename, "dateCreated": time.Now().UTC().Format(time.RFC3339),
	})
}

// orgUploadedFile accepts multipart uploads (the legacy file endpoint) as
// well as a JSON body with base64-free inline content.
func (s *Server) orgUploadedFile(w http.ResponseWriter, r *http.Request) (filename, bundleURL string, content []byte, err error) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		// Bound the whole body before parsing; ParseMultipartForm's
		// argument only caps the in-memory portion, not total size.
		r.Body = http.MaxBytesReader(w, r.Body, maxOrgReleaseBodyBytes)
		if err = r.ParseMultipartForm(maxOrgReleaseBodyBytes); err != nil {
			return "", "", nil, orgBadRequest("invalid multipart body")
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		filename = r.FormValue("filename")
		if filename == "" {
			filename = r.FormValue("name")
		}
		bundleURL = r.FormValue("bundleUrl")
		if bundleURL == "" {
			bundleURL = r.FormValue("bundle_url")
		}
		file, header, ferr := r.FormFile("file")
		if ferr != nil {
			return "", "", nil, orgBadRequest("missing file")
		}
		defer file.Close()
		if filename == "" {
			filename = header.Filename
		}
		content, err = io.ReadAll(io.LimitReader(file, maxOrgReleaseBodyBytes+1))
		if err != nil || len(content) > maxOrgReleaseBodyBytes {
			return "", "", nil, orgBadRequest("file too large")
		}
		return filename, bundleURL, content, nil
	}
	var in struct {
		Filename  string `json:"filename"`
		Name      string `json:"name"`
		BundleURL string `json:"bundleUrl"`
		Bundle    string `json:"bundle"`
		Content   string `json:"content"`
	}
	if !decodeJSON(r, &in) {
		return "", "", nil, orgBadRequest("invalid JSON body")
	}
	filename = in.Filename
	if filename == "" {
		filename = in.Name
	}
	bundleURL = in.BundleURL
	if bundleURL == "" {
		bundleURL = in.Bundle
	}
	if in.Content == "" {
		return "", "", nil, orgBadRequest("missing file content")
	}
	return filename, bundleURL, []byte(in.Content), nil
}

type rawChunk struct {
	ChunkUUID string `json:"chunkUuid"`
	Size      int    `json:"size"`
}

// orgChunkUpload implements the two-step chunk protocol: a JSON manifest
// returns upload slots, then raw bytes are stored under (checksum, uuid).
func (s *Server) orgChunkUpload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if uuid := q.Get("chunkUuid"); uuid != "" {
		checksum := q.Get("checksum")
		if checksum == "" {
			checksum = q.Get("bundle_checksum")
		}
		if checksum == "" || s.Releases == nil {
			writeOrgError(w, http.StatusBadRequest, "missing checksum")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOrgReleaseBodyBytes))
		if err != nil {
			writeOrgError(w, http.StatusBadRequest, "invalid chunk")
			return
		}
		if err := s.orgReleases().PutChunk(checksum, uuid, string(body)); err != nil {
			writeOrgErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"chunkUuid": uuid})
		return
	}
	var in struct {
		Checksum string     `json:"checksum"`
		Chunks   []rawChunk `json:"chunks"`
	}
	if !decodeJSON(r, &in) {
		writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if in.Checksum == "" || len(in.Chunks) == 0 {
		writeOrgError(w, http.StatusBadRequest, "checksum and chunks are required")
		return
	}
	chunks := make([]map[string]string, 0, len(in.Chunks))
	for _, c := range in.Chunks {
		if c.ChunkUUID == "" {
			continue
		}
		location := "/api/0/organizations/" + url.PathEscape(r.PathValue("org")) +
			"/chunk-upload/?chunkUuid=" + url.QueryEscape(c.ChunkUUID) + "&checksum=" + url.QueryEscape(in.Checksum)
		chunks = append(chunks, map[string]string{"chunkUuid": c.ChunkUUID, "url": location})
	}
	writeJSON(w, http.StatusOK, map[string]any{"chunks": chunks})
}

// orgArtifactBundle assembles uploaded chunks and registers each source map
// in the manifest against the release and its selected projects.
func (s *Server) orgArtifactBundle(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Checksum string          `json:"checksum"`
		Chunks   []rawChunk      `json:"chunks"`
		Version  string          `json:"version"`
		Release  string          `json:"release"`
		Projects json.RawMessage `json:"projects"`
		Manifest json.RawMessage `json:"manifest"`
	}
	if !decodeJSON(r, &in) {
		writeOrgError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	version := in.Version
	if version == "" {
		version = in.Release
	}
	if in.Checksum == "" || version == "" {
		writeOrgError(w, http.StatusBadRequest, "checksum and version are required")
		return
	}
	if s.SourceMaps == nil || s.orgReleases() == nil {
		writeOrgError(w, http.StatusServiceUnavailable, "source maps not configured")
		return
	}
	// De-duplicate chunk uuids preserving order: a manifest repeating one
	// chunk must not multiply its bytes into the assembled bundle.
	uuids := make([]string, 0, len(in.Chunks))
	seen := map[string]bool{}
	for _, c := range in.Chunks {
		if c.ChunkUUID == "" || seen[c.ChunkUUID] {
			continue
		}
		seen[c.ChunkUUID] = true
		uuids = append(uuids, c.ChunkUUID)
	}
	parts, err := s.orgReleases().Chunks(in.Checksum, uuids)
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	// Cap the assembled size before joining (and before hashing) so a
	// many-chunk manifest cannot exhaust memory. A rejected bundle can
	// never assemble under this checksum, so drop its parts instead of
	// leaving them orphaned.
	total := 0
	for _, part := range parts {
		total += len(part)
	}
	if total > maxAssembledBundleBytes {
		_ = s.orgReleases().DeleteChunks(in.Checksum)
		writeOrgError(w, http.StatusBadRequest, "bundle too large")
		return
	}
	h := sha256.New()
	for _, part := range parts {
		h.Write([]byte(part))
	}
	if in.Checksum != "" && in.Checksum != hex.EncodeToString(h.Sum(nil)) {
		_ = s.orgReleases().DeleteChunks(in.Checksum)
		writeOrgError(w, http.StatusBadRequest, "bundle checksum mismatch")
		return
	}
	assembled := strings.Join(parts, "")
	var files map[string]json.RawMessage
	if err := json.Unmarshal([]byte(assembled), &files); err != nil {
		writeOrgError(w, http.StatusBadRequest, "invalid bundle contents")
		return
	}
	var manifest map[string]struct {
		Bundle string `json:"bundle"`
		Type   string `json:"type"`
	}
	_ = json.Unmarshal(in.Manifest, &manifest)
	ids, err := s.orgProjects(releaseCallerFrom(r), parseProjectSlugs(in.Projects))
	if err != nil {
		writeOrgErr(w, err)
		return
	}
	// Ensure the version exists before accepting maps for it.
	if _, err := s.orgReleases().Get(version, ids); errors.Is(err, releases.ErrNotFound) {
		if err := s.orgReleases().Create(ids, version, "", "", nil); err != nil {
			writeOrgErr(w, err)
			return
		}
	} else if err != nil {
		writeOrgErr(w, err)
		return
	}
	uploaded := 0
	for name, raw := range files {
		var content string
		if err := json.Unmarshal(raw, &content); err != nil {
			continue
		}
		bundle := strings.TrimSuffix(name, ".map")
		if m, ok := manifest[name]; ok && m.Bundle != "" {
			bundle = m.Bundle
		}
		for _, id := range ids {
			if _, err := s.SourceMaps.Upload(id, version, bundle, []byte(content)); err != nil {
				continue
			}
		}
		uploaded++
	}
	_ = s.orgReleases().DeleteChunks(in.Checksum)
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": in.Checksum, "version": version, "files": uploaded,
	})
}
