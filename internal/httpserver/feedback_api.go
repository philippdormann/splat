package httpserver

import (
	"net/http"
	"strconv"

	"github.com/philippdormann/splat/internal/feedback"
)

func (s *Server) apiProjectFeedback(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if _, err := s.Projects.Get(id); err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if !s.canAccessProject(r, id) {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if s.Feedback == nil {
		writeAPIError(w, http.StatusServiceUnavailable, "feedback not configured")
		return
	}
	items, err := s.Feedback.List(id, 100)
	if err != nil {
		s.Logger.Error("project feedback", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"id": it.ID, "eventId": it.EventID, "name": it.Name,
			"email": it.Email, "message": it.Message, "url": it.URL,
			"environment": it.Environment, "createdAt": it.CreatedAt,
			"associatedIssueId": it.AssociatedIssueID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}
var _ = feedback.Entry{}