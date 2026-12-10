package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/store"
)

const (
	maxIncidentLimit = 200
	// maxNamespaceLen is the Kubernetes limit for a namespace name.
	maxNamespaceLen = 253
)

func (s *Server) handleListIncidents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := store.IncidentFilter{State: q.Get("state"), Namespace: q.Get("namespace")}

	if filter.State != "" && !knownState(filter.State) {
		WriteError(w, http.StatusBadRequest, "invalid_state", "state must be one of: "+strings.Join(incidentStates, ", ")+".")
		return
	}
	if filter.Namespace != "" && !validNamespaceFilter(filter.Namespace) {
		WriteError(w, http.StatusBadRequest, "invalid_namespace", "namespace must be at most 253 printable characters.")
		return
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxIncidentLimit {
			WriteError(w, http.StatusBadRequest, "invalid_limit", "limit must be a whole number from 1 to 200.")
			return
		}
		filter.Limit = n
	}

	items, err := s.store.ListIncidents(r.Context(), filter)
	if err != nil {
		InternalError(w, "incidents: list", err)
		return
	}
	WriteJSON(w, http.StatusOK, newIncidentListDTO(items))
}

func (s *Server) handleGetIncident(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if len(id) > maxPathIDLen {
		writeIncidentNotFound(w)
		return
	}
	d, err := s.store.IncidentDetail(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeIncidentNotFound(w)
	case err != nil:
		InternalError(w, "incidents: detail", err)
	default:
		WriteJSON(w, http.StatusOK, newIncidentDetailDTO(d))
	}
}

func writeIncidentNotFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "not_found", "There is no such incident.")
}

func knownState(s string) bool {
	for _, st := range incidentStates {
		if st == s {
			return true
		}
	}
	return false
}

func validNamespaceFilter(ns string) bool {
	if len(ns) > maxNamespaceLen || !utf8.ValidString(ns) {
		return false
	}
	for _, r := range ns {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
