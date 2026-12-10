// Package clusterhealth keeps the clusters table honest: it seeds the row for
// the cluster the backend runs in and refreshes its status, version and node
// count on a timer, and it marks agent clusters disconnected when their
// heartbeats stop.
package clusterhealth

import (
	"context"
	"errors"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/store"
)

const (
	// DefaultInterval is how often the in-cluster row is refreshed.
	DefaultInterval = 60 * time.Second
	// DefaultStaleAfter is how long an agent may go without a heartbeat
	// before it is shown as disconnected. Agents beat about once a minute, so
	// three minutes tolerates two missed beats.
	DefaultStaleAfter = 3 * time.Minute

	// nodeListLimit caps the node list: only the count is wanted, and a huge
	// cluster should not make every refresh a large response.
	nodeListLimit = 500
	// callTimeout bounds each Kubernetes call so one hung API server cannot
	// stall the loop.
	callTimeout = 15 * time.Second
	// maxVersionLen mirrors what the heartbeat endpoint accepts from agents.
	maxVersionLen = 64
)

// RunInCluster seeds the in-cluster row (retrying until it can) and then
// refreshes it every interval, sweeping stale agents on the same tick. It
// checks once immediately, blocks until ctx is cancelled, and is meant to be
// started with `go`. interval <= 0 means DefaultInterval.
func RunInCluster(ctx context.Context, st store.ClusterStore, clientset kubernetes.Interface, name string, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultInterval
	}
	var clusterID string
	tick := func() {
		now := time.Now().UTC()
		if clusterID == "" {
			c, err := st.UpsertInClusterCluster(ctx, name)
			if err != nil {
				// A database blip heals on a later tick; a name owned by an
				// agent cluster does not, and keeps logging until an admin
				// renames or deletes that cluster.
				if ctx.Err() == nil {
					slog.Error("clusterhealth: seed in-cluster row", "name", name, "error", err)
				}
			} else {
				clusterID = c.ID
			}
		}
		if clusterID != "" {
			if _, err := CheckInCluster(ctx, st, clientset, clusterID, now); err != nil && ctx.Err() == nil {
				if errors.Is(err, store.ErrNotFound) {
					// The row is gone (database restored or reset): forget the
					// cached ID so the next tick seeds it again.
					slog.Warn("clusterhealth: in-cluster row disappeared, re-seeding it", "name", name)
					clusterID = ""
				} else {
					slog.Error("clusterhealth: refresh in-cluster row", "error", err)
				}
			}
		}
		if _, err := MarkStaleAgents(ctx, st, DefaultStaleAfter, now); err != nil && ctx.Err() == nil {
			slog.Error("clusterhealth: sweep stale agents", "error", err)
		}
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		tick()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// CheckInCluster reads the API server's version and node count once and
// records the result for the cluster. It returns the status it recorded.
//
//	connected     version and node list both read
//	degraded      version read, node list failed (usually RBAC): the cluster
//	              is reachable, so last_seen moves, but the count is stale
//	disconnected  version call failed: nothing about the cluster is known
//
// UpdateClusterHealth always writes a version, a count and a time, so facts
// that could not be read are carried over from the stored row rather than
// replaced with zero values, and last_seen only moves when the cluster was
// actually reached.
func CheckInCluster(ctx context.Context, st store.ClusterStore, clientset kubernetes.Interface, clusterID string, now time.Time) (string, error) {
	prev, err := st.ClusterByID(ctx, clusterID)
	if err != nil {
		return "", err
	}
	version, nodes, status := prev.K8sVersion, 0, store.ClusterStatusDisconnected
	if prev.NodeCount != nil {
		nodes = *prev.NodeCount
	}
	seen := now
	if prev.LastSeen != nil {
		seen = *prev.LastSeen
	}

	v, verr := serverVersion(ctx, clientset)
	if verr == nil {
		seen = now
		version = v
		status = store.ClusterStatusDegraded
		listCtx, cancel := context.WithTimeout(ctx, callTimeout)
		list, lerr := clientset.CoreV1().Nodes().List(listCtx, metav1.ListOptions{Limit: nodeListLimit})
		cancel()
		if lerr == nil {
			nodes = len(list.Items)
			status = store.ClusterStatusConnected
		} else if ctx.Err() == nil {
			slog.Warn("clusterhealth: cannot list nodes, reporting degraded", "error", lerr)
		}
	} else if ctx.Err() == nil {
		slog.Warn("clusterhealth: cannot reach the API server, reporting disconnected", "error", verr)
	}
	if err := st.UpdateClusterHealth(ctx, clusterID, status, version, nodes, seen); err != nil {
		return "", err
	}
	return status, nil
}

// serverVersion calls Discovery().ServerVersion, which takes no context, in a
// goroutine so a hung API server cannot outlast ctx or callTimeout.
func serverVersion(ctx context.Context, clientset kubernetes.Interface) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1) // buffered: the goroutine can finish after we give up
	go func() {
		info, err := clientset.Discovery().ServerVersion()
		if err != nil {
			ch <- result{err: err}
			return
		}
		ch <- result{v: truncate(info.GitVersion, maxVersionLen)}
	}()
	timeout := time.NewTimer(callTimeout)
	defer timeout.Stop()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timeout.C:
		return "", errors.New("timed out reading the server version")
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// MarkStaleAgents flips agent clusters that have heartbeated before but not
// within staleAfter (<= 0 means DefaultStaleAfter) to disconnected, keeping
// the version, node count and last_seen they last reported. It returns how
// many it flipped. Clusters that never heartbeated stay pending, already
// disconnected ones are left alone, and the in-cluster row belongs to
// CheckInCluster.
func MarkStaleAgents(ctx context.Context, st store.ClusterStore, staleAfter time.Duration, now time.Time) (int, error) {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	clusters, err := st.ListClusters(ctx)
	if err != nil {
		return 0, err
	}
	flipped := 0
	for _, c := range clusters {
		if c.Mode != store.ClusterModeAgent || c.LastSeen == nil {
			continue
		}
		if c.Status != store.ClusterStatusConnected && c.Status != store.ClusterStatusDegraded {
			continue
		}
		if now.Sub(*c.LastSeen) <= staleAfter {
			continue
		}
		nodes := 0
		if c.NodeCount != nil {
			nodes = *c.NodeCount
		}
		err := st.UpdateClusterHealth(ctx, c.ID, store.ClusterStatusDisconnected, c.K8sVersion, nodes, *c.LastSeen)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue // deleted since the listing
		case err != nil:
			return flipped, err
		}
		flipped++
	}
	return flipped, nil
}
