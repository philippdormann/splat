package httpserver

import (
	"net/http"
	"strconv"
	"time"

	"github.com/philippdormann/splat/internal/crons"
)

// --- project crons (project-scoped reads/writes) ---

// cronProject resolves the project and its access rights for a project-scoped
// cron route. Non-members get 404 so project existence is not leaked.
func (s *Server) cronProject(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if s.Crons == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "crons not configured")
		return 0, false
	}
	return id, true
}

func cronMonitorID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("monitorId"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

func (s *Server) apiProjectCronsList(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	list, err := s.Crons.List(projectID)
	if err != nil {
		s.Logger.Error("project crons", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) apiProjectCronsCreate(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	var in crons.Input
	if !decodeJSON(r, &in) {
		writeAPIError(w, http.StatusBadRequest, "invalid monitor")
		return
	}
	monitor, err := s.Crons.Create(projectID, in)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	view, err := s.Crons.View(monitor)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) apiProjectCronsUpdate(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	id, ok := cronMonitorID(w, r)
	if !ok {
		return
	}
	var in crons.Input
	if !decodeJSON(r, &in) {
		writeAPIError(w, http.StatusBadRequest, "invalid monitor")
		return
	}
	monitor, err := s.Crons.Update(projectID, id, in)
	if err == crons.ErrNotFound {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	view, err := s.Crons.View(monitor)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) apiProjectCronsDelete(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	id, ok := cronMonitorID(w, r)
	if !ok {
		return
	}
	if err := s.Crons.Delete(projectID, id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// apiProjectCronsMute silences a monitor for a number of minutes. Zero (or a
// negative duration) lifts an existing mute immediately.
func (s *Server) apiProjectCronsMute(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	id, ok := cronMonitorID(w, r)
	if !ok {
		return
	}
	var body struct {
		Minutes int `json:"minutes"`
	}
	if !decodeJSON(r, &body) {
		writeAPIError(w, http.StatusBadRequest, "invalid mute")
		return
	}
	until := time.Time{}
	if body.Minutes > 0 {
		if body.Minutes > 365*24*60 {
			writeAPIError(w, http.StatusBadRequest, "mute too long")
			return
		}
		until = time.Now().UTC().Add(time.Duration(body.Minutes) * time.Minute)
	}
	if err := s.Crons.SetMute(projectID, id, until); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiProjectCronsCheckins(w http.ResponseWriter, r *http.Request) {
	projectID, ok := s.cronProject(w, r)
	if !ok {
		return
	}
	id, ok := cronMonitorID(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	checkins, err := s.Crons.Checkins(projectID, id, limit)
	if err == crons.ErrNotFound {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		s.Logger.Error("project cron check-ins", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, checkins)
}
