package httpserver

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/projects"
)

// The forwarding DSN is a credential: reads only need project access,
// writes are admin-only (same guard as the project's other sensitive keys).

func (s *Server) forwardingProject(w http.ResponseWriter, r *http.Request, checkAccess bool) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if checkAccess && !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if s.Forwarding == nil {
		writeAPIError(w, http.StatusInternalServerError, "forwarding unavailable")
		return 0, false
	}
	return id, true
}

func (s *Server) apiProjectForwardingGet(w http.ResponseWriter, r *http.Request) {
	id, ok := s.forwardingProject(w, r, true)
	if !ok {
		return
	}
	view, err := s.Forwarding.View(id)
	if err != nil {
		s.Logger.Error("get forwarding config", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) apiProjectForwardingSave(w http.ResponseWriter, r *http.Request) {
	id, ok := s.forwardingProject(w, r, false)
	if !ok {
		return
	}
	var input struct {
		DSN string `json:"dsn"`
	}
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if err := s.Forwarding.Save(id, input.DSN); err != nil {
		if errors.Is(err, projects.ErrNotFound) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return
		}
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.ProjectForwardingChanged, "project", strconv.FormatInt(id, 10), "{}")
	view, err := s.Forwarding.View(id)
	if err != nil {
		s.Logger.Error("read forwarding config", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) apiProjectForwardingDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.forwardingProject(w, r, false)
	if !ok {
		return
	}
	if err := s.Forwarding.Save(id, ""); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.ProjectForwardingChanged, "project", strconv.FormatInt(id, 10), "{}")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
