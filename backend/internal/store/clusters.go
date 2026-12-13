package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	ClusterModeInCluster = "in_cluster"
	ClusterModeAgent     = "agent"

	ClusterStatusPending      = "pending"
	ClusterStatusConnected    = "connected"
	ClusterStatusDegraded     = "degraded"
	ClusterStatusDisconnected = "disconnected"
)

type Cluster struct {
	ID, Name, Environment, Mode, Status, K8sVersion string // Environment: production|staging|development; Mode: in_cluster|agent; Status: pending|connected|degraded|disconnected
	NodeCount                                       *int
	LastSeen                                        *time.Time
	CreatedAt                                       time.Time
	AgentTokenHash                                  []byte `json:"-"` // never serialized
}

type ClusterStore interface {
	ListClusters(ctx context.Context) ([]Cluster, error) // in_cluster first, then by name
	ClusterByID(ctx context.Context, id string) (Cluster, error)
	// CreateAgentCluster adds a cluster in status "pending". ErrConflict on a duplicate name.
	CreateAgentCluster(ctx context.Context, name, environment string, tokenHash []byte) (Cluster, error)
	// UpsertInClusterCluster is an idempotent seed: there is at most one
	// in_cluster row ever, and an existing one is returned unchanged (even if
	// name differs). ErrConflict if an agent cluster already owns the name.
	UpsertInClusterCluster(ctx context.Context, name string) (Cluster, error)
	// UpdateClusterHealth returns ErrNotFound if the cluster is gone, so a
	// heartbeat for a deleted cluster is distinguishable from success.
	UpdateClusterHealth(ctx context.Context, id, status, k8sVersion string, nodeCount int, seen time.Time) error
	ClusterByAgentTokenHash(ctx context.Context, tokenHash []byte) (Cluster, error) // ErrNotFound
	RotateAgentToken(ctx context.Context, id string, tokenHash []byte) error        // ErrConflict for in_cluster, ErrNotFound if missing
	DeleteCluster(ctx context.Context, id string) error                             // ErrConflict for in_cluster, ErrNotFound if missing
}

// The in-cluster row has no environment of its own to report; "development"
// is the neutral label rather than claiming a tier the backend cannot know.
const inClusterEnvironment = "development"

func validEnvironment(env string) error {
	switch env {
	case "production", "staging", "development":
		return nil
	}
	return fmt.Errorf("invalid environment %q: want production, staging or development", env)
}

func validClusterStatus(status string) error {
	switch status {
	case ClusterStatusPending, ClusterStatusConnected, ClusterStatusDegraded, ClusterStatusDisconnected:
		return nil
	}
	return fmt.Errorf("invalid cluster status %q", status)
}

// An agent cluster with no token hash could never authenticate, and a NULL
// hash would be indistinguishable from the in-cluster row.
func validTokenHash(hash []byte) error {
	if len(hash) == 0 {
		return errors.New("agent token hash is empty")
	}
	return nil
}
