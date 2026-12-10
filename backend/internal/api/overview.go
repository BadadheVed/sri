package api

import (
	"net/http"
	"time"
)

// overviewWindows maps the accepted ?window= values to their length. The
// window bounds the median time to resolve; the state counts always cover
// every incident, because an old incident that is still open is still open.
var overviewWindows = map[string]time.Duration{
	"24h": 24 * time.Hour,
	"7d":  7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour,
}

const defaultOverviewWindow = "7d"

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	window := r.URL.Query().Get("window")
	if window == "" {
		window = defaultOverviewWindow
	}
	length, ok := overviewWindows[window]
	if !ok {
		WriteError(w, http.StatusBadRequest, "invalid_window", "window must be one of: 24h, 7d, 30d.")
		return
	}
	o, err := s.store.OverviewStats(r.Context(), s.now().Add(-length))
	if err != nil {
		InternalError(w, "overview", err)
		return
	}
	WriteJSON(w, http.StatusOK, newOverviewDTO(o, window))
}
