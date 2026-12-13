package verify_test

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/verify"
)

func readyPod(name string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: labels},
		Status: corev1.PodStatus{
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionTrue},
			},
		},
	}
}

func TestCheckPodHealthy_ReturnsTrueWhenReadyPodExists(t *testing.T) {
	ctx := context.Background()
	labels := map[string]string{"app": "web"}
	clientset := fake.NewSimpleClientset(readyPod("web-2", labels))

	healthy, err := verify.CheckPodHealthy(ctx, clientset, "default", labels, 2*time.Second, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckPodHealthy: %v", err)
	}
	if !healthy {
		t.Error("expected healthy=true when a Ready pod matches the labels")
	}
}

func TestCheckPodHealthy_ReturnsFalseWhenNoPodBecomesReady(t *testing.T) {
	ctx := context.Background()
	labels := map[string]string{"app": "web"}
	clientset := fake.NewSimpleClientset()

	healthy, err := verify.CheckPodHealthy(ctx, clientset, "default", labels, 200*time.Millisecond, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckPodHealthy: %v", err)
	}
	if healthy {
		t.Error("expected healthy=false when no matching pod exists within the timeout")
	}
}

// TestCheckPodHealthy_ReturnsFalseImmediatelyWhenLabelsEmpty guards against
// an empty podLabels map (e.g. when the watcher's live pod Get call failed
// and left Labels as an empty map) producing an empty label selector, which
// Kubernetes interprets as "match every pod in the namespace." A Ready pod
// is deliberately seeded so the test would fail if CheckPodHealthy were
// accidentally matching it instead of treating the check as unverifiable.
func TestCheckPodHealthy_ReturnsFalseImmediatelyWhenLabelsEmpty(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(readyPod("web-2", map[string]string{"app": "web"}))

	start := time.Now()
	healthy, err := verify.CheckPodHealthy(ctx, clientset, "default", map[string]string{}, 2*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("CheckPodHealthy: %v", err)
	}
	if healthy {
		t.Error("expected healthy=false when podLabels is empty, even though a Ready pod exists in the namespace")
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("expected CheckPodHealthy to return immediately (no polling) for empty labels, took %v", elapsed)
	}
}

func rolledOutDeployment(name string, replicas int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, Replicas: replicas, UpdatedReplicas: replicas,
			ReadyReplicas: replicas, AvailableReplicas: replicas,
		},
	}
}

func TestCheckDeploymentRolledOut_ReturnsTrueWhenFullyRolledOut(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(rolledOutDeployment("web", 3))

	rolledOut, err := verify.CheckDeploymentRolledOut(ctx, clientset, "default", "web", 2*time.Second, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckDeploymentRolledOut: %v", err)
	}
	if !rolledOut {
		t.Error("expected rolledOut=true when deployment is fully rolled out")
	}
}

func TestCheckDeploymentRolledOut_ReturnsFalseWhenAvailableReplicasBehind(t *testing.T) {
	ctx := context.Background()
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(3)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 1,
		},
	}
	clientset := fake.NewSimpleClientset(deployment)

	rolledOut, err := verify.CheckDeploymentRolledOut(ctx, clientset, "default", "web", 200*time.Millisecond, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckDeploymentRolledOut: %v", err)
	}
	if rolledOut {
		t.Error("expected rolledOut=false while ready pods have not met the availability requirement")
	}
}

func TestCheckDeploymentRolledOut_RejectsRemainingOldReplicas(t *testing.T) {
	for _, status := range []appsv1.DeploymentStatus{
		{ObservedGeneration: 1, Replicas: 3, UpdatedReplicas: 2, ReadyReplicas: 2, AvailableReplicas: 2},
		{ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, ReadyReplicas: 2, AvailableReplicas: 2, TerminatingReplicas: ptrInt32(1)},
	} {
		deployment := rolledOutDeployment("web", 2)
		deployment.Status = status
		clientset := fake.NewSimpleClientset(deployment)

		done, err := verify.CheckDeploymentRolledOut(context.Background(), clientset, "default", "web", 0, time.Second)
		if err != nil || done {
			t.Errorf("status %+v yielded rolledOut=%v err=%v, want false without error", status, done, err)
		}
	}
}

func TestCheckDeploymentRolledOut_ReturnsFalseWhenObservedGenerationStale(t *testing.T) {
	ctx := context.Background()
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: ptrInt32(3)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 0, Replicas: 3, UpdatedReplicas: 3, ReadyReplicas: 3, AvailableReplicas: 3,
		},
	}
	clientset := fake.NewSimpleClientset(deployment)

	rolledOut, err := verify.CheckDeploymentRolledOut(ctx, clientset, "default", "web", 200*time.Millisecond, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckDeploymentRolledOut: %v", err)
	}
	if rolledOut {
		t.Error("expected rolledOut=false when ObservedGeneration is stale")
	}
}

func TestCheckDeploymentRolledOut_ReturnsFalseImmediatelyWhenNameEmpty(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset()

	start := time.Now()
	rolledOut, err := verify.CheckDeploymentRolledOut(ctx, clientset, "default", "", 2*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("CheckDeploymentRolledOut: %v", err)
	}
	if rolledOut {
		t.Error("expected rolledOut=false when deploymentName is empty")
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("expected CheckDeploymentRolledOut to return immediately (no polling) for empty name, took %v", elapsed)
	}
}

func ptrInt32(v int32) *int32 {
	return &v
}

// Signal labels double as the restart_pod verify selector, but the watcher
// also puts SAGE-derived keys in them (pull_cause, job_name, cronjob_name)
// that no pod carries; they must not narrow the selector to nothing.
func TestCheckPodHealthy_IgnoresSageDerivedSignalLabels(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(readyPod("web-2", map[string]string{"app": "web"}))
	labels := map[string]string{"app": "web", signal.LabelPullCause: "auth"}

	healthy, err := verify.CheckPodHealthy(ctx, clientset, "default", labels, 2*time.Second, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckPodHealthy: %v", err)
	}
	if !healthy {
		t.Error("expected the pull_cause label to be left out of the pod selector")
	}
}

// A Job signal carries only derived labels; with them removed nothing is
// left, which must stay "unverifiable", never an empty match-all selector.
func TestCheckPodHealthy_OnlyDerivedLabelsIsUnverifiable(t *testing.T) {
	ctx := context.Background()
	clientset := fake.NewSimpleClientset(readyPod("unrelated", map[string]string{"app": "other"}))
	labels := map[string]string{signal.LabelJobName: "nightly-1", signal.LabelCronJobName: "nightly"}

	healthy, err := verify.CheckPodHealthy(ctx, clientset, "default", labels, 2*time.Second, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("CheckPodHealthy: %v", err)
	}
	if healthy {
		t.Error("expected false: only SAGE-derived labels must not become a match-all selector")
	}
}
