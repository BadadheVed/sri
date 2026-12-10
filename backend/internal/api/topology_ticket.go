package api

import (
	"net/http"

	"sre-platform/backend/internal/auth"
)

// handleTopologyTicket mints a single-use ticket for the /ws/topology
// WebSocket. A browser cannot send a header on a WebSocket handshake, so the
// signed-in page asks here first and presents the ticket once, in the query
// string, within a minute. POST only, behind the session and CSRF checks: a
// cross-site page must not be able to obtain a ticket on the visitor's behalf.
func (s *Server) handleTopologyTicket(w http.ResponseWriter, r *http.Request) {
	if s.tickets == nil {
		WriteError(w, http.StatusServiceUnavailable, "topology_disabled", "The live topology view is not enabled on this server.")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	if !s.allowWithMessage(w, s.ticketUser, "user:"+u.ID, "Too many connection requests. Wait a minute and try again.") {
		return
	}
	ticket, expires := s.tickets.Mint(u.ID)
	WriteJSON(w, http.StatusOK, ticketDTO{Ticket: ticket, ExpiresAt: timestamp(expires)})
}
