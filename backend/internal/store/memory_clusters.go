package store

import (
	"bytes"
	"context"
	"sort"
	"time"
)

func copyCluster(c Cluster) Cluster {
	if c.NodeCount != nil {
		n := *c.NodeCount
		c.NodeCount = &n
	}
	if c.LastSeen != nil {
		t := *c.LastSeen
		c.LastSeen = &t
	}
	c.AgentTokenHash = bytes.Clone(c.AgentTokenHash)
	return c
}

// nameTakenLocked and tokenTakenLocked mirror the unique indexes; the caller holds s.mu.
func (s *MemoryStore) nameTakenLocked(name string) bool {
	for _, c := range s.clusters {
		if c.Name == name {
			return true
		}
	}
	return false
}

func (s *MemoryStore) tokenTakenLocked(hash []byte) bool {
	for _, c := range s.clusters {
		if len(c.AgentTokenHash) > 0 && bytes.Equal(c.AgentTokenHash, hash) {
			return true
		}
	}
	return false
}

func (s *MemoryStore) inClusterLocked() (Cluster, bool) {
	for _, c := range s.clusters {
		if c.Mode == ClusterModeInCluster {
			return c, true
		}
	}
	return Cluster{}, false
}

func (s *MemoryStore) ListClusters(ctx context.Context) ([]Cluster, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Cluster, 0, len(s.clusters))
	for _, c := range s.clusters {
		out = append(out, copyCluster(c))
	}
	sort.Slice(out, func(i, j int) bool {
		iIn, jIn := out[i].Mode == ClusterModeInCluster, out[j].Mode == ClusterModeInCluster
		if iIn != jIn {
			return iIn
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func (s *MemoryStore) ClusterByID(ctx context.Context, id string) (Cluster, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[id]
	if !ok {
		return Cluster{}, ErrNotFound
	}
	return copyCluster(c), nil
}

func (s *MemoryStore) CreateAgentCluster(ctx context.Context, name, environment string, tokenHash []byte) (Cluster, error) {
	if err := validEnvironment(environment); err != nil {
		return Cluster{}, err
	}
	if err := validTokenHash(tokenHash); err != nil {
		return Cluster{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nameTakenLocked(name) || s.tokenTakenLocked(tokenHash) {
		return Cluster{}, ErrConflict
	}
	c := Cluster{
		ID: s.nextID("cluster"), Name: name, Environment: environment, Mode: ClusterModeAgent,
		Status: ClusterStatusPending, CreatedAt: time.Now().UTC(), AgentTokenHash: bytes.Clone(tokenHash),
	}
	s.clusters[c.ID] = c
	return copyCluster(c), nil
}

func (s *MemoryStore) UpsertInClusterCluster(ctx context.Context, name string) (Cluster, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.inClusterLocked(); ok {
		return copyCluster(c), nil
	}
	if s.nameTakenLocked(name) {
		return Cluster{}, ErrConflict
	}
	c := Cluster{
		ID: s.nextID("cluster"), Name: name, Environment: inClusterEnvironment, Mode: ClusterModeInCluster,
		Status: ClusterStatusPending, CreatedAt: time.Now().UTC(),
	}
	s.clusters[c.ID] = c
	return copyCluster(c), nil
}

func (s *MemoryStore) UpdateClusterHealth(ctx context.Context, id, status, k8sVersion string, nodeCount int, seen time.Time) error {
	if err := validClusterStatus(status); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[id]
	if !ok {
		return ErrNotFound
	}
	seen = seen.UTC()
	c.Status, c.K8sVersion, c.NodeCount, c.LastSeen = status, k8sVersion, &nodeCount, &seen
	s.clusters[id] = c
	return nil
}

func (s *MemoryStore) ClusterByAgentTokenHash(ctx context.Context, tokenHash []byte) (Cluster, error) {
	if len(tokenHash) == 0 {
		return Cluster{}, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.clusters {
		if len(c.AgentTokenHash) > 0 && bytes.Equal(c.AgentTokenHash, tokenHash) {
			return copyCluster(c), nil
		}
	}
	return Cluster{}, ErrNotFound
}

func (s *MemoryStore) RotateAgentToken(ctx context.Context, id string, tokenHash []byte) error {
	if err := validTokenHash(tokenHash); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[id]
	if !ok {
		return ErrNotFound
	}
	if c.Mode == ClusterModeInCluster {
		return ErrConflict
	}
	if s.tokenTakenLocked(tokenHash) {
		return ErrConflict
	}
	c.AgentTokenHash = bytes.Clone(tokenHash)
	s.clusters[id] = c
	return nil
}

func (s *MemoryStore) DeleteCluster(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[id]
	if !ok {
		return ErrNotFound
	}
	if c.Mode == ClusterModeInCluster {
		return ErrConflict
	}
	delete(s.clusters, id)
	return nil
}
