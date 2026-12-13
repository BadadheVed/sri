package k8sresolve_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/k8sresolve"
)

func TestOwningDeployment_ResolvesPodThroughReplicaSetToDeployment(t *testing.T) {
	depUID := types.UID("dep-uid-1")
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", UID: depUID}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
	}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc123-xyz", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
	}}
	clientset := fake.NewSimpleClientset(deployment, rs, pod)

	name, err := k8sresolve.OwningDeployment(context.Background(), clientset, "default", "web-abc123-xyz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "web" {
		t.Errorf("expected deployment name %q, got %q", "web", name)
	}
}

func TestOwningDeployment_ErrorsWhenPodHasNoReplicaSetOwner(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "default"}}
	clientset := fake.NewSimpleClientset(pod)

	_, err := k8sresolve.OwningDeployment(context.Background(), clientset, "default", "web-1")
	if err == nil || !strings.Contains(err.Error(), "ReplicaSet") {
		t.Fatalf("expected a ReplicaSet-owner error, got %v", err)
	}
}

// A workload that simply is not Deployment-managed is a structural answer
// (ErrNotDeploymentManaged), told apart from an API failure, which is not.
func TestOwningDeployment_StructuralNoIsTypedAndAPIErrorsAreNot(t *testing.T) {
	ctx := context.Background()
	bare := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: "default"}}
	stsPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db"}}}}
	orphanRSPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "x-1", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "x"}}}}
	orphanRS := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "default"}}
	clientset := fake.NewSimpleClientset(bare, stsPod, orphanRSPod, orphanRS)

	for _, pod := range []string{"bare", "db-0", "x-1"} {
		_, err := k8sresolve.OwningDeployment(ctx, clientset, "default", pod)
		if !errors.Is(err, k8sresolve.ErrNotDeploymentManaged) {
			t.Errorf("pod %s: err = %v, want ErrNotDeploymentManaged", pod, err)
		}
	}
	// Pod gone and ReplicaSet gone are lookups that failed, not structural answers.
	missingRSPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "y-1", Namespace: "default",
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "gone"}}}}
	if _, err := clientset.CoreV1().Pods("default").Create(ctx, missingRSPod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, pod := range []string{"no-such-pod", "y-1"} {
		_, err := k8sresolve.OwningDeployment(ctx, clientset, "default", pod)
		if err == nil || errors.Is(err, k8sresolve.ErrNotDeploymentManaged) {
			t.Errorf("pod %s: err = %v, want a non-structural error", pod, err)
		}
	}
}

func TestRevision_ParsesAnnotation(t *testing.T) {
	rev, err := k8sresolve.Revision(map[string]string{k8sresolve.RevisionAnnotation: "3"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rev != 3 {
		t.Errorf("expected revision 3, got %d", rev)
	}
}

func TestRevision_ErrorsWhenAnnotationMissing(t *testing.T) {
	_, err := k8sresolve.Revision(map[string]string{})
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("expected a missing-annotation error, got %v", err)
	}
}

func TestOwnedBy_MatchesOnUIDNotName(t *testing.T) {
	uid := types.UID("dep-uid-1")
	refs := []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: uid}}

	if !k8sresolve.OwnedBy(refs, uid) {
		t.Error("expected OwnedBy to match on UID")
	}
	if k8sresolve.OwnedBy(refs, types.UID("different-uid")) {
		t.Error("expected OwnedBy to reject a different UID")
	}
}

func TestOwningCronJob_ReturnsTheCronJobThatOwnsTheJob(t *testing.T) {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "nightly-29012345", Namespace: "batch",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", UID: "cj-uid-1"}},
	}}
	clientset := fake.NewSimpleClientset(job)

	name, err := k8sresolve.OwningCronJob(context.Background(), clientset, "batch", "nightly-29012345")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "nightly" {
		t.Errorf("expected cronjob name %q, got %q", "nightly", name)
	}
}

func TestOwningCronJob_ReturnsEmptyForAJobWithNoCronJobOwner(t *testing.T) {
	// A Job created by hand (or by some other controller) is a normal case,
	// not an error: the caller groups on the Job itself.
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "migrate-1", Namespace: "batch",
		OwnerReferences: []metav1.OwnerReference{{Kind: "SomethingElse", Name: "x"}},
	}}
	clientset := fake.NewSimpleClientset(job)

	name, err := k8sresolve.OwningCronJob(context.Background(), clientset, "batch", "migrate-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "" {
		t.Errorf("expected no cronjob name, got %q", name)
	}
}

func TestOwningCronJob_ErrorsWhenJobMissing(t *testing.T) {
	clientset := fake.NewSimpleClientset()

	_, err := k8sresolve.OwningCronJob(context.Background(), clientset, "batch", "gone-1")
	if err == nil || !strings.Contains(err.Error(), "get job") {
		t.Fatalf("expected a get-job error, got %v", err)
	}
}
