package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const clusterColumns = `id::text, name, environment, mode, status, k8s_version, node_count, last_seen, created_at, agent_token_hash`

func scanCluster(row pgx.Row) (Cluster, error) {
	var c Cluster
	if err := row.Scan(&c.ID, &c.Name, &c.Environment, &c.Mode, &c.Status, &c.K8sVersion,
		&c.NodeCount, &c.LastSeen, &c.CreatedAt, &c.AgentTokenHash); err != nil {
		return Cluster{}, err
	}
	c.CreatedAt, c.LastSeen = utc(c.CreatedAt), utcPtr(c.LastSeen)
	return c, nil
}

func (s *PostgresStore) ListClusters(ctx context.Context) ([]Cluster, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+clusterColumns+` FROM clusters ORDER BY (mode = 'in_cluster') DESC, name COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Cluster
	for rows.Next() {
		c, err := scanCluster(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ClusterByID(ctx context.Context, id string) (Cluster, error) {
	c, err := scanCluster(s.pool.QueryRow(ctx, `SELECT `+clusterColumns+` FROM clusters WHERE id = $1`, id))
	if isNoRowsOrBadID(err) {
		return Cluster{}, ErrNotFound
	}
	return c, err
}

func (s *PostgresStore) CreateAgentCluster(ctx context.Context, name, environment string, tokenHash []byte) (Cluster, error) {
	if err := validEnvironment(environment); err != nil {
		return Cluster{}, err
	}
	if err := validTokenHash(tokenHash); err != nil {
		return Cluster{}, err
	}
	c, err := scanCluster(s.pool.QueryRow(ctx,
		`INSERT INTO clusters (name, environment, mode, agent_token_hash) VALUES ($1,$2,'agent',$3) RETURNING `+clusterColumns,
		name, environment, tokenHash))
	if pgErrCode(err) == pgUniqueViolation {
		return Cluster{}, ErrConflict
	}
	return c, err
}

func (s *PostgresStore) UpsertInClusterCluster(ctx context.Context, name string) (Cluster, error) {
	// DO NOTHING without a conflict target absorbs both the single-in_cluster
	// index and the name index, so concurrent seeds and restarts are safe.
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO clusters (name, environment, mode) VALUES ($1,$2,'in_cluster') ON CONFLICT DO NOTHING`,
		name, inClusterEnvironment); err != nil {
		return Cluster{}, err
	}
	c, err := scanCluster(s.pool.QueryRow(ctx, `SELECT `+clusterColumns+` FROM clusters WHERE mode = 'in_cluster'`))
	if errors.Is(err, pgx.ErrNoRows) {
		// The insert was skipped by the name index: an agent cluster owns it.
		return Cluster{}, ErrConflict
	}
	return c, err
}

func (s *PostgresStore) UpdateClusterHealth(ctx context.Context, id, status, k8sVersion string, nodeCount int, seen time.Time) error {
	if err := validClusterStatus(status); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE clusters SET status = $2, k8s_version = $3, node_count = $4, last_seen = $5 WHERE id = $1`,
		id, status, k8sVersion, nodeCount, seen)
	if pgErrCode(err) == pgInvalidText {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) ClusterByAgentTokenHash(ctx context.Context, tokenHash []byte) (Cluster, error) {
	if len(tokenHash) == 0 {
		return Cluster{}, ErrNotFound
	}
	c, err := scanCluster(s.pool.QueryRow(ctx,
		`SELECT `+clusterColumns+` FROM clusters WHERE agent_token_hash = $1`, tokenHash))
	if errors.Is(err, pgx.ErrNoRows) {
		return Cluster{}, ErrNotFound
	}
	return c, err
}

func (s *PostgresStore) RotateAgentToken(ctx context.Context, id string, tokenHash []byte) error {
	if err := validTokenHash(tokenHash); err != nil {
		return err
	}
	tag, err := s.pool.Exec(ctx,
		`UPDATE clusters SET agent_token_hash = $2 WHERE id = $1 AND mode = 'agent'`, id, tokenHash)
	if pgErrCode(err) == pgUniqueViolation {
		return ErrConflict
	}
	if err != nil {
		if pgErrCode(err) == pgInvalidText {
			return ErrNotFound
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.agentOnlyMiss(ctx, id)
	}
	return nil
}

func (s *PostgresStore) DeleteCluster(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM clusters WHERE id = $1 AND mode = 'agent'`, id)
	if pgErrCode(err) == pgInvalidText {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return s.agentOnlyMiss(ctx, id)
	}
	return nil
}

// agentOnlyMiss explains why an agent-only write matched nothing: the cluster
// is the in-cluster one (ErrConflict) or does not exist (ErrNotFound).
func (s *PostgresStore) agentOnlyMiss(ctx context.Context, id string) error {
	var mode string
	err := s.pool.QueryRow(ctx, `SELECT mode FROM clusters WHERE id = $1`, id).Scan(&mode)
	if isNoRowsOrBadID(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return ErrConflict
}
