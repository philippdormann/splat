package httpserver

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/philippdormann/splat/internal/savedviews"
)

// Saved views belong to users, not API keys: a key has no owner to attach a
// personal view to. Read/write key scopes are still checked by requireScope.
func (s *Server) requireViewUser(next http.HandlerFunc) http.HandlerFunc {
	return s.requireScope(func(w http.ResponseWriter, r *http.Request) {
		if s.authenticate(r).userID == 0 {
			writeAPIError(w, http.StatusUnauthorized, "saved views require a user session")
			return
		}
		if s.SavedViews == nil {
			writeAPIError(w, http.StatusServiceUnavailable, "saved views not configured")
			return
		}
		next(w, r)
	})
}

type savedViewInput struct {
	Scope     string            `json:"scope"`
	ProjectID int64             `json:"projectId"`
	Name      string            `json:"name"`
	Filters   map[string]string `json:"filters"`
	Shared    bool              `json:"shared"`
}

func savedViewJSON(v *savedviews.View, userID int64) map[string]any {
	return map[string]any{
		"id": v.ID, "scope": v.Scope, "projectId": v.ProjectID,
		"name": v.Name, "filters": v.Filters, "shared": v.Shared,
		"isDefault": v.IsDefault, "owner": v.Username, "canEdit": v.UserID == userID,
		"createdAt": v.CreatedAt, "updatedAt": v.UpdatedAt,
	}
}

// savedViewsTarget validates the scope/project pair of a request. Issues
// views are list-wide (project_id 0); Logs and Metrics views belong to
// one project and
// need project access, otherwise a shared view could expose another
// project's saved searches.
func (s *Server) savedViewsTarget(w http.ResponseWriter, r *http.Request, scope string, projectID int64) (int64, bool) {
	if !savedviews.ValidScope(scope) {
		writeAPIError(w, http.StatusBadRequest, "scope must be issues, logs or metrics")
		return 0, false
	}
	if scope == savedviews.ScopeLogs || scope == savedviews.ScopeMetrics {
		if projectID <= 0 {
			writeAPIError(w, http.StatusBadRequest, "projectId is required for logs and metrics views")
			return 0, false
		}
		if !s.canAccessProject(r, projectID) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return 0, false
		}
		return projectID, true
	}
	if projectID != 0 {
		writeAPIError(w, http.StatusBadRequest, "projectId is only valid for logs and metrics views")
		return 0, false
	}
	return 0, true
}

func (s *Server) canAccessSavedView(r *http.Request, v *savedviews.View) bool {
	if v.Scope == savedviews.ScopeLogs || v.Scope == savedviews.ScopeMetrics {
		return s.canAccessProject(r, v.ProjectID)
	}
	return true
}

func (s *Server) writeSavedViewError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, savedviews.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, "not found")
	case errors.Is(err, savedviews.ErrInvalidScope), errors.Is(err, savedviews.ErrInvalidName), errors.Is(err, savedviews.ErrFiltersLarge):
		writeAPIError(w, http.StatusBadRequest, err.Error())
	case isUniqueConstraintErr(err):
		writeAPIError(w, http.StatusConflict, "a view with that name already exists")
	default:
		s.Logger.Error("saved view", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *Server) apiSavedViewsList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	projectID, err := strconv.ParseInt(q.Get("projectId"), 10, 64)
	if q.Get("projectId") != "" && err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid projectId")
		return
	}
	target, ok := s.savedViewsTarget(w, r, q.Get("scope"), projectID)
	if !ok {
		return
	}
	views, err := s.SavedViews.List(s.authenticate(r).userID, q.Get("scope"), target)
	if err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	userID := s.authenticate(r).userID
	out := make([]map[string]any, 0, len(views))
	for i := range views {
		out = append(out, savedViewJSON(&views[i], userID))
	}
	writeJSON(w, http.StatusOK, map[string]any{"views": out})
}

func (s *Server) apiSavedViewsCreate(w http.ResponseWriter, r *http.Request) {
	var input savedViewInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	target, ok := s.savedViewsTarget(w, r, input.Scope, input.ProjectID)
	if !ok {
		return
	}
	userID := s.authenticate(r).userID
	v, err := s.SavedViews.Create(userID, input.Scope, target, input.Name, input.Filters, input.Shared)
	if err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, savedViewJSON(v, userID))
}

// savedViewForWrite resolves a view for update/delete: missing or invisible
// (another user's private view, or another project's logs view) is a 404 so
// ids cannot be probed.
func (s *Server) savedViewForWrite(w http.ResponseWriter, r *http.Request) (*savedviews.View, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return nil, false
	}
	v, err := s.SavedViews.Get(id)
	if err != nil || !s.canAccessSavedView(r, v) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return nil, false
	}
	return v, true
}

func (s *Server) apiSavedViewsUpdate(w http.ResponseWriter, r *http.Request) {
	v, ok := s.savedViewForWrite(w, r)
	if !ok {
		return
	}
	var input savedViewInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	userID := s.authenticate(r).userID
	updated, err := s.SavedViews.Update(v.ID, userID, input.Name, input.Filters, input.Shared)
	if err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, savedViewJSON(updated, userID))
}

func (s *Server) apiSavedViewsDelete(w http.ResponseWriter, r *http.Request) {
	v, ok := s.savedViewForWrite(w, r)
	if !ok {
		return
	}
	if err := s.SavedViews.Delete(v.ID, s.authenticate(r).userID); err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiSavedViewsDefaultGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	projectID, _ := strconv.ParseInt(q.Get("projectId"), 10, 64)
	target, ok := s.savedViewsTarget(w, r, q.Get("scope"), projectID)
	if !ok {
		return
	}
	v, err := s.SavedViews.Default(q.Get("scope"), target)
	if err != nil {
		if errors.Is(err, savedviews.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		s.writeSavedViewError(w, err)
		return
	}
	if !s.canAccessSavedView(r, v) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, savedViewJSON(v, s.authenticate(r).userID))
}

func (s *Server) apiSavedViewsDefaultSet(w http.ResponseWriter, r *http.Request) {
	v, ok := s.savedViewForWrite(w, r)
	if !ok {
		return
	}
	if !v.Shared {
		writeAPIError(w, http.StatusBadRequest, "only shared views can be the default")
		return
	}
	if err := s.SavedViews.SetDefault(v.ID, s.authenticate(r).userID); err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiSavedViewsDefaultClear(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	projectID, _ := strconv.ParseInt(q.Get("projectId"), 10, 64)
	target, ok := s.savedViewsTarget(w, r, q.Get("scope"), projectID)
	if !ok {
		return
	}
	// Only the current default's owner (or an instance admin) may clear
	// it; anyone else clearing a shared default would change the landing
	// view for every user. No default set is a no-op success.
	current, err := s.SavedViews.Default(q.Get("scope"), target)
	if err != nil && !errors.Is(err, savedviews.ErrNotFound) {
		s.writeSavedViewError(w, err)
		return
	}
	if err == nil {
		a := s.authenticate(r)
		if !a.admin && current.UserID != a.userID {
			writeAPIError(w, http.StatusForbidden, "only the view owner or an admin can clear the default")
			return
		}
	}
	if err := s.SavedViews.ClearDefault(q.Get("scope"), target); err != nil {
		s.writeSavedViewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
