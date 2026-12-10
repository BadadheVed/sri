package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

const (
	minClusterNameLen = 2
	maxClusterNameLen = 63
	// maxPathIDLen keeps an absurd path segment from reaching the store; real
	// ids are short.
	maxPathIDLen = 128
)

// clusterNamePattern: a letter or digit first, then letters, digits, space and
// . _ -. ASCII only so a name cannot impersonate another with look-alike
// characters, and nothing that needs escaping in HTML or a shell.
var clusterNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]*$`)

func (s *Server) handleListClusters(w http.ResponseWriter, r *http.Request) {
	clusters, err := s.store.ListClusters(r.Context())
	if err != nil {
		InternalError(w, "clusters: list", err)
		return
	}
	WriteJSON(w, http.StatusOK, newClusterDTOs(clusters))
}

func (s *Server) handleGetCluster(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if len(id) > maxPathIDLen {
		writeClusterNotFound(w)
		return
	}
	c, err := s.store.ClusterByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeClusterNotFound(w)
	case err != nil:
		InternalError(w, "clusters: get", err)
	default:
		WriteJSON(w, http.StatusOK, newClusterDTO(c))
	}
}

func writeClusterNotFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "not_found", "There is no such cluster.")
}

func (s *Server) handleCreateCluster(w http.ResponseWriter, r *http.Request) {
	var req createClusterRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	// Not trimmed: a name that needs trimming is a mistake worth reporting, and
	// the stored name should be exactly what was validated.
	name := req.Name
	if len(name) < minClusterNameLen || len(name) > maxClusterNameLen || !clusterNamePattern.MatchString(name) {
		WriteError(w, http.StatusBadRequest, "invalid_name",
			"Enter a name of 2 to 63 characters: letters and digits first, then letters, digits, spaces, dots, dashes or underscores.")
		return
	}
	switch req.Environment {
	case "production", "staging", "development":
	default:
		WriteError(w, http.StatusBadRequest, "invalid_environment", "Choose an environment: production, staging or development.")
		return
	}
	token, hash, err := newAgentToken()
	if err != nil {
		InternalError(w, "clusters: generate agent token", err)
		return
	}
	c, err := s.store.CreateAgentCluster(r.Context(), name, req.Environment, hash)
	switch {
	case errors.Is(err, store.ErrConflict):
		WriteError(w, http.StatusConflict, "cluster_exists", "A cluster with that name already exists. Choose a different name.")
		return
	case err != nil:
		InternalError(w, "clusters: create", err)
		return
	}
	s.auditCluster(r, "cluster_created", c)
	// The only time the token is shown; only its hash is stored.
	WriteJSON(w, http.StatusCreated, createClusterResponse{Cluster: newClusterDTO(c), AgentToken: token})
}

func (s *Server) handleRotateClusterToken(w http.ResponseWriter, r *http.Request) {
	c, ok := s.agentClusterFromPath(w, r)
	if !ok {
		return
	}
	token, hash, err := newAgentToken()
	if err != nil {
		InternalError(w, "clusters: generate agent token", err)
		return
	}
	switch err := s.store.RotateAgentToken(r.Context(), c.ID, hash); {
	case errors.Is(err, store.ErrNotFound):
		writeClusterNotFound(w)
		return
	case errors.Is(err, store.ErrConflict):
		writeInClusterFixed(w)
		return
	case err != nil:
		InternalError(w, "clusters: rotate token", err)
		return
	}
	s.auditCluster(r, "cluster_token_rotated", c)
	WriteJSON(w, http.StatusOK, rotateTokenResponse{AgentToken: token})
}

func (s *Server) handleDeleteCluster(w http.ResponseWriter, r *http.Request) {
	c, ok := s.agentClusterFromPath(w, r)
	if !ok {
		return
	}
	switch err := s.store.DeleteCluster(r.Context(), c.ID); {
	case errors.Is(err, store.ErrNotFound):
		writeClusterNotFound(w)
		return
	case errors.Is(err, store.ErrConflict):
		writeInClusterFixed(w)
		return
	case err != nil:
		InternalError(w, "clusters: delete", err)
		return
	}
	s.auditCluster(r, "cluster_deleted", c)
	w.WriteHeader(http.StatusNoContent)
}

// agentClusterFromPath loads the cluster named in the path and refuses the
// in-cluster one, which is fixed: it cannot be rotated or deleted. It has
// written the response when ok is false.
func (s *Server) agentClusterFromPath(w http.ResponseWriter, r *http.Request) (store.Cluster, bool) {
	id := chi.URLParam(r, "id")
	if len(id) > maxPathIDLen {
		writeClusterNotFound(w)
		return store.Cluster{}, false
	}
	c, err := s.store.ClusterByID(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeClusterNotFound(w)
		return store.Cluster{}, false
	case err != nil:
		InternalError(w, "clusters: load", err)
		return store.Cluster{}, false
	case c.Mode == store.ClusterModeInCluster:
		writeInClusterFixed(w)
		return store.Cluster{}, false
	}
	return c, true
}

func writeInClusterFixed(w http.ResponseWriter) {
	WriteError(w, http.StatusBadRequest, "in_cluster_fixed", "The cluster SAGE runs in is fixed. It has no agent token and cannot be deleted.")
}

// auditCluster records a cluster change with the acting user. The detail is
// the cluster id and name only: never a token or its hash. A failed audit
// write is logged but does not undo the change, which has already happened
// and, for a create or rotate, whose one-time token would otherwise be lost.
func (s *Server) auditCluster(r *http.Request, event string, c store.Cluster) {
	actor := ""
	if u, ok := auth.UserFrom(r.Context()); ok {
		actor = u.ID
	}
	err := s.store.WriteSystemAudit(r.Context(), actor, event, map[string]any{"cluster_id": c.ID, "name": c.Name})
	if err != nil {
		slog.Error("api: audit write failed", "event", event, "cluster_id", c.ID, "error", err)
	}
}

// newAgentToken returns a fresh 256-bit token (base64url, unpadded) and its
// SHA-256, the only form that is stored. A fast hash is right here: the token
// is random, not a password, so there is nothing to brute-force.
func newAgentToken() (token string, hash []byte, err error) {
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw[:])
	return token, hashAgentToken(token), nil
}

func hashAgentToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
