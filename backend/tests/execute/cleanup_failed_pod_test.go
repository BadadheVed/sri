package execute_test

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/execute"
)

// failedPod is an evicted pod owned by ReplicaSet "web-abc": phase Failed and a
// controller owner reference, the only kind cleanup_failed_pod may delete.
func failedPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-abc-1", Namespace: "shop", UID: types.UID("uid-1"),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1", Controller: boolPtr(true),
			}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory."},
	}
}

func boolPtr(b bool) *bool { return &b }

// podEvictions returns every Eviction sent, as the fake clientset records it (a
// create on pods/eviction).
func podEvictions(cs *fake.Clientset) []*policyv1.Eviction {
	var out []*policyv1.Eviction
	for _, a := range cs.Actions() {
		if c, ok := a.(k8stesting.CreateAction); ok && a.GetResource().Resource == "pods" && a.GetSubresource() == "eviction" {
			if ev, ok := c.GetObject().(*policyv1.Eviction); ok {
				out = append(out, ev)
			}
		}
	}
	return out
}

// podDeletes returns every direct delete of a pod: cleanup_failed_pod never
// makes one (it has no RBAC for it).
func podDeletes(cs *fake.Clientset) []k8stesting.DeleteAction {
	var out []k8stesting.DeleteAction
	for _, a := range cs.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && a.GetResource().Resource == "pods" {
			out = append(out, d)
		}
	}
	return out
}

// anyWrite reports every non-read call on any resource, so a refusal can prove
// it changed nothing and called nothing but reads.
func anyWrite(cs *fake.Clientset) []string {
	var out []string
	for _, a := range cs.Actions() {
		switch a.GetVerb() {
		case "get", "list", "watch":
		default:
			out = append(out, a.GetVerb()+" "+a.GetResource().Resource+"/"+a.GetSubresource())
		}
	}
	return out
}

func evictionReactor(cs *fake.Clientset, err error, calls *int) {
	cs.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if calls != nil {
			*calls++
		}
		return true, nil, err
	})
}

func cleanup(cs *fake.Clientset) error {
	return execute.NewExecutor(cs).CleanupFailedPod(context.Background(), "shop", "web-abc-1", "uid-1")
}

// A Failed pod with a controller is evicted with one Eviction whose
// DeleteOptions carry a UID precondition for the pod just read, and nothing
// else is written: never a direct delete.
func TestCleanupFailedPod_EvictsAFailedControlledPodWithAUIDPrecondition(t *testing.T) {
	cs := fake.NewSimpleClientset(failedPod())
	if err := cleanup(cs); err != nil {
		t.Fatal(err)
	}
	evs := podEvictions(cs)
	if len(evs) != 1 {
		t.Fatalf("evictions = %d, want exactly 1", len(evs))
	}
	if evs[0].Name != "web-abc-1" || evs[0].Namespace != "shop" {
		t.Errorf("evicted %s/%s", evs[0].Namespace, evs[0].Name)
	}
	if evs[0].DeleteOptions == nil || evs[0].DeleteOptions.Preconditions == nil || evs[0].DeleteOptions.Preconditions.UID == nil ||
		*evs[0].DeleteOptions.Preconditions.UID != "uid-1" {
		t.Fatalf("eviction DeleteOptions = %+v, want a UID precondition uid-1", evs[0].DeleteOptions)
	}
	if got := podDeletes(cs); len(got) != 0 {
		t.Fatalf("direct pod deletes = %d, want 0 (no RBAC for them)", len(got))
	}
	if w := anyWrite(cs); len(w) != 1 || w[0] != "create pods/eviction" {
		t.Errorf("writes = %v, want only one pods/eviction create", w)
	}
}

// A pod that is not Failed is never deleted, whatever else is true of it: a
// Running pod is somebody's workload, a Pending or Succeeded one is not what
// this action is for.
func TestCleanupFailedPod_RefusesAPodThatIsNotFailed(t *testing.T) {
	for _, phase := range []corev1.PodPhase{corev1.PodRunning, corev1.PodPending, corev1.PodSucceeded, corev1.PodUnknown, ""} {
		t.Run(string(phase), func(t *testing.T) {
			p := failedPod()
			p.Status.Phase = phase
			cs := fake.NewSimpleClientset(p)
			err := cleanup(cs)
			if err == nil || !strings.Contains(err.Error(), "not Failed") {
				t.Fatalf("err = %v, want a refusal saying the pod is not Failed", err)
			}
			if got := podEvictions(cs); len(got) != 0 {
				t.Fatalf("a refused pod must get no eviction call, got %d", len(got))
			}
			if w := anyWrite(cs); len(w) != 0 {
				t.Errorf("writes = %v, want none", w)
			}
		})
	}
}

// A Failed pod nothing owns would not be recreated, and deleting it would lose
// the only evidence of what happened.
func TestCleanupFailedPod_RefusesABareFailedPod(t *testing.T) {
	for name, refs := range map[string][]metav1.OwnerReference{
		"no owner":             nil,
		"owner not controller": {{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1"}},
		"controller false":     {{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1", Controller: boolPtr(false)}},
	} {
		t.Run(name, func(t *testing.T) {
			p := failedPod()
			p.OwnerReferences = refs
			cs := fake.NewSimpleClientset(p)
			err := cleanup(cs)
			if err == nil || !strings.Contains(err.Error(), "no controller") {
				t.Fatalf("err = %v, want a refusal naming the missing controller", err)
			}
			if got := podEvictions(cs); len(got) != 0 {
				t.Fatalf("a bare pod must get no eviction call, got %d", len(got))
			}
		})
	}
}

// A pod already being deleted is left to finish, not deleted again.
func TestCleanupFailedPod_RefusesAPodAlreadyBeingDeleted(t *testing.T) {
	p := failedPod()
	now := metav1.Now()
	p.DeletionTimestamp = &now
	cs := fake.NewSimpleClientset(p)
	err := cleanup(cs)
	if err == nil || !strings.Contains(err.Error(), "already being deleted") {
		t.Fatalf("err = %v, want a refusal for a pod with a deletionTimestamp", err)
	}
	if got := podEvictions(cs); len(got) != 0 {
		t.Fatalf("got %d eviction calls", len(got))
	}
}

// Already gone is success: a remediation must be safe to retry.
func TestCleanupFailedPod_APodAlreadyGoneIsASuccessfulNoOp(t *testing.T) {
	cs := fake.NewSimpleClientset()
	if err := cleanup(cs); err != nil {
		t.Fatalf("a missing pod is a no-op, got %v", err)
	}
	if got := podEvictions(cs); len(got) != 0 {
		t.Fatalf("nothing to evict, got %d eviction calls", len(got))
	}
}

// The pod vanishes between the read and the eviction (the controller or pod GC
// got there first): the NotFound is the same no-op.
func TestCleanupFailedPod_NotFoundOnEvictionIsANoOp(t *testing.T) {
	cs := fake.NewSimpleClientset(failedPod())
	evictionReactor(cs, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, "web-abc-1"), nil)
	if err := cleanup(cs); err != nil {
		t.Fatalf("got %v, want success", err)
	}
}

// A different pod now has the name (same name, new UID): the precondition makes
// the API server refuse with a Conflict, which is reported, and the eviction is
// not retried against the new pod.
func TestCleanupFailedPod_APreconditionConflictIsAnErrorNotARetry(t *testing.T) {
	cs := fake.NewSimpleClientset(failedPod())
	calls := 0
	evictionReactor(cs, apierrors.NewConflict(schema.GroupResource{Resource: "pods"}, "web-abc-1",
		&preconditionErr{"the UID in the precondition (uid-1) does not match the UID in record (uid-2)"}), &calls)
	err := cleanup(cs)
	if err == nil || !strings.Contains(err.Error(), "precondition") {
		t.Fatalf("err = %v, want the conflict reported", err)
	}
	if calls != 1 {
		t.Fatalf("eviction calls = %d, want exactly 1 (a conflict is never retried)", calls)
	}
}

type preconditionErr struct{ msg string }

func (e *preconditionErr) Error() string { return e.msg }

// Any other API error surfaces (a 429 from a PodDisruptionBudget included: it is
// never worked around by deleting) and nothing is retried.
func TestCleanupFailedPod_OtherEvictionErrorsSurfaceAndNeverFallBackToDelete(t *testing.T) {
	for name, apiErr := range map[string]error{
		"forbidden": apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "web-abc-1", &preconditionErr{"no"}),
		"pdb 429":   apierrors.NewTooManyRequests("disruption budget", 1),
	} {
		t.Run(name, func(t *testing.T) {
			cs := fake.NewSimpleClientset(failedPod())
			calls := 0
			evictionReactor(cs, apiErr, &calls)
			if err := cleanup(cs); err == nil {
				t.Fatal("want the eviction error")
			}
			if calls != 1 || len(podDeletes(cs)) != 0 {
				t.Fatalf("eviction calls = %d, direct deletes = %d; want 1 and 0", calls, len(podDeletes(cs)))
			}
		})
	}
}

// A failed read is an error, never a delete.
func TestCleanupFailedPod_AReadErrorIsAnErrorAndDeletesNothing(t *testing.T) {
	cs := fake.NewSimpleClientset(failedPod())
	cs.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("api down")
	})
	if err := cleanup(cs); err == nil {
		t.Fatal("want the read error")
	}
	if got := podEvictions(cs); len(got) != 0 {
		t.Fatalf("got %d eviction calls", len(got))
	}
}

// Empty input touches nothing.
func TestCleanupFailedPod_EmptyInputTouchesNothing(t *testing.T) {
	for _, in := range [][3]string{{"", "p", "uid-1"}, {"shop", "", "uid-1"}, {"shop", "p", ""}} {
		cs := fake.NewSimpleClientset(failedPod())
		if err := execute.NewExecutor(cs).CleanupFailedPod(context.Background(), in[0], in[1], in[2]); err == nil {
			t.Errorf("CleanupFailedPod(%q, %q, %q) must refuse", in[0], in[1], in[2])
		}
		if n := len(cs.Actions()); n != 0 {
			t.Errorf("CleanupFailedPod(%q, %q, %q) made %d API calls, want 0", in[0], in[1], in[2], n)
		}
	}
}
