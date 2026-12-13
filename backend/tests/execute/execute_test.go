package execute_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/execute"
)

// controlledPod is a pod owned by a ReplicaSet controller, the shape every
// Deployment-managed pod has.
func controlledPod(name string) *corev1.Pod {
	isController := true
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123", Controller: &isController}},
	}}
}

// podActions returns the recorded create/delete calls aimed at pods or their
// eviction subresource, as "verb/subresource" strings.
func podActions(clientset *fake.Clientset) []string {
	var out []string
	for _, a := range clientset.Actions() {
		if a.GetResource().Resource != "pods" || a.GetVerb() == "get" || a.GetVerb() == "list" {
			continue
		}
		out = append(out, a.GetVerb()+"/"+a.GetSubresource())
	}
	return out
}

// client-go's fake records an eviction as a create on pods/eviction and does
// not remove the pod, so the call itself is what is asserted.
func TestRestartPod_EvictsInsteadOfDeleting(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(controlledPod("web-1"))

	e := execute.NewExecutor(clientset)
	if err := e.RestartPod(ctx, "default", "web-1"); err != nil {
		t.Fatalf("RestartPod: %v", err)
	}

	if got := podActions(clientset); len(got) != 1 || got[0] != "create/eviction" {
		t.Fatalf("pod mutations = %v, want exactly [create/eviction] (never a delete)", got)
	}
	var ev *policyv1.Eviction
	for _, a := range clientset.Actions() {
		if c, ok := a.(k8stesting.CreateAction); ok && a.GetSubresource() == "eviction" {
			ev, _ = c.GetObject().(*policyv1.Eviction)
		}
	}
	if ev == nil || ev.Name != "web-1" || ev.Namespace != "default" {
		t.Errorf("eviction object = %+v, want pod default/web-1", ev)
	}
}

func TestRestartPod_IdempotentWhenAlreadyGone(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset()

	e := execute.NewExecutor(clientset)
	if err := e.RestartPod(ctx, "default", "already-gone"); err != nil {
		t.Fatalf("expected RestartPod to succeed idempotently on a missing pod, got: %v", err)
	}
	if got := podActions(clientset); len(got) != 0 {
		t.Errorf("a missing pod must not be evicted or deleted, got %v", got)
	}
}

// The pod can disappear between our Get and the eviction.
func TestRestartPod_NotFoundOnEvictionIsSuccess(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(controlledPod("web-1"))
	clientset.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "web-1")
	})

	if err := execute.NewExecutor(clientset).RestartPod(ctx, "default", "web-1"); err != nil {
		t.Fatalf("expected success when the pod vanished mid-eviction, got: %v", err)
	}
}

// A PodDisruptionBudget answers an eviction with HTTP 429. That is a refusal,
// not something to work around by deleting the pod.
func TestRestartPod_BlockedByPodDisruptionBudgetNeedsAHumanAndNeverDeletes(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(controlledPod("web-1"))
	clientset.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 10)
	})

	err := execute.NewExecutor(clientset).RestartPod(ctx, "default", "web-1")
	if err == nil {
		t.Fatal("expected an error when a PodDisruptionBudget blocks the eviction")
	}
	for _, want := range []string{"PodDisruptionBudget", "needs a human"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %q", err, want)
		}
	}
	for _, a := range podActions(clientset) {
		if strings.HasPrefix(a, "delete/") {
			t.Fatalf("fell back to %s after the PodDisruptionBudget refused", a)
		}
	}
}

func TestRestartPod_OtherEvictionErrorsPropagate(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(controlledPod("web-1"))
	clientset.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("simulated api server failure")
	})
	if err := execute.NewExecutor(clientset).RestartPod(ctx, "default", "web-1"); err == nil || !strings.Contains(err.Error(), "simulated api server failure") {
		t.Fatalf("expected the api error to reach the caller, got: %v", err)
	}
}

func TestRestartPod_RefusesPodsWithoutAReplacingController(t *testing.T) {
	isController := true
	cases := map[string]*corev1.Pod{
		"no owner": {ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default"}},
		"owner that is not a controller": {ObjectMeta: metav1.ObjectMeta{
			Name: "p", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "rs"}},
		}},
		"daemonset": {ObjectMeta: metav1.ObjectMeta{
			Name: "p", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "agent", Controller: &isController}},
		}},
	}
	for name, pod := range cases {
		t.Run(name, func(t *testing.T) {
			clientset := fake.NewSimpleClientset(pod)
			err := execute.NewExecutor(clientset).RestartPod(context.Background(), "default", "p")
			if err == nil {
				t.Fatal("expected a refusal")
			}
			if !strings.Contains(err.Error(), "needs a human") {
				t.Errorf("error %q should say the case needs a human", err)
			}
			if got := podActions(clientset); len(got) != 0 {
				t.Errorf("a refused pod must not be evicted or deleted, got %v", got)
			}
		})
	}
}

// deploymentsGVR is the GroupVersionResource fake.NewSimpleClientset registers
// Deployment objects under; used by newScaleAwareClientset below to address
// the object tracker directly.
var deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}

// newScaleAwareClientset builds a fake clientset that also supports the
// Deployments().GetScale/UpdateScale calls ScaleDeployment relies on.
//
// The generic fake object tracker's default reaction (k8s.io/client-go
// /testing.ObjectReaction) does not know about the "scale" subresource for
// typed clients: it dispatches purely on the Go action type (Get/Update),
// ignoring the subresource string, so a bare GetScale call fetches the
// stored object by its "deployments" GVR and then type-asserts it straight
// to *autoscalingv1.Scale — which panics ("interface conversion:
// runtime.Object is *v1.Deployment, not *v1.Scale"). This was confirmed by
// running GetScale/UpdateScale against a bare fake.NewSimpleClientset()
// before writing this test.
//
// This is a fake-clientset test-infrastructure gap, not a bug in
// ScaleDeployment: against a real API server (or envtest), the deployments/
// scale subresource is a real, distinct object and GetScale/UpdateScale
// work as written. To exercise ScaleDeployment's real logic here we bridge
// the gap with two PrependReactors that translate the scale subresource
// verbs into reads/writes of the underlying Deployment's Spec.Replicas,
// using clientset.Tracker() directly (not the clientset methods) to avoid
// re-entering the already-locked reactor chain.
func newScaleAwareClientset(objects ...runtime.Object) *fake.Clientset {
	clientset := fake.NewSimpleClientset(objects...)

	clientset.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		getAction, ok := action.(k8stesting.GetAction)
		if !ok || getAction.GetSubresource() != "scale" {
			return false, nil, nil
		}
		obj, err := clientset.Tracker().Get(deploymentsGVR, getAction.GetNamespace(), getAction.GetName())
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		var replicas int32
		if dep.Spec.Replicas != nil {
			replicas = *dep.Spec.Replicas
		}
		return true, &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Name: dep.Name, Namespace: dep.Namespace, UID: dep.UID, ResourceVersion: dep.ResourceVersion},
			Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
			Status:     autoscalingv1.ScaleStatus{Replicas: dep.Status.Replicas},
		}, nil
	})

	clientset.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		updateAction, ok := action.(k8stesting.UpdateAction)
		if !ok || updateAction.GetSubresource() != "scale" {
			return false, nil, nil
		}
		scale, ok := updateAction.GetObject().(*autoscalingv1.Scale)
		if !ok {
			return false, nil, nil
		}
		obj, err := clientset.Tracker().Get(deploymentsGVR, scale.Namespace, scale.Name)
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		newReplicas := scale.Spec.Replicas
		dep.Spec.Replicas = &newReplicas
		if err := clientset.Tracker().Update(deploymentsGVR, dep, scale.Namespace); err != nil {
			return true, nil, err
		}
		return true, scale, nil
	})

	return clientset
}

func TestScaleDeployment_ResolvesOwnerAndUpdatesReplicaCount(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")
	var initialReplicas int32 = 2

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Replicas: &initialReplicas},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-abc123-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		},
	}

	clientset := newScaleAwareClientset(deployment, rs, pod)
	e := execute.NewExecutor(clientset)

	// 2 -> 4 is exactly the scale-up cap (max(2x2, 2+2)).
	name, err := e.ScaleDeployment(ctx, "default", "web-abc123-xyz", 4)
	if err != nil {
		t.Fatalf("ScaleDeployment: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after scale: %v", err)
	}
	if updated.Spec.Replicas == nil || *updated.Spec.Replicas != 4 {
		t.Errorf("expected replicas == 4, got %v", updated.Spec.Replicas)
	}
}

// scaleFixture is a Deployment "web" running current replicas, its ReplicaSet
// and a pod, on a scale-aware fake clientset. It returns the clientset and the
// pod name to scale through.
func scaleFixture(current int32) (*fake.Clientset, string) {
	depUID := types.UID("dep-uid-1")
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec:       appsv1.DeploymentSpec{Replicas: &current},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-abc123", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-abc123-xyz", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		},
	}
	return newScaleAwareClientset(deployment, rs, pod), pod.Name
}

// scaleUpdates counts the scale-subresource updates the clientset received.
func scaleUpdates(clientset *fake.Clientset) int {
	n := 0
	for _, a := range clientset.Actions() {
		if a.GetVerb() == "update" && a.GetSubresource() == "scale" {
			n++
		}
	}
	return n
}

func replicasOf(t *testing.T, clientset *fake.Clientset) int32 {
	t.Helper()
	d, err := clientset.AppsV1().Deployments("default").Get(context.Background(), "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	if d.Spec.Replicas == nil {
		t.Fatal("deployment has no replicas set")
	}
	return *d.Spec.Replicas
}

// Scale-to-zero is a human decision (the scale_to_zero safety floor), so the
// executor refuses anything below 1 however it was reached, and never calls
// UpdateScale.
func TestScaleDeployment_RefusesBelowOneAndNeverUpdatesTheScale(t *testing.T) {
	for _, replicas := range []int32{0, -1} {
		clientset, pod := scaleFixture(3)
		_, err := execute.NewExecutor(clientset).ScaleDeployment(context.Background(), "default", pod, replicas)
		if err == nil {
			t.Fatalf("replicas %d: expected an error, got nil", replicas)
		}
		if !strings.Contains(err.Error(), "at least 1") || !strings.Contains(err.Error(), "needs a human") {
			t.Errorf("replicas %d: error should say the minimum and that it needs a human, got: %v", replicas, err)
		}
		if n := scaleUpdates(clientset); n != 0 {
			t.Errorf("replicas %d: UpdateScale was called %d time(s), want 0", replicas, n)
		}
		if got := replicasOf(t, clientset); got != 3 {
			t.Errorf("replicas %d: deployment changed to %d, want it left at 3", replicas, got)
		}
	}
}

func TestScaleDeployment_AcceptsOne(t *testing.T) {
	// 2 -> 1 is a step of at most half, so it is the smallest allowed scale-down.
	clientset, pod := scaleFixture(2)
	if _, err := execute.NewExecutor(clientset).ScaleDeployment(context.Background(), "default", pod, 1); err != nil {
		t.Fatalf("scaling down to 1 is allowed, got: %v", err)
	}
	if got := replicasOf(t, clientset); got != 1 {
		t.Errorf("replicas = %d, want 1", got)
	}
}

// A scale-up may not exceed max(2 x current, current + 2) and never 100.
func TestScaleDeployment_ScaleUpIsBounded(t *testing.T) {
	cases := map[string]struct {
		current, want int32
		ok            bool
	}{
		"at the doubling cap":      {current: 10, want: 20, ok: true},
		"over the doubling cap":    {current: 10, want: 21, ok: false},
		"at the +2 cap (small)":    {current: 1, want: 3, ok: true},
		"over the +2 cap (small)":  {current: 1, want: 4, ok: false},
		"from two, the cap is 4":   {current: 2, want: 4, ok: true},
		"from two, 5 is too many":  {current: 2, want: 5, ok: false},
		"from zero, the cap is 2":  {current: 0, want: 2, ok: true},
		"from zero, 3 is too many": {current: 0, want: 3, ok: false},
		"never above 100":          {current: 60, want: 101, ok: false},
		"100 is allowed":           {current: 60, want: 100, ok: true},
		"1000 is never allowed":    {current: 600, want: 1000, ok: false},
		"no change is not a scale": {current: 5, want: 5, ok: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clientset, pod := scaleFixture(tc.current)
			_, err := execute.NewExecutor(clientset).ScaleDeployment(context.Background(), "default", pod, tc.want)
			if tc.ok {
				if err != nil {
					t.Fatalf("current %d -> %d should be allowed, got: %v", tc.current, tc.want, err)
				}
				if got := replicasOf(t, clientset); got != tc.want {
					t.Errorf("replicas = %d, want %d", got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("current %d -> %d should be refused", tc.current, tc.want)
			}
			if !strings.Contains(err.Error(), "needs a human") {
				t.Errorf("error should say it needs a human, got: %v", err)
			}
			if n := scaleUpdates(clientset); n != 0 {
				t.Errorf("UpdateScale was called %d time(s) on a refused scale, want 0", n)
			}
			if got := replicasOf(t, clientset); got != tc.current {
				t.Errorf("deployment changed to %d, want it left at %d", got, tc.current)
			}
		})
	}
}

// A scale-down is bounded the same way a scale-up is: one step may go to at
// most half of what runs now (rounded up, never below 1). Anything lower is a
// human decision, so a bad value never reaches UpdateScale, in auto mode or on
// the approval-resume path (both go through this executor).
func TestScaleDeployment_ScaleDownIsBounded(t *testing.T) {
	cases := map[string]struct {
		current, want int32
		ok            bool
	}{
		"50 to 25 is half":                 {current: 50, want: 25, ok: true},
		"50 to 24 is too far":              {current: 50, want: 24, ok: false},
		"50 to 1 is too far":               {current: 50, want: 1, ok: false},
		"3 to 2 rounds half up":            {current: 3, want: 2, ok: true},
		"3 to 1 is too far":                {current: 3, want: 1, ok: false},
		"2 to 1 is half":                   {current: 2, want: 1, ok: true},
		"1 to 1 is no change":              {current: 1, want: 1, ok: true},
		"100 to 50 is half":                {current: 100, want: 50, ok: true},
		"99 to 50 rounds half up":          {current: 99, want: 50, ok: true},
		"99 to 49 is too far":              {current: 99, want: 49, ok: false},
		"no change is not a scale-down":    {current: 5, want: 5, ok: true},
		"a small step down is always fine": {current: 50, want: 49, ok: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clientset, pod := scaleFixture(tc.current)
			_, err := execute.NewExecutor(clientset).ScaleDeployment(context.Background(), "default", pod, tc.want)
			if tc.ok {
				if err != nil {
					t.Fatalf("current %d -> %d should be allowed, got: %v", tc.current, tc.want, err)
				}
				if got := replicasOf(t, clientset); got != tc.want {
					t.Errorf("replicas = %d, want %d", got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("current %d -> %d should be refused", tc.current, tc.want)
			}
			for _, part := range []string{"may go down to at least", "half of current", "needs a human"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error should contain %q, got: %v", part, err)
				}
			}
			if n := scaleUpdates(clientset); n != 0 {
				t.Errorf("UpdateScale was called %d time(s) on a refused scale, want 0", n)
			}
			if got := replicasOf(t, clientset); got != tc.current {
				t.Errorf("deployment changed to %d, want it left at %d", got, tc.current)
			}
		})
	}
}

func TestScaleDeployment_ErrorsWhenPodHasNoReplicaSetOwner(t *testing.T) {
	ctx := context.Background()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: "default"},
	}
	clientset := fake.NewSimpleClientset(pod)
	e := execute.NewExecutor(clientset)

	_, err := e.ScaleDeployment(ctx, "default", "orphan", 3)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "ReplicaSet") {
		t.Errorf("expected error to mention ReplicaSet, got: %v", err)
	}
}

// containerFixture builds a container with distinct, known request/limit
// values so a test can assert precisely which fields PatchResources left
// untouched.
func containerFixture(name string) corev1.Container {
	return corev1.Container{
		Name: name,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("256Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("1"),
				corev1.ResourceMemory: resource.MustParse("512Mi"),
			},
		},
	}
}

// deploymentOwnerChain builds a Deployment plus an owning ReplicaSet and Pod
// so resolveOwningDeployment(ctx, ..., podName) resolves to deploymentName.
func deploymentOwnerChain(deploymentName string, depUID types.UID, containers []corev1.Container) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod, string) {
	rsName := deploymentName + "-abc123"
	podName := rsName + "-xyz"
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: deploymentName, Namespace: "default", UID: depUID},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: containers},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            rsName,
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: deploymentName, UID: depUID}},
		},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            podName,
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rsName}},
		},
	}
	return deployment, rs, pod, podName
}

func TestPatchResources_UpdatesLimitsOnAllContainersPreservingRequests(t *testing.T) {
	ctx := context.Background()
	containers := []corev1.Container{containerFixture("app"), containerFixture("sidecar")}
	deployment, rs, pod, podName := deploymentOwnerChain("web", types.UID("dep-uid-1"), containers)

	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	e := execute.NewExecutor(clientset)

	name, err := e.PatchResources(ctx, "default", podName, "1Gi", "")
	if err != nil {
		t.Fatalf("PatchResources: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after patch: %v", err)
	}

	wantMemory := resource.MustParse("1Gi")
	wantCPULimit := resource.MustParse("1")
	wantCPURequest := resource.MustParse("500m")
	wantMemoryRequest := resource.MustParse("256Mi")
	for _, c := range updated.Spec.Template.Spec.Containers {
		if got := c.Resources.Limits[corev1.ResourceMemory]; got.Cmp(wantMemory) != 0 {
			t.Errorf("container %s: expected memory limit %s, got %s", c.Name, wantMemory.String(), got.String())
		}
		if got := c.Resources.Limits[corev1.ResourceCPU]; got.Cmp(wantCPULimit) != 0 {
			t.Errorf("container %s: expected cpu limit unchanged at %s, got %s", c.Name, wantCPULimit.String(), got.String())
		}
		if got := c.Resources.Requests[corev1.ResourceCPU]; got.Cmp(wantCPURequest) != 0 {
			t.Errorf("container %s: expected cpu request unchanged at %s, got %s", c.Name, wantCPURequest.String(), got.String())
		}
		if got := c.Resources.Requests[corev1.ResourceMemory]; got.Cmp(wantMemoryRequest) != 0 {
			t.Errorf("container %s: expected memory request unchanged at %s, got %s", c.Name, wantMemoryRequest.String(), got.String())
		}
	}
}

func TestPatchResources_RaisesEachLimitIndependently(t *testing.T) {
	ctx := context.Background()
	app, sidecar, unlimited := containerFixture("app"), containerFixture("sidecar"), containerFixture("unlimited")
	sidecar.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("2Gi")
	app.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("2")
	unlimited.Resources.Limits = nil
	deployment, rs, pod, podName := deploymentOwnerChain("web", "dep-uid-1", []corev1.Container{app, sidecar, unlimited})
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	executor := execute.NewExecutor(clientset)

	if _, err := executor.PatchResources(ctx, "default", podName, "1Gi", "1500m"); err != nil {
		t.Fatal(err)
	}
	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{"app": {"1Gi", "2"}, "sidecar": {"2Gi", "1500m"}, "unlimited": {"1Gi", "1500m"}}
	for _, container := range updated.Spec.Template.Spec.Containers {
		for i, resourceName := range []corev1.ResourceName{corev1.ResourceMemory, corev1.ResourceCPU} {
			got := container.Resources.Limits[resourceName]
			if expected := resource.MustParse(want[container.Name][i]); !got.Equal(expected) {
				t.Errorf("%s %s = %s, want %s", container.Name, resourceName, got.String(), expected.String())
			}
		}
	}

	clientset.ClearActions()
	if _, err := executor.PatchResources(ctx, "default", podName, "1024Mi", "1"); err != nil {
		t.Fatal(err)
	}
	for _, action := range clientset.Actions() {
		if action.Matches("patch", "deployments") {
			t.Fatalf("lower or equal limits should be a no-op, got %+v", action)
		}
	}
}

func TestPatchResources_RechecksLimitsAfterDeploymentConflict(t *testing.T) {
	ctx := context.Background()
	deployment, rs, pod, podName := deploymentOwnerChain("web", "dep-uid-1", []corev1.Container{containerFixture("app")})
	deployment.ResourceVersion = "1"
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	patches := 0
	clientset.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patches++
		var patch struct{ Metadata metav1.ObjectMeta }
		if err := json.Unmarshal(action.(k8stesting.PatchAction).GetPatch(), &patch); err != nil {
			t.Fatal(err)
		}
		if patch.Metadata.ResourceVersion != "1" {
			t.Fatalf("resource version = %q, want 1", patch.Metadata.ResourceVersion)
		}
		newer := deployment.DeepCopy()
		newer.ResourceVersion = "2"
		newer.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = resource.MustParse("2Gi")
		if err := clientset.Tracker().Update(appsv1.SchemeGroupVersion.WithResource("deployments"), newer, "default"); err != nil {
			t.Fatal(err)
		}
		return true, nil, apierrors.NewConflict(appsv1.Resource("deployments"), deployment.Name, errors.New("edited concurrently"))
	})
	if _, err := execute.NewExecutor(clientset).PatchResources(ctx, "default", podName, "1Gi", ""); err != nil {
		t.Fatal(err)
	}
	if patches != 1 {
		t.Fatalf("patches = %d, want only the original conflicted patch", patches)
	}
}

func TestPatchResources_RejectsInvalidQuantity(t *testing.T) {
	ctx := context.Background()
	containers := []corev1.Container{containerFixture("app")}
	deployment, rs, pod, podName := deploymentOwnerChain("web", types.UID("dep-uid-1"), containers)

	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	e := execute.NewExecutor(clientset)

	_, err := e.PatchResources(ctx, "default", podName, "not-a-quantity", "")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "invalid memory quantity") {
		t.Errorf("expected error to mention invalid memory quantity, got: %v", err)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after failed patch: %v", err)
	}
	wantMemory := resource.MustParse("512Mi")
	got := updated.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory]
	if got.Cmp(wantMemory) != 0 {
		t.Errorf("expected deployment to be unchanged (memory limit %s), got %s", wantMemory.String(), got.String())
	}
}

func TestPatchResources_RejectsWhenBothLimitsEmpty(t *testing.T) {
	ctx := context.Background()
	// Deliberately empty: PatchResources must reject before ever calling
	// resolveOwningDeployment (which would otherwise fail with a "get pod"
	// error against this empty clientset, masking the real assertion).
	clientset := fake.NewSimpleClientset()
	e := execute.NewExecutor(clientset)

	_, err := e.PatchResources(ctx, "default", "irrelevant-pod", "", "")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "memoryLimit") || !strings.Contains(err.Error(), "cpuLimit") {
		t.Errorf("expected error to mention memoryLimit/cpuLimit (proving it returned before resolving the pod), got: %v", err)
	}
}

func TestPatchResources_RejectsNegativeLimitsBeforeComparing(t *testing.T) {
	deployment, rs, pod, podName := deploymentOwnerChain("web", "dep-uid-1", []corev1.Container{containerFixture("app")})
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	executor := execute.NewExecutor(clientset)

	for _, limits := range [][2]string{{"-1Gi", ""}, {"", "-1m"}} {
		if _, err := executor.PatchResources(context.Background(), "default", podName, limits[0], limits[1]); err == nil || !strings.Contains(err.Error(), "non-negative") {
			t.Errorf("limits %q returned %v, want a non-negative quantity error", limits, err)
		}
	}
	for _, action := range clientset.Actions() {
		if action.Matches("patch", "deployments") {
			t.Fatalf("invalid limits should never patch, got %+v", action)
		}
	}
}

// replicaSetFixture builds a ReplicaSet carrying the deployment's selector
// labels (required for RollbackDeployment's List(LabelSelector=...) call to
// find it), a revision annotation, and an owner reference back to the
// deployment's UID (isOwnedBy checks UID equality, not just name).
func replicaSetFixture(name, revision, image string, depUID types.UID) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       "default",
			Labels:          map[string]string{"app": "web"},
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": revision},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
		},
		Spec: appsv1.ReplicaSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}},
			},
		},
	}
}

// deploymentFixture builds the Deployment under rollback, at the given
// current revision, with the given current image and a selector matching
// replicaSetFixture's labels.
func deploymentFixture(currentRevision, currentImage string, depUID types.UID) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "web",
			Namespace:   "default",
			UID:         depUID,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": currentRevision},
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: currentImage}}},
			},
		},
	}
}

func podOwnedByReplicaSet(rsName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            rsName + "-xyz",
			Namespace:       "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rsName}},
		},
	}
}

func TestRollbackDeployment_ReturnsToImmediatelyPreviousRevision(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	deployment := deploymentFixture("3", "app:v3", depUID)
	rs1 := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	rs2 := replicaSetFixture("web-rev2", "2", "app:v2", depUID)
	rs3 := replicaSetFixture("web-rev3", "3", "app:v3", depUID)
	pod := podOwnedByReplicaSet("web-rev3")

	clientset := fake.NewSimpleClientset(deployment, rs1, rs2, rs3, pod)
	e := execute.NewExecutor(clientset)

	name, err := e.RollbackDeployment(ctx, "default", pod.Name)
	if err != nil {
		t.Fatalf("RollbackDeployment: %v", err)
	}
	if name != "web" {
		t.Errorf("expected resolved deployment name %q, got %q", "web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after rollback: %v", err)
	}
	if got := updated.Spec.Template.Spec.Containers[0].Image; got != "app:v2" {
		t.Errorf("expected rollback to app:v2 (the immediately previous revision), got %s", got)
	}
}

// A ReplicaSet's pod template carries the controller's pod-template-hash label,
// but a Deployment's template must not: `kubectl rollout undo` removes it, and
// a stale copy shows up as permanent drift for GitOps tools. Every other label
// on the target template is kept.
func TestRollbackDeployment_DoesNotCopyThePodTemplateHashLabel(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	deployment := deploymentFixture("2", "app:v2", depUID)
	rs1 := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	rs1.Spec.Template.Labels = map[string]string{
		"app":                                  "web",
		"tier":                                 "frontend",
		appsv1.DefaultDeploymentUniqueLabelKey: "6d5f7c8b9",
	}
	rs2 := replicaSetFixture("web-rev2", "2", "app:v2", depUID)
	pod := podOwnedByReplicaSet("web-rev2")

	clientset := fake.NewSimpleClientset(deployment, rs1, rs2, pod)
	if _, err := execute.NewExecutor(clientset).RollbackDeployment(ctx, "default", pod.Name); err != nil {
		t.Fatalf("RollbackDeployment: %v", err)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after rollback: %v", err)
	}
	if got := updated.Spec.Template.Spec.Containers[0].Image; got != "app:v1" {
		t.Fatalf("expected rollback to app:v1, got %s", got)
	}
	labels := updated.Spec.Template.Labels
	if _, found := labels[appsv1.DefaultDeploymentUniqueLabelKey]; found {
		t.Errorf("the Deployment template must not carry %s, got labels %v", appsv1.DefaultDeploymentUniqueLabelKey, labels)
	}
	if labels["app"] != "web" || labels["tier"] != "frontend" || len(labels) != 2 {
		t.Errorf("the other template labels must be kept, got %v", labels)
	}

	// The target ReplicaSet itself is only read, so its template keeps the hash.
	gotRS, err := clientset.AppsV1().ReplicaSets("default").Get(ctx, "web-rev1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get replicaset: %v", err)
	}
	if gotRS.Spec.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey] != "6d5f7c8b9" {
		t.Errorf("the target ReplicaSet must be left untouched, got labels %v", gotRS.Spec.Template.Labels)
	}
}

// A target template with no labels at all must not panic.
func TestRollbackDeployment_TargetTemplateWithoutLabelsIsFine(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")
	deployment := deploymentFixture("2", "app:v2", depUID)
	rs1 := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	rs2 := replicaSetFixture("web-rev2", "2", "app:v2", depUID)
	pod := podOwnedByReplicaSet("web-rev2")

	clientset := fake.NewSimpleClientset(deployment, rs1, rs2, pod)
	if _, err := execute.NewExecutor(clientset).RollbackDeployment(ctx, "default", pod.Name); err != nil {
		t.Fatalf("RollbackDeployment: %v", err)
	}
}

func TestRollbackDeployment_SkipsNonContiguousRevisionsCorrectly(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	// Revisions 2 and 3 are absent (pruned by revisionHistoryLimit); only 1
	// and 4 remain, with the deployment currently at 4. The closest
	// revision below current is 1, not "current - 1".
	deployment := deploymentFixture("4", "app:v4", depUID)
	rs1 := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	rs4 := replicaSetFixture("web-rev4", "4", "app:v4", depUID)
	pod := podOwnedByReplicaSet("web-rev4")

	clientset := fake.NewSimpleClientset(deployment, rs1, rs4, pod)
	e := execute.NewExecutor(clientset)

	_, err := e.RollbackDeployment(ctx, "default", pod.Name)
	if err != nil {
		t.Fatalf("RollbackDeployment: %v", err)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment after rollback: %v", err)
	}
	if got := updated.Spec.Template.Spec.Containers[0].Image; got != "app:v1" {
		t.Errorf("expected rollback to skip pruned revisions 2/3 and land on app:v1, got %s", got)
	}
}

func TestRollbackDeployment_ErrorsWhenNoOlderRevisionExists(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	// Only the current revision's ReplicaSet exists - nothing older to roll
	// back to.
	deployment := deploymentFixture("1", "app:v1", depUID)
	rs1 := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	pod := podOwnedByReplicaSet("web-rev1")

	clientset := fake.NewSimpleClientset(deployment, rs1, pod)
	e := execute.NewExecutor(clientset)

	_, err := e.RollbackDeployment(ctx, "default", pod.Name)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "nothing to roll back to") {
		t.Errorf("expected error to mention 'nothing to roll back to', got: %v", err)
	}
}

func TestRollbackDeployment_ErrorsWhenDeploymentMissingRevisionAnnotation(t *testing.T) {
	ctx := context.Background()
	depUID := types.UID("dep-uid-1")

	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
		},
	}
	rs := replicaSetFixture("web-rev1", "1", "app:v1", depUID)
	pod := podOwnedByReplicaSet("web-rev1")

	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	e := execute.NewExecutor(clientset)

	_, err := e.RollbackDeployment(ctx, "default", pod.Name)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), "revision") {
		t.Errorf("expected error to mention the missing revision annotation, got: %v", err)
	}
}

// rolloutFixture builds a Deployment (with an existing template annotation to
// prove it survives) plus its ReplicaSet and pod. replicas nil means the field
// is unset, which Kubernetes treats as 1.
func rolloutFixture(replicas *int32, paused bool) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod, string) {
	deployment, rs, pod, podName := deploymentOwnerChain("web", types.UID("dep-uid-1"), []corev1.Container{containerFixture("app")})
	deployment.Spec.Replicas = replicas
	deployment.Spec.Paused = paused
	deployment.Spec.Template.Annotations = map[string]string{"team": "payments"}
	return deployment, rs, pod, podName
}

func int32Ptr(v int32) *int32 { return &v }

func TestRolloutRestart_StampsRestartedAtOnThePodTemplate(t *testing.T) {
	ctx := context.Background()
	deployment, rs, pod, podName := rolloutFixture(int32Ptr(3), false)
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	before := time.Now().Add(-time.Second)

	name, err := execute.NewExecutor(clientset).RolloutRestart(ctx, "default", podName)
	if err != nil {
		t.Fatalf("RolloutRestart: %v", err)
	}
	if name != "web" {
		t.Errorf("deployment name = %q, want web", name)
	}

	updated, err := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ann := updated.Spec.Template.Annotations
	stamp, err := time.Parse(time.RFC3339, ann["kubectl.kubernetes.io/restartedAt"])
	if err != nil {
		t.Fatalf("restartedAt = %q, want an RFC3339 time: %v", ann["kubectl.kubernetes.io/restartedAt"], err)
	}
	if stamp.Before(before) || stamp.After(time.Now().Add(time.Second)) {
		t.Errorf("restartedAt = %s, want the current time", stamp)
	}
	if ann["team"] != "payments" {
		t.Errorf("existing template annotations were lost: %v", ann)
	}
	if updated.Spec.Replicas == nil || *updated.Spec.Replicas != 3 {
		t.Errorf("replicas changed: %v", updated.Spec.Replicas)
	}
}

func TestRolloutRestart_RefusesWhenItWouldCauseDowntimeOrCannotRun(t *testing.T) {
	cases := map[string]struct {
		replicas *int32
		paused   bool
		want     string
	}{
		"paused":            {int32Ptr(3), true, "paused"},
		"one replica":       {int32Ptr(1), false, "fewer than 2 replicas"},
		"zero replicas":     {int32Ptr(0), false, "fewer than 2 replicas"},
		"replicas unset":    {nil, false, "fewer than 2 replicas"},
		"paused and single": {int32Ptr(1), true, "paused"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			deployment, rs, pod, podName := rolloutFixture(tc.replicas, tc.paused)
			clientset := fake.NewSimpleClientset(deployment, rs, pod)

			_, err := execute.NewExecutor(clientset).RolloutRestart(ctx, "default", podName)
			if err == nil {
				t.Fatal("expected a refusal")
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "needs a human") {
				t.Errorf("error %q should mention %q and say a human is needed", err, tc.want)
			}
			updated, _ := clientset.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
			if _, ok := updated.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]; ok {
				t.Error("a refused restart must not touch the Deployment")
			}
		})
	}
}

func TestRolloutRestart_ErrorsWhenPodHasNoDeployment(t *testing.T) {
	clientset := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: "default"}})
	_, err := execute.NewExecutor(clientset).RolloutRestart(context.Background(), "default", "orphan")
	if err == nil || !strings.Contains(err.Error(), "ReplicaSet") {
		t.Fatalf("expected a not-Deployment-managed error, got: %v", err)
	}
}

// probeContainer is a container whose probes carry non-default values for
// every timing field plus an HTTP handler, so a test can prove LoosenProbes
// changes only the requested field and leaves the rest alone.
func probeContainer(name string, liveness *corev1.Probe) corev1.Container {
	c := containerFixture(name)
	c.LivenessProbe = liveness
	return c
}

func httpProbe(timeout, failures, delay, period int32) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz"}},
		TimeoutSeconds:      timeout,
		FailureThreshold:    failures,
		InitialDelaySeconds: delay,
		PeriodSeconds:       period,
	}
}

func probeDeployment(replicas *int32, paused bool, containers ...corev1.Container) (*appsv1.Deployment, *appsv1.ReplicaSet, *corev1.Pod, string) {
	deployment, rs, pod, podName := deploymentOwnerChain("web", types.UID("dep-uid-1"), containers)
	deployment.Spec.Replicas = replicas
	deployment.Spec.Paused = paused
	return deployment, rs, pod, podName
}

func loosen(t *testing.T, clientset *fake.Clientset, podName, probe string, changes map[string]int32) (string, error) {
	t.Helper()
	return execute.NewExecutor(clientset).LoosenProbes(context.Background(), "default", podName, probe, changes)
}

func deploymentOf(t *testing.T, clientset *fake.Clientset) *appsv1.Deployment {
	t.Helper()
	d, err := clientset.AppsV1().Deployments("default").Get(context.Background(), "web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// deploymentPatches returns the bodies of every patch sent to a Deployment.
func deploymentPatches(clientset *fake.Clientset) []string {
	var out []string
	for _, a := range clientset.Actions() {
		if p, ok := a.(k8stesting.PatchAction); ok && a.GetResource().Resource == "deployments" {
			out = append(out, string(p.GetPatch()))
		}
	}
	return out
}

func TestLoosenProbes_RaisesOnlyTheRequestedFieldsAndLeavesTheRestAlone(t *testing.T) {
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(2, 4, 15, 20)))
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	name, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 10, "failure_threshold": 8})
	if err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	if name != "web" {
		t.Errorf("deployment name = %q, want web", name)
	}
	p := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0].LivenessProbe
	if p.TimeoutSeconds != 10 || p.FailureThreshold != 8 {
		t.Errorf("requested fields not raised: %+v", p)
	}
	if p.InitialDelaySeconds != 15 || p.PeriodSeconds != 20 {
		t.Errorf("fields that were not requested changed: delay=%d period=%d", p.InitialDelaySeconds, p.PeriodSeconds)
	}
	if p.HTTPGet == nil || p.HTTPGet.Path != "/healthz" {
		t.Errorf("probe handler was lost: %+v", p.ProbeHandler)
	}
	if got := deploymentPatches(clientset); len(got) != 1 {
		t.Errorf("want exactly one patch, got %v", got)
	}
}

func TestLoosenProbes_WorksOnEachProbeKind(t *testing.T) {
	for _, kind := range []string{"liveness", "readiness", "startup"} {
		t.Run(kind, func(t *testing.T) {
			c := containerFixture("app")
			p := httpProbe(1, 3, 0, 10)
			switch kind {
			case "liveness":
				c.LivenessProbe = p
			case "readiness":
				c.ReadinessProbe = p
			case "startup":
				c.StartupProbe = p
			}
			deployment, rs, pod, podName := probeDeployment(int32Ptr(2), false, c)
			clientset := fake.NewSimpleClientset(deployment, rs, pod)

			if _, err := loosen(t, clientset, podName, kind, map[string]int32{"period_seconds": 30}); err != nil {
				t.Fatalf("LoosenProbes: %v", err)
			}
			got := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0]
			var updated *corev1.Probe
			switch kind {
			case "liveness":
				updated = got.LivenessProbe
			case "readiness":
				updated = got.ReadinessProbe
			case "startup":
				updated = got.StartupProbe
			}
			if updated == nil || updated.PeriodSeconds != 30 {
				t.Errorf("%s probe not raised: %+v", kind, updated)
			}
		})
	}
}

func TestLoosenProbes_NeverLowersAndSkipsValuesAtOrBelowTheCurrentOne(t *testing.T) {
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(10, 3, 30, 20)))
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	// timeout 5 < current 10 and period 20 == current 20 are skipped; only the
	// failure threshold really rises.
	if _, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 5, "period_seconds": 20, "failure_threshold": 6}); err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	p := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0].LivenessProbe
	if p.TimeoutSeconds != 10 || p.PeriodSeconds != 20 || p.InitialDelaySeconds != 30 {
		t.Errorf("a value was lowered or changed: %+v", p)
	}
	if p.FailureThreshold != 6 {
		t.Errorf("failure threshold = %d, want 6", p.FailureThreshold)
	}
	patches := deploymentPatches(clientset)
	if len(patches) != 1 || strings.Contains(patches[0], "timeoutSeconds") || strings.Contains(patches[0], "periodSeconds") {
		t.Errorf("the patch must carry only the raised field, got %v", patches)
	}
}

func TestLoosenProbes_NothingToLoosenIsAnErrorAndSendsNoPatch(t *testing.T) {
	cases := map[string]struct {
		container corev1.Container
		probe     string
		changes   map[string]int32
	}{
		"everything already higher": {probeContainer("app", httpProbe(10, 6, 30, 20)), "liveness", map[string]int32{"timeout_seconds": 5, "failure_threshold": 5}},
		"equal values":              {probeContainer("app", httpProbe(10, 6, 30, 20)), "liveness", map[string]int32{"timeout_seconds": 10}},
		"no such probe on the pod":  {probeContainer("app", httpProbe(1, 3, 0, 10)), "readiness", map[string]int32{"timeout_seconds": 10}},
		"no probes at all":          {containerFixture("app"), "liveness", map[string]int32{"timeout_seconds": 10}},
		"initial delay of zero":     {probeContainer("app", httpProbe(1, 3, 0, 10)), "liveness", map[string]int32{"initial_delay_seconds": 0}},
		// Unset fields mean the API-server defaults: timeout 1, period 10, threshold 3.
		"unset timeout is 1":     {probeContainer("app", httpProbe(0, 0, 0, 0)), "liveness", map[string]int32{"timeout_seconds": 1}},
		"unset period is 10":     {probeContainer("app", httpProbe(0, 0, 0, 0)), "liveness", map[string]int32{"period_seconds": 10}},
		"unset threshold is 3":   {probeContainer("app", httpProbe(0, 0, 0, 0)), "liveness", map[string]int32{"failure_threshold": 3}},
		"unset delay is 0":       {probeContainer("app", httpProbe(0, 0, 0, 0)), "liveness", map[string]int32{"initial_delay_seconds": 0}},
		"lower than the default": {probeContainer("app", httpProbe(0, 0, 0, 0)), "liveness", map[string]int32{"period_seconds": 5}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, tc.container)
			clientset := fake.NewSimpleClientset(deployment, rs, pod)

			_, err := loosen(t, clientset, podName, tc.probe, tc.changes)
			if err == nil || !strings.Contains(err.Error(), "nothing to loosen") {
				t.Fatalf("want a nothing-to-loosen error, got: %v", err)
			}
			if got := deploymentPatches(clientset); len(got) != 0 {
				t.Errorf("nothing to loosen must not patch, got %v", got)
			}
		})
	}
}

func TestLoosenProbes_UnsetFieldsCountAsTheAPIServerDefaults(t *testing.T) {
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(0, 0, 0, 0)))
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	if _, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 2, "failure_threshold": 4, "period_seconds": 11, "initial_delay_seconds": 1}); err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	p := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0].LivenessProbe
	if p.TimeoutSeconds != 2 || p.FailureThreshold != 4 || p.PeriodSeconds != 11 || p.InitialDelaySeconds != 1 {
		t.Errorf("fields above the defaults must be raised: %+v", p)
	}
}

func TestLoosenProbes_PatchesOnlyContainersThatHaveThatProbeAndNeedIt(t *testing.T) {
	app := probeContainer("app", httpProbe(1, 3, 0, 10))
	sidecar := containerFixture("sidecar") // no probe: must never gain one
	already := probeContainer("already", httpProbe(20, 3, 0, 10))
	worker := probeContainer("worker", httpProbe(1, 3, 0, 10))
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, app, sidecar, already, worker)
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	if _, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 10}); err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	patches := deploymentPatches(clientset)
	if len(patches) != 1 {
		t.Fatalf("want one patch, got %v", patches)
	}
	if !strings.Contains(patches[0], `"app"`) || !strings.Contains(patches[0], `"worker"`) {
		t.Errorf("patch must name the containers that change: %s", patches[0])
	}
	if strings.Contains(patches[0], "sidecar") || strings.Contains(patches[0], "already") {
		t.Errorf("patch must not touch containers without the probe or already above the value: %s", patches[0])
	}

	got := deploymentOf(t, clientset).Spec.Template.Spec.Containers
	byName := map[string]corev1.Container{}
	for _, c := range got {
		byName[c.Name] = c
	}
	if byName["app"].LivenessProbe.TimeoutSeconds != 10 || byName["worker"].LivenessProbe.TimeoutSeconds != 10 {
		t.Errorf("app and worker must be raised: %+v %+v", byName["app"].LivenessProbe, byName["worker"].LivenessProbe)
	}
	if byName["already"].LivenessProbe.TimeoutSeconds != 20 {
		t.Errorf("a container already above the value was lowered: %+v", byName["already"].LivenessProbe)
	}
	if byName["sidecar"].LivenessProbe != nil || byName["sidecar"].ReadinessProbe != nil || byName["sidecar"].StartupProbe != nil {
		t.Errorf("a probe was added to a container that had none: %+v", byName["sidecar"])
	}
	if len(got) != 4 {
		t.Errorf("containers = %d, want the 4 that existed", len(got))
	}
}

func TestLoosenProbes_OnlyTouchesTheRequestedProbeKind(t *testing.T) {
	c := containerFixture("app")
	c.LivenessProbe = httpProbe(1, 3, 0, 10)
	c.ReadinessProbe = httpProbe(1, 3, 0, 10)
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, c)
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	if _, err := loosen(t, clientset, podName, "readiness", map[string]int32{"timeout_seconds": 9}); err != nil {
		t.Fatalf("LoosenProbes: %v", err)
	}
	got := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0]
	if got.ReadinessProbe.TimeoutSeconds != 9 || got.LivenessProbe.TimeoutSeconds != 1 {
		t.Errorf("only readiness may change: readiness=%+v liveness=%+v", got.ReadinessProbe, got.LivenessProbe)
	}
}

// A probe change on a single replica is a normal rolling update, so unlike
// rollout_restart it does not need 2 replicas.
func TestLoosenProbes_DoesNotNeedTwoReplicas(t *testing.T) {
	for name, replicas := range map[string]*int32{"one": int32Ptr(1), "unset": nil} {
		t.Run(name, func(t *testing.T) {
			deployment, rs, pod, podName := probeDeployment(replicas, false, probeContainer("app", httpProbe(1, 3, 0, 10)))
			clientset := fake.NewSimpleClientset(deployment, rs, pod)
			if _, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 5}); err != nil {
				t.Fatalf("LoosenProbes with %s replica(s): %v", name, err)
			}
		})
	}
}

func TestLoosenProbes_RefusesAPausedDeploymentAndPodsWithoutOne(t *testing.T) {
	t.Run("paused", func(t *testing.T) {
		deployment, rs, pod, podName := probeDeployment(int32Ptr(3), true, probeContainer("app", httpProbe(1, 3, 0, 10)))
		clientset := fake.NewSimpleClientset(deployment, rs, pod)
		_, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 5})
		if err == nil || !strings.Contains(err.Error(), "paused") || !strings.Contains(err.Error(), "needs a human") {
			t.Fatalf("want a paused refusal that says a human is needed, got: %v", err)
		}
		if got := deploymentPatches(clientset); len(got) != 0 {
			t.Errorf("a refused change must not patch, got %v", got)
		}
	})
	t.Run("pod with no controller", func(t *testing.T) {
		clientset := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: "default"}})
		_, err := loosen(t, clientset, "orphan", "liveness", map[string]int32{"timeout_seconds": 5})
		if err == nil || !strings.Contains(err.Error(), "ReplicaSet") {
			t.Fatalf("want a not-Deployment-managed error, got: %v", err)
		}
	})
	t.Run("replicaset with no Deployment", func(t *testing.T) {
		rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-abc123", Namespace: "default"}}
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "web-abc123-xyz", Namespace: "default",
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
		}}
		clientset := fake.NewSimpleClientset(rs, pod)
		_, err := loosen(t, clientset, "web-abc123-xyz", "liveness", map[string]int32{"timeout_seconds": 5})
		if err == nil || !strings.Contains(err.Error(), "no Deployment owner") {
			t.Fatalf("want a no-Deployment-owner error, got: %v", err)
		}
	})
}

// Every bad input rejects the whole action before the cluster is touched.
func TestLoosenProbes_RejectsBadInputBeforeTouchingTheCluster(t *testing.T) {
	cases := map[string]struct {
		probe   string
		changes map[string]int32
	}{
		"empty probe":             {"", map[string]int32{"timeout_seconds": 5}},
		"unknown probe":           {"health", map[string]int32{"timeout_seconds": 5}},
		"capitalised probe":       {"Liveness", map[string]int32{"timeout_seconds": 5}},
		"no fields":               {"liveness", map[string]int32{}},
		"nil fields":              {"liveness", nil},
		"unknown field":           {"liveness", map[string]int32{"success_threshold": 2}},
		"good field and bad name": {"liveness", map[string]int32{"timeout_seconds": 5, "termination_grace": 10}},
		"timeout 0":               {"liveness", map[string]int32{"timeout_seconds": 0}},
		"timeout 31":              {"liveness", map[string]int32{"timeout_seconds": 31}},
		"threshold 0":             {"liveness", map[string]int32{"failure_threshold": 0}},
		"threshold 11":            {"liveness", map[string]int32{"failure_threshold": 11}},
		"delay -1":                {"liveness", map[string]int32{"initial_delay_seconds": -1}},
		"delay 301":               {"liveness", map[string]int32{"initial_delay_seconds": 301}},
		"period 0":                {"liveness", map[string]int32{"period_seconds": 0}},
		"period 61":               {"liveness", map[string]int32{"period_seconds": 61}},
		"one good one bad":        {"liveness", map[string]int32{"timeout_seconds": 5, "period_seconds": 61}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(1, 3, 0, 10)))
			clientset := fake.NewSimpleClientset(deployment, rs, pod)

			if _, err := loosen(t, clientset, podName, tc.probe, tc.changes); err == nil {
				t.Fatal("want an error")
			}
			if n := len(clientset.Actions()); n != 0 {
				t.Errorf("a rejected action must not touch the cluster, got %d calls: %v", n, clientset.Actions())
			}
		})
	}
}

func TestLoosenProbes_AcceptsTheBoundaryValues(t *testing.T) {
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(1, 3, 0, 10)))
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	if _, err := loosen(t, clientset, podName, "liveness", map[string]int32{
		"timeout_seconds": 30, "failure_threshold": 10, "initial_delay_seconds": 300, "period_seconds": 60,
	}); err != nil {
		t.Fatalf("the documented maximums must be accepted: %v", err)
	}
	p := deploymentOf(t, clientset).Spec.Template.Spec.Containers[0].LivenessProbe
	if p.TimeoutSeconds != 30 || p.FailureThreshold != 10 || p.InitialDelaySeconds != 300 || p.PeriodSeconds != 60 {
		t.Errorf("maximums not applied: %+v", p)
	}
}

func TestLoosenProbes_SurfacesAPatchFailure(t *testing.T) {
	deployment, rs, pod, podName := probeDeployment(int32Ptr(1), false, probeContainer("app", httpProbe(1, 3, 0, 10)))
	clientset := fake.NewSimpleClientset(deployment, rs, pod)
	clientset.PrependReactor("patch", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	name, err := loosen(t, clientset, podName, "liveness", map[string]int32{"timeout_seconds": 5})
	if err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("want the patch error to surface, got: %v", err)
	}
	if name != "web" {
		t.Errorf("deployment name = %q, want web even on failure", name)
	}
}
