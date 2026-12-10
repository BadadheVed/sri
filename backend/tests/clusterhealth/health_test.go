package clusterhealth_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	corev1 "k8s.io/api/core/v1"

	"sre-platform/backend/internal/clusterhealth"
	"sre-platform/backend/internal/store"
)

var t0 = time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)

func node(name string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func fakeCluster(v string, nodes ...string) *fake.Clientset {
	var objs []runtime.Object
	for _, n := range nodes {
		objs = append(objs, node(n))
	}
	cs := fake.NewSimpleClientset(objs...)
	cs.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{GitVersion: v}
	return cs
}

func failVersion(cs *fake.Clientset, err error) {
	cs.PrependReactor("get", "version", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, err })
}

func failNodes(cs *fake.Clientset, err error) {
	cs.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, err })
}

func forbidden() error {
	return kerrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("rbac"))
}

func seed(t *testing.T) (*store.MemoryStore, store.Cluster) {
	t.Helper()
	st := store.NewMemoryStore()
	c, err := st.UpsertInClusterCluster(context.Background(), "local")
	if err != nil {
		t.Fatal(err)
	}
	return st, c
}

func current(t *testing.T, st store.ClusterStore, id string) store.Cluster {
	t.Helper()
	c, err := st.ClusterByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCheckInCluster_ConnectedWhenVersionAndNodesRead(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2", "n1", "n2", "n3")
	status, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0)
	if err != nil || status != store.ClusterStatusConnected {
		t.Fatalf("status %q err %v", status, err)
	}
	got := current(t, st, c.ID)
	if got.Status != "connected" || got.K8sVersion != "v1.30.2" || got.NodeCount == nil || *got.NodeCount != 3 {
		t.Fatalf("stored %+v (nodes %v)", got, got.NodeCount)
	}
	if got.LastSeen == nil || !got.LastSeen.Equal(t0) {
		t.Fatalf("last_seen %v, want %v", got.LastSeen, t0)
	}
}

func TestCheckInCluster_DegradedWhenNodesAreForbiddenButVersionReads(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2", "n1")
	failNodes(cs, forbidden())
	status, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0)
	if err != nil || status != store.ClusterStatusDegraded {
		t.Fatalf("status %q err %v", status, err)
	}
	got := current(t, st, c.ID)
	if got.Status != "degraded" || got.K8sVersion != "v1.30.2" {
		t.Fatalf("stored %+v", got)
	}
	if got.LastSeen == nil || !got.LastSeen.Equal(t0) {
		t.Fatalf("a degraded cluster was still reached; last_seen %v", got.LastSeen)
	}
}

// The count the store holds is the last one actually read; a failed list must
// not overwrite it with 0.
func TestCheckInCluster_ForbiddenNodesKeepTheLastKnownCount(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2", "n1", "n2")
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0); err != nil {
		t.Fatal(err)
	}
	failNodes(cs, forbidden())
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := current(t, st, c.ID)
	if got.Status != "degraded" || got.NodeCount == nil || *got.NodeCount != 2 {
		t.Fatalf("stored %+v (nodes %v)", got, got.NodeCount)
	}
}

func TestCheckInCluster_DisconnectedWhenTheVersionCallFails(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2", "n1", "n2")
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0); err != nil {
		t.Fatal(err)
	}
	failVersion(cs, errors.New("connection refused"))
	status, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0.Add(5*time.Minute))
	if err != nil || status != store.ClusterStatusDisconnected {
		t.Fatalf("status %q err %v", status, err)
	}
	got := current(t, st, c.ID)
	if got.Status != "disconnected" {
		t.Fatalf("stored %+v", got)
	}
	// What was last known stays, and last_seen is still the last time it was reached.
	if got.K8sVersion != "v1.30.2" || got.NodeCount == nil || *got.NodeCount != 2 {
		t.Fatalf("last known facts lost: %+v (nodes %v)", got, got.NodeCount)
	}
	if got.LastSeen == nil || !got.LastSeen.Equal(t0) {
		t.Fatalf("last_seen moved to %v although the cluster was not reached", got.LastSeen)
	}
}

func TestCheckInCluster_RecoversFromDisconnected(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2", "n1")
	failVersion(cs, errors.New("down"))
	if s, _ := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0); s != store.ClusterStatusDisconnected {
		t.Fatalf("status %q", s)
	}
	cs2 := fakeCluster("v1.30.2", "n1")
	if s, _ := clusterhealth.CheckInCluster(context.Background(), st, cs2, c.ID, t0.Add(time.Minute)); s != store.ClusterStatusConnected {
		t.Fatalf("status %q", s)
	}
}

func TestCheckInCluster_ReturnsStoreErrors(t *testing.T) {
	st, _ := seed(t)
	cs := fakeCluster("v1.30.2")
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, "no-such-cluster", t0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestCheckInCluster_ListsAtMost500Nodes(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster("v1.30.2")
	var limit int64 = -1
	cs.PrependReactor("list", "nodes", func(a k8stesting.Action) (bool, runtime.Object, error) {
		limit = a.(k8stesting.ListActionImpl).ListOptions.Limit
		return false, nil, nil
	})
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0); err != nil {
		t.Fatal(err)
	}
	if limit != 500 {
		t.Fatalf("node list limit = %d, want 500", limit)
	}
}

func TestCheckInCluster_TruncatesAnOverlongVersion(t *testing.T) {
	st, c := seed(t)
	cs := fakeCluster(strings.Repeat("v", 500))
	if _, err := clusterhealth.CheckInCluster(context.Background(), st, cs, c.ID, t0); err != nil {
		t.Fatal(err)
	}
	if n := len(current(t, st, c.ID).K8sVersion); n > 64 {
		t.Fatalf("stored a %d-byte version", n)
	}
}

// --- stale agents ------------------------------------------------------------

func agent(t *testing.T, st *store.MemoryStore, name, status string, lastSeen time.Time, nodes int) store.Cluster {
	t.Helper()
	c, err := st.CreateAgentCluster(context.Background(), name, "staging", []byte("hash-"+name))
	if err != nil {
		t.Fatal(err)
	}
	if status != "" {
		if err := st.UpdateClusterHealth(context.Background(), c.ID, status, "v1.29.0", nodes, lastSeen); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestMarkStaleAgents_FlipsOnlyConnectedAgentsPastTheThreshold(t *testing.T) {
	st, local := seed(t)
	if err := st.UpdateClusterHealth(context.Background(), local.ID, "connected", "v1.30", 1, t0.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	stale := agent(t, st, "stale", "connected", t0.Add(-4*time.Minute), 7)
	fresh := agent(t, st, "fresh", "connected", t0.Add(-2*time.Minute), 3)
	edge := agent(t, st, "edge", "connected", t0.Add(-3*time.Minute), 3) // exactly at the threshold: not stale yet
	degraded := agent(t, st, "degraded", "degraded", t0.Add(-10*time.Minute), 3)
	gone := agent(t, st, "gone", "disconnected", t0.Add(-time.Hour), 3)
	pending := agent(t, st, "pending", "", time.Time{}, 0) // never heartbeated

	n, err := clusterhealth.MarkStaleAgents(context.Background(), st, 3*time.Minute, t0)
	if err != nil || n != 2 {
		t.Fatalf("flipped %d, err %v; want the stale connected and stale degraded agents", n, err)
	}
	want := map[string]string{
		stale.ID: "disconnected", fresh.ID: "connected", edge.ID: "connected",
		degraded.ID: "disconnected", gone.ID: "disconnected", pending.ID: "pending",
		local.ID: "connected", // the in-cluster row is the health loop's, never swept
	}
	for id, status := range want {
		if got := current(t, st, id); got.Status != status {
			t.Errorf("%s (%s) = %s, want %s", got.Name, id, got.Status, status)
		}
	}
	// The sweep keeps what the agent last reported, including last_seen.
	got := current(t, st, stale.ID)
	if got.K8sVersion != "v1.29.0" || got.NodeCount == nil || *got.NodeCount != 7 || got.LastSeen == nil || !got.LastSeen.Equal(t0.Add(-4*time.Minute)) {
		t.Fatalf("sweep rewrote the agent's last report: %+v", got)
	}
}

func TestMarkStaleAgents_DefaultThresholdIsThreeMinutes(t *testing.T) {
	st, _ := seed(t)
	old := agent(t, st, "old", "connected", t0.Add(-3*time.Minute-time.Second), 1)
	if n, err := clusterhealth.MarkStaleAgents(context.Background(), st, 0, t0); err != nil || n != 1 {
		t.Fatalf("flipped %d, err %v", n, err)
	}
	if got := current(t, st, old.ID); got.Status != "disconnected" {
		t.Fatalf("status %s", got.Status)
	}
}

// --- the loop ------------------------------------------------------------------

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestRunInCluster_SeedsThenChecksOnEveryTickAndSweepsAgents(t *testing.T) {
	st := store.NewMemoryStore()
	cs := fakeCluster("v1.30.2", "n1", "n2")
	stale := agent(t, st, "stale", "connected", time.Now().Add(-time.Hour), 1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		clusterhealth.RunInCluster(ctx, st, cs, "kind-sage", 10*time.Millisecond)
	}()

	var local store.Cluster
	waitFor(t, "the seeded in-cluster row to report connected", func() bool {
		list, err := st.ListClusters(context.Background())
		if err != nil || len(list) == 0 {
			return false
		}
		local = list[0]
		return local.Mode == store.ClusterModeInCluster && local.Status == store.ClusterStatusConnected
	})
	if local.Name != "kind-sage" || local.NodeCount == nil || *local.NodeCount != 2 {
		t.Fatalf("seeded row %+v", local)
	}
	waitFor(t, "the stale agent to be swept", func() bool { return current(t, st, stale.ID).Status == "disconnected" })

	// A later outage is noticed on a later tick.
	failVersion(cs, errors.New("api server down"))
	waitFor(t, "the outage to show", func() bool { return current(t, st, local.ID).Status == "disconnected" })

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunInCluster did not return after its context was cancelled")
	}
}

func TestRunInCluster_KeepsRunningWhenTheStoreFails(t *testing.T) {
	// A store that cannot seed (name owned by an agent cluster) must not crash
	// or spin the loop; it retries and keeps stopping on cancel.
	st := store.NewMemoryStore()
	agent(t, st, "kind-sage", "", time.Time{}, 0)
	cs := fakeCluster("v1.30.2")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); clusterhealth.RunInCluster(ctx, st, cs, "kind-sage", 5*time.Millisecond) }()
	time.Sleep(40 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunInCluster did not return")
	}
	list, _ := st.ListClusters(context.Background())
	for _, c := range list {
		if c.Mode == store.ClusterModeInCluster {
			t.Fatalf("seeded an in-cluster row despite the name conflict: %+v", c)
		}
	}
}

func TestRunInCluster_ReturnsWhenCancelledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		clusterhealth.RunInCluster(ctx, store.NewMemoryStore(), fakeCluster("v1"), "x", time.Hour)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("did not return")
	}
}

// flakyRow reports the in-cluster row as gone once, the way a restored or
// reset database would, and counts how often it is seeded.
type flakyRow struct {
	store.ClusterStore
	mu      sync.Mutex
	upserts int
	gone    bool
}

func (f *flakyRow) UpsertInClusterCluster(ctx context.Context, name string) (store.Cluster, error) {
	f.mu.Lock()
	f.upserts++
	f.mu.Unlock()
	return f.ClusterStore.UpsertInClusterCluster(ctx, name)
}

func (f *flakyRow) ClusterByID(ctx context.Context, id string) (store.Cluster, error) {
	f.mu.Lock()
	gone := f.gone
	f.gone = false
	f.mu.Unlock()
	if gone {
		return store.Cluster{}, store.ErrNotFound
	}
	return f.ClusterStore.ClusterByID(ctx, id)
}

func (f *flakyRow) seeds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upserts
}

// The row ID is cached after the first seed; when the store later says the row
// is gone, the loop must seed it again instead of failing on every tick.
func TestRunInCluster_ReseedsWhenTheRowDisappears(t *testing.T) {
	st := &flakyRow{ClusterStore: store.NewMemoryStore()}
	cs := fakeCluster("v1.30.2", "n1")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); clusterhealth.RunInCluster(ctx, st, cs, "kind-sage", 10*time.Millisecond) }()

	waitFor(t, "the first seed", func() bool { return st.seeds() >= 1 })
	st.mu.Lock()
	st.gone = true
	st.mu.Unlock()
	waitFor(t, "a second seed after the row went missing", func() bool { return st.seeds() >= 2 })

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RunInCluster did not return")
	}
}
