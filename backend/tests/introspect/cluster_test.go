package introspect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/introspect"
)

var bg = context.Background()

// --- builders ----------------------------------------------------------------

func runningPod(ns, name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
		},
	}
}

func withStatus(p *corev1.Pod, cs corev1.ContainerStatus) *corev1.Pod {
	cs.Name = "app"
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	return p
}

func waiting(reason, message string) corev1.ContainerState {
	return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}}
}

func lastTerminated(reason string) corev1.ContainerState {
	return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: 137}}
}

func deployment(ns, name string, desired, ready int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: appsv1.DeploymentSpec{
			Replicas: &desired,
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "nginx:1.27"}}}},
		},
		Status: appsv1.DeploymentStatus{ReadyReplicas: ready, AvailableReplicas: ready, UpdatedReplicas: ready},
	}
}

func node(name string, ready corev1.ConditionStatus, pressure ...corev1.NodeConditionType) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
		Status: corev1.NodeStatus{
			NodeInfo:    corev1.NodeSystemInfo{KubeletVersion: "v1.31.0"},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: ready},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse},
			},
		},
	}
	for _, p := range pressure {
		for i := range n.Status.Conditions {
			if n.Status.Conditions[i].Type == p {
				n.Status.Conditions[i].Status = corev1.ConditionTrue
			}
		}
		if p == corev1.NodePIDPressure {
			n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: p, Status: corev1.ConditionTrue})
		}
	}
	return n
}

func mustPods(t *testing.T, cs *fake.Clientset, ns string, unhealthyOnly bool, limit int) introspect.PodList {
	t.Helper()
	l, err := introspect.ListPods(bg, cs, ns, unhealthyOnly, limit)
	if err != nil {
		t.Fatalf("ListPods: %v", err)
	}
	return l
}

func podNames(l introspect.PodList) []string {
	var out []string
	for _, p := range l.Items {
		out = append(out, p.Namespace+"/"+p.Name)
	}
	return out
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// --- pods ----------------------------------------------------------------------

func TestListPods_UnhealthyFirstThenNamespaceThenName(t *testing.T) {
	cs := fake.NewSimpleClientset(
		runningPod("app", "aa-ok"),
		runningPod("aaa", "ok2"),
		withStatus(runningPod("zzz", "crash"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "")}),
		withStatus(runningPod("app", "bad"), corev1.ContainerStatus{State: waiting("ImagePullBackOff", "")}),
	)
	got := mustPods(t, cs, "", false, 0)
	eq(t, "order", podNames(got), []string{"app/bad", "zzz/crash", "aaa/ok2", "app/aa-ok"})
	if got.Total != 4 || got.Truncated {
		t.Errorf("total=%d truncated=%v", got.Total, got.Truncated)
	}
}

func TestListPods_StatusReasonDerivation(t *testing.T) {
	unschedulable := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "d", Name: "p"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: insufficient memory."},
		}},
	}
	completed := runningPod("d", "p")
	completed.Status.Phase = corev1.PodSucceeded
	completed.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: lastTerminated("Completed")}}
	evicted := runningPod("d", "p")
	evicted.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory."}
	initStuck := runningPod("d", "p")
	initStuck.Status.Phase = corev1.PodPending
	initStuck.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "init", State: waiting("ImagePullBackOff", "")}}
	notReady := runningPod("d", "p")
	notReady.Status.ContainerStatuses[0].Ready = false
	terminating := runningPod("d", "p")
	now := metav1.Now()
	terminating.DeletionTimestamp = &now

	cases := []struct {
		name        string
		pod         *corev1.Pod
		status      string
		unhealthy   bool
		wantMessage string
	}{
		{"running and ready", runningPod("d", "p"), "Running", false, ""},
		{"crash loop", withStatus(runningPod("d", "p"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "back-off 5m0s restarting failed container"), LastTerminationState: lastTerminated("Error")}), "CrashLoopBackOff", true, "back-off 5m0s restarting failed container"},
		{"image pull", withStatus(runningPod("d", "p"), corev1.ContainerStatus{State: waiting("ImagePullBackOff", "")}), "ImagePullBackOff", true, ""},
		{"oom via last state", withStatus(runningPod("d", "p"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", ""), LastTerminationState: lastTerminated("OOMKilled")}), "OOMKilled", true, ""},
		{"oom terminated now", withStatus(runningPod("d", "p"), corev1.ContainerStatus{State: lastTerminated("OOMKilled")}), "OOMKilled", true, ""},
		{"pending unschedulable", unschedulable, "Unschedulable", true, "0/3 nodes are available: insufficient memory."},
		{"completed", completed, "Completed", false, ""},
		{"evicted", evicted, "Evicted", true, "The node was low on resource: memory."},
		{"init container stuck", initStuck, "Init:ImagePullBackOff", true, ""},
		{"running but not ready", notReady, "NotReady", true, ""},
		{"terminating", terminating, "Terminating", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := mustPods(t, fake.NewSimpleClientset(tc.pod), "", false, 0)
			if len(l.Items) != 1 {
				t.Fatalf("items = %d", len(l.Items))
			}
			it := l.Items[0]
			if it.Status != tc.status || it.Message != tc.wantMessage {
				t.Errorf("status=%q message=%q, want %q / %q", it.Status, it.Message, tc.status, tc.wantMessage)
			}
			onlyBad := mustPods(t, fake.NewSimpleClientset(tc.pod), "", true, 0)
			if (len(onlyBad.Items) == 1) != tc.unhealthy {
				t.Errorf("unhealthy_only kept %d items, unhealthy=%v", len(onlyBad.Items), tc.unhealthy)
			}
		})
	}
}

func TestListPods_ReportsReadyRestartsNodePhaseAndAge(t *testing.T) {
	p := runningPod("shop", "web-1")
	p.CreationTimestamp = metav1.NewTime(time.Now().Add(-3 * time.Hour))
	p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "sidecar"})
	p.Status.ContainerStatuses = []corev1.ContainerStatus{
		{Name: "app", Ready: true, RestartCount: 2},
		{Name: "sidecar", Ready: false, RestartCount: 3, State: waiting("CrashLoopBackOff", "")},
	}
	it := mustPods(t, fake.NewSimpleClientset(p), "", false, 0).Items[0]
	if it.Namespace != "shop" || it.Name != "web-1" || it.Phase != "Running" || it.Ready != "1/2" ||
		it.Restarts != 5 || it.Node != "node-1" || it.Age != "3h" {
		t.Errorf("unexpected item: %+v", it)
	}
}

func TestListPods_TruncatesAtTheLimitAndClampsIt(t *testing.T) {
	var objs []runtime.Object
	for i := 0; i < 205; i++ {
		objs = append(objs, runningPod("d", fmt.Sprintf("p%03d", i)))
	}
	cs := fake.NewSimpleClientset(objs...)

	got := mustPods(t, cs, "", false, 3)
	if len(got.Items) != 3 || got.Total != 205 || !got.Truncated {
		t.Errorf("limit 3: items=%d total=%d truncated=%v", len(got.Items), got.Total, got.Truncated)
	}
	if got := mustPods(t, cs, "", false, 0); len(got.Items) != 100 || !got.Truncated {
		t.Errorf("default limit: items=%d truncated=%v, want 100 true", len(got.Items), got.Truncated)
	}
	if got := mustPods(t, cs, "", false, 5000); len(got.Items) != 200 || got.Total != 205 || !got.Truncated {
		t.Errorf("hard max: items=%d total=%d truncated=%v, want 200 205 true", len(got.Items), got.Total, got.Truncated)
	}
	exact := fake.NewSimpleClientset(runningPod("d", "a"), runningPod("d", "b"))
	if got := mustPods(t, exact, "", false, 2); len(got.Items) != 2 || got.Truncated {
		t.Errorf("exactly at the limit must not be truncated: items=%d truncated=%v", len(got.Items), got.Truncated)
	}
}

func TestListPods_FiltersByNamespaceAndHealth(t *testing.T) {
	cs := fake.NewSimpleClientset(
		runningPod("a", "ok"),
		withStatus(runningPod("a", "bad"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "")}),
		withStatus(runningPod("b", "other-bad"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "")}),
	)
	eq(t, "namespace a", podNames(mustPods(t, cs, "a", false, 0)), []string{"a/bad", "a/ok"})
	eq(t, "unhealthy only", podNames(mustPods(t, cs, "", true, 0)), []string{"a/bad", "b/other-bad"})
	got := mustPods(t, cs, "a", true, 0)
	eq(t, "namespace a unhealthy", podNames(got), []string{"a/bad"})
	if got.Total != 1 {
		t.Errorf("total counts matching pods only, got %d", got.Total)
	}
}

func TestListPods_LongMessagesAreTruncatedToTwoHundredChars(t *testing.T) {
	long := strings.Repeat("é", 500) + "\nsecond line"
	p := withStatus(runningPod("d", "p"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", long)})
	it := mustPods(t, fake.NewSimpleClientset(p), "", false, 0).Items[0]
	if n := utf8.RuneCountInString(it.Message); n != 200 {
		t.Errorf("message length = %d runes, want 200", n)
	}
	if strings.Contains(it.Message, "\n") {
		t.Errorf("message must be a single line: %q", it.Message)
	}
}

func TestListPods_NeverEmitsEnvValuesLabelsOrAnnotations(t *testing.T) {
	p := runningPod("d", "p")
	p.Labels = map[string]string{"secret-label": "label-value-xyz"}
	p.Annotations = map[string]string{"secret-annotation": "annotation-value-xyz"}
	p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "hunter2-xyz"}}
	l := mustPods(t, fake.NewSimpleClientset(p), "", false, 0)
	raw, _ := json.Marshal(l)
	for _, leak := range []string{"hunter2-xyz", "DB_PASSWORD", "label-value-xyz", "annotation-value-xyz"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("output leaks %q: %s", leak, raw)
		}
	}
}

func TestListPods_ConsumesEveryPageButStopsAtTheScanCap(t *testing.T) {
	page := func(n int) *corev1.PodList {
		l := &corev1.PodList{}
		for i := 0; i < n; i++ {
			l.Items = append(l.Items, *runningPod("d", fmt.Sprintf("p%d", i)))
		}
		return l
	}

	paged := fake.NewSimpleClientset()
	calls := 0
	paged.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls == 1 {
			l := page(2)
			l.Continue = "more"
			return true, l, nil
		}
		return true, page(3), nil
	})
	if got := mustPods(t, paged, "", false, 0); calls != 2 || got.Total != 5 || got.Truncated {
		t.Errorf("two pages: calls=%d total=%d truncated=%v", calls, got.Total, got.Truncated)
	}

	endless := fake.NewSimpleClientset()
	calls = 0
	endless.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		calls++
		l := page(500)
		l.Continue = "more"
		return true, l, nil
	})
	got := mustPods(t, endless, "", false, 10)
	if calls != 10 || got.Total != 5000 || !got.Truncated {
		t.Errorf("endless list: calls=%d total=%d truncated=%v, want 10 5000 true", calls, got.Total, got.Truncated)
	}
}

// --- deployments ------------------------------------------------------------------

func TestListDeployments_UnhealthyFirstAndFilters(t *testing.T) {
	one := deployment("b", "defaulted", 1, 1)
	one.Spec.Replicas = nil // the API defaults an unset replica count to 1
	cs := fake.NewSimpleClientset(
		deployment("a", "ok", 2, 2),
		deployment("b", "degraded", 3, 1),
		deployment("a", "down", 2, 0),
		one,
	)
	l, err := introspect.ListDeployments(bg, cs, "", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range l.Items {
		names = append(names, d.Namespace+"/"+d.Name)
	}
	eq(t, "order", names, []string{"a/down", "b/degraded", "a/ok", "b/defaulted"})
	d := l.Items[1]
	if d.Ready != "1/3" || d.UpToDate != 1 || d.Available != 1 || len(d.Images) != 1 || d.Images[0] != "nginx:1.27" {
		t.Errorf("unexpected item: %+v", d)
	}

	bad, _ := introspect.ListDeployments(bg, cs, "", true, 0)
	if len(bad.Items) != 2 || bad.Total != 2 {
		t.Errorf("unhealthy only = %+v", bad)
	}
	ns, _ := introspect.ListDeployments(bg, cs, "b", false, 1)
	if len(ns.Items) != 1 || ns.Total != 2 || !ns.Truncated || ns.Items[0].Name != "degraded" {
		t.Errorf("namespace b limit 1 = %+v", ns)
	}
}

// --- nodes -------------------------------------------------------------------------

func TestListNodes_ReportsReadinessRolesPressureAndAllocatable(t *testing.T) {
	cs := fake.NewSimpleClientset(
		node("n-ok", corev1.ConditionTrue),
		node("n-pressure", corev1.ConditionTrue, corev1.NodeMemoryPressure, corev1.NodePIDPressure),
		node("n-down", corev1.ConditionUnknown),
	)
	l, err := introspect.ListNodes(bg, cs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range l.Items {
		names = append(names, n.Name)
	}
	eq(t, "order", names, []string{"n-down", "n-pressure", "n-ok"})

	down, pressure, ok := l.Items[0], l.Items[1], l.Items[2]
	if down.Ready != "Unknown" || ok.Ready != "True" {
		t.Errorf("ready: down=%q ok=%q", down.Ready, ok.Ready)
	}
	eq(t, "pressure", pressure.Pressure, []string{"MemoryPressure", "PIDPressure"})
	if len(ok.Pressure) != 0 {
		t.Errorf("healthy node reports pressure %v", ok.Pressure)
	}
	eq(t, "roles", ok.Roles, []string{"control-plane"})
	if ok.KubeletVersion != "v1.31.0" || ok.AllocatableCPU != "4" || ok.AllocatableMemory != "8Gi" {
		t.Errorf("unexpected node: %+v", ok)
	}
}

func TestListNodes_CapsAtTwoHundred(t *testing.T) {
	var objs []runtime.Object
	for i := 0; i < 205; i++ {
		objs = append(objs, node(fmt.Sprintf("n%03d", i), corev1.ConditionTrue))
	}
	l, err := introspect.ListNodes(bg, fake.NewSimpleClientset(objs...))
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 200 || l.Total != 205 || !l.Truncated {
		t.Errorf("items=%d total=%d truncated=%v", len(l.Items), l.Total, l.Truncated)
	}
}

// --- namespaces ----------------------------------------------------------------------

func TestListNamespaces_ReportsPhaseAndPodCount(t *testing.T) {
	cs := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "empty"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceActive}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "going"}, Status: corev1.NamespaceStatus{Phase: corev1.NamespaceTerminating}},
		runningPod("shop", "a"), runningPod("shop", "b"), runningPod("going", "c"),
	)
	got, err := introspect.ListNamespaces(bg, cs)
	if err != nil {
		t.Fatal(err)
	}
	want := []introspect.NamespaceSummary{
		{Name: "empty", Phase: "Active", PodCount: 0},
		{Name: "going", Phase: "Terminating", PodCount: 1},
		{Name: "shop", Phase: "Active", PodCount: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("namespace %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// --- overview --------------------------------------------------------------------------

func TestClusterOverview_CountsAndTopUnhealthy(t *testing.T) {
	objs := []runtime.Object{
		node("n1", corev1.ConditionTrue), node("n2", corev1.ConditionTrue), node("n3", corev1.ConditionFalse),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "b"}},
		runningPod("a", "ok1"), runningPod("a", "ok2"),
	}
	pending := runningPod("a", "pending")
	pending.Status = corev1.PodStatus{Phase: corev1.PodPending}
	objs = append(objs, pending)
	for i := 0; i < 25; i++ {
		objs = append(objs, withStatus(runningPod("b", fmt.Sprintf("crash%02d", i)), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "")}))
	}
	objs = append(objs, deployment("a", "fine", 1, 1))
	for i := 0; i < 12; i++ {
		objs = append(objs, deployment("b", fmt.Sprintf("broken%02d", i), 2, 0))
	}

	ov, err := introspect.ClusterOverview(bg, fake.NewSimpleClientset(objs...))
	if err != nil {
		t.Fatal(err)
	}
	if ov.Nodes.Ready != 2 || ov.Nodes.Total != 3 || ov.Namespaces != 2 {
		t.Errorf("nodes=%+v namespaces=%d", ov.Nodes, ov.Namespaces)
	}
	if ov.Pods.Total != 28 || ov.Pods.ByPhase["Running"] != 27 || ov.Pods.ByPhase["Pending"] != 1 || ov.Pods.Unhealthy != 26 {
		t.Errorf("pods = %+v", ov.Pods)
	}
	if ov.Deployments.Total != 13 || ov.Deployments.Healthy != 1 || ov.Deployments.Unhealthy != 12 {
		t.Errorf("deployments = %+v", ov.Deployments)
	}
	if len(ov.UnhealthyPods) != 20 || len(ov.UnhealthyDeployments) != 10 {
		t.Errorf("top lists: pods=%d deployments=%d, want 20 and 10", len(ov.UnhealthyPods), len(ov.UnhealthyDeployments))
	}
	if ov.UnhealthyPods[0].Name != "pending" || ov.UnhealthyPods[1].Name != "crash00" {
		t.Errorf("unhealthy pods are not sorted namespace/name: %s, %s", ov.UnhealthyPods[0].Name, ov.UnhealthyPods[1].Name)
	}
	if ov.Partial {
		t.Error("a small cluster is not partial")
	}
}

func TestClusterOverview_EmptyClusterHasEmptyListsNotNull(t *testing.T) {
	ov, err := introspect.ClusterOverview(bg, fake.NewSimpleClientset())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ov)
	for _, want := range []string{`"unhealthy_pods":[]`, `"unhealthy_deployments":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("want %s in %s", want, raw)
		}
	}
}

// failList makes every List of one resource ("nodes", "pods", ...) fail the
// way an API server answers a service account that lacks the RBAC rule.
func failList(cs *fake.Clientset, resources ...string) {
	for _, r := range resources {
		cs.PrependReactor("list", r, func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("%s is forbidden: cannot list resource %q at the cluster scope", r, r)
		})
	}
}

func overviewObjects() []runtime.Object {
	broken := withStatus(runningPod("b", "crash"), corev1.ContainerStatus{State: waiting("CrashLoopBackOff", "")})
	return []runtime.Object{
		node("n1", corev1.ConditionTrue), node("n2", corev1.ConditionFalse),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "b"}},
		runningPod("a", "ok"), broken, deployment("a", "fine", 1, 1), deployment("b", "broken", 2, 0),
	}
}

func TestClusterOverview_OneFailingListStillReturnsTheOthersAndNamesTheSectionThatFailed(t *testing.T) {
	cs := fake.NewSimpleClientset(overviewObjects()...)
	failList(cs, "nodes")

	ov, err := introspect.ClusterOverview(bg, cs)
	if err != nil {
		t.Fatalf("a missing node permission failed the whole overview: %v", err)
	}
	if len(ov.Errors) != 1 || !strings.HasPrefix(ov.Errors[0], "nodes: ") || !strings.Contains(ov.Errors[0], "forbidden") {
		t.Fatalf("errors = %q, want one entry naming nodes and the cause", ov.Errors)
	}
	if ov.Nodes != (introspect.NodeCounts{}) {
		t.Errorf("nodes = %+v, want zero for a section that could not be read", ov.Nodes)
	}
	if ov.Namespaces != 2 || ov.Pods.Total != 2 || ov.Pods.Unhealthy != 1 || ov.Deployments.Total != 2 || ov.Deployments.Unhealthy != 1 {
		t.Errorf("the other sections were lost: namespaces=%d pods=%+v deployments=%+v", ov.Namespaces, ov.Pods, ov.Deployments)
	}
	if len(ov.UnhealthyPods) != 1 || ov.UnhealthyPods[0].Name != "crash" || len(ov.UnhealthyDeployments) != 1 {
		t.Errorf("worst offenders = %+v / %+v", ov.UnhealthyPods, ov.UnhealthyDeployments)
	}
}

func TestClusterOverview_EachSectionReportsItsOwnFailure(t *testing.T) {
	for section, resource := range map[string]string{"nodes": "nodes", "namespaces": "namespaces", "pods": "pods", "deployments": "deployments"} {
		cs := fake.NewSimpleClientset(overviewObjects()...)
		failList(cs, resource)
		ov, err := introspect.ClusterOverview(bg, cs)
		if err != nil {
			t.Fatalf("%s: %v", section, err)
		}
		if len(ov.Errors) != 1 || !strings.HasPrefix(ov.Errors[0], section+": ") {
			t.Errorf("%s: errors = %q", section, ov.Errors)
		}
	}
}

func TestClusterOverview_AFailedPodListLeavesNoMisleadingZeroLists(t *testing.T) {
	cs := fake.NewSimpleClientset(overviewObjects()...)
	failList(cs, "pods", "deployments")

	ov, err := introspect.ClusterOverview(bg, cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Errors) != 2 {
		t.Fatalf("errors = %q", ov.Errors)
	}
	raw, _ := json.Marshal(ov)
	for _, want := range []string{`"unhealthy_pods":[]`, `"unhealthy_deployments":[]`, `"errors":["pods: `, `"deployments: `} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("want %s in %s", want, raw)
		}
	}
	if ov.Pods.Total != 0 || ov.Deployments.Total != 0 || ov.Nodes.Total != 2 {
		t.Errorf("pods=%+v deployments=%+v nodes=%+v", ov.Pods, ov.Deployments, ov.Nodes)
	}
}

func TestClusterOverview_TheErrorsFieldIsOmittedWhenEverythingWasRead(t *testing.T) {
	ov, err := introspect.ClusterOverview(bg, fake.NewSimpleClientset(overviewObjects()...))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(ov)
	if strings.Contains(string(raw), `"errors"`) {
		t.Errorf("a clean overview carries an errors field: %s", raw)
	}
}

func TestClusterOverview_ErrorTextIsOneShortLine(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("list", "nodes", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("first line\n%s", strings.Repeat("x", 5000))
	})
	ov, err := introspect.ClusterOverview(bg, cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Errors) != 1 || strings.Contains(ov.Errors[0], "\n") || utf8.RuneCountInString(ov.Errors[0]) > 230 {
		t.Errorf("errors = %q", ov.Errors)
	}
}

func TestListFunctions_SurfaceAPIErrors(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("list", "*", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})
	if _, err := introspect.ListPods(bg, cs, "", false, 0); err == nil {
		t.Error("ListPods swallowed the error")
	}
	if _, err := introspect.ListDeployments(bg, cs, "", false, 0); err == nil {
		t.Error("ListDeployments swallowed the error")
	}
	if _, err := introspect.ListNodes(bg, cs); err == nil {
		t.Error("ListNodes swallowed the error")
	}
	if _, err := introspect.ListNamespaces(bg, cs); err == nil {
		t.Error("ListNamespaces swallowed the error")
	}
	if _, err := introspect.ClusterOverview(bg, cs); err == nil {
		t.Error("ClusterOverview swallowed the error")
	}
}
