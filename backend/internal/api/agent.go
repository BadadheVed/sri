package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/store"
)

const (
	maxAgentTokenLen  = 128 // real tokens are 43 characters
	maxK8sVersionLen  = 64
	maxHeartbeatNodes = 1_000_000
)

// registerPublicAgent wires the agent's heartbeat. It is Public on purpose:
// the caller is a program holding a bearer token, not a browser with a
// session cookie, so there is no cookie for a cross-site page to ride and no
// CSRF check applies. The handler authenticates the token itself.
func (s *Server) registerPublicAgent(r chi.Router) {
	r.Post("/agent/v1/heartbeat", s.handleHeartbeat)
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	// Every attempt, good or bad, spends the address budget: this is what
	// bounds token guessing, and it keeps the per-token limiter below (which
	// only valid tokens reach) from being filled with attacker-chosen keys.
	if !s.allowWithMessage(w, s.heartbeatIP, "ip:"+s.clientIP(r), "Too many heartbeats from this address. Send one a minute.") {
		return
	}
	token, ok := bearerToken(r)
	if !ok {
		writeInvalidAgentToken(w)
		return
	}
	hash := hashAgentToken(token)
	c, err := s.store.ClusterByAgentTokenHash(r.Context(), hash)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeInvalidAgentToken(w)
		return
	case err != nil:
		InternalError(w, "heartbeat: look up token", err)
		return
	}
	if !s.allowWithMessage(w, s.heartbeatToken, "token:"+hex.EncodeToString(hash), "Too many heartbeats for this token. Send one a minute.") {
		return
	}

	var req heartbeatRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	if !validK8sVersion(req.K8sVersion) {
		WriteError(w, http.StatusBadRequest, "invalid_k8s_version", "k8s_version must be at most 64 printable characters, such as v1.30.2.")
		return
	}
	if req.NodeCount == nil || *req.NodeCount < 0 || *req.NodeCount > maxHeartbeatNodes {
		WriteError(w, http.StatusBadRequest, "invalid_node_count", "node_count must be a whole number from 0 to 1000000.")
		return
	}

	err = s.store.UpdateClusterHealth(r.Context(), c.ID, store.ClusterStatusConnected, req.K8sVersion, *req.NodeCount, s.now().UTC())
	switch {
	case errors.Is(err, store.ErrNotFound):
		// Deleted between the lookup and the write: the token is dead.
		writeInvalidAgentToken(w)
		return
	case err != nil:
		InternalError(w, "heartbeat: record", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// bearerToken extracts the token from "Authorization: Bearer <token>". The
// scheme is case-insensitive (RFC 7235); the token must be one non-empty run
// of reasonable length.
func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, rest, found := strings.Cut(h, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	if rest == "" || len(rest) > maxAgentTokenLen || strings.ContainsAny(rest, " \t") {
		return "", false
	}
	return rest, true
}

func writeInvalidAgentToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="sage-agent"`)
	WriteError(w, http.StatusUnauthorized, "invalid_agent_token", "The agent token is missing or wrong. Send it as Authorization: Bearer <token>, or create a new one on the Clusters page.")
}

func validK8sVersion(v string) bool {
	if len(v) > maxK8sVersionLen || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
