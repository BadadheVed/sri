package verify

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/signal"
)

// CheckPodHealthy polls until at least one pod matching labels in namespace
// reports Ready, or timeout elapses.
//
// An empty podLabels map is treated as unverifiable and returns (false, nil)
// immediately without querying the API. labels.SelectorFromSet on an empty
// map produces an empty selector string, which the Kubernetes API interprets
// as "match every pod in the namespace" — so without this guard, any
// unrelated healthy pod in the namespace would make this return true, and
// the reconcile loop would record a remediation as "resolved" having
// verified nothing real. This happens whenever the watcher's live pod Get
// call fails and leaves Labels as an empty map (see k8swatch/watcher.go).
//
// SAGE-derived signal labels (pull_cause, job_name, cronjob_name) are dropped
// first: no pod carries them, so they would make the selector match nothing.
func CheckPodHealthy(ctx context.Context, clientset kubernetes.Interface, namespace string, podLabels map[string]string, timeout, pollInterval time.Duration) (bool, error) {
	podLabels = signal.PodSelectorLabels(podLabels)
	if len(podLabels) == 0 {
		return false, nil
	}
	deadline := time.Now().Add(timeout)
	selector := labels.SelectorFromSet(podLabels).String()

	for {
		pods, err := clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return false, err
		}
		for _, p := range pods.Items {
			if isReady(p) {
				return true, nil
			}
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func isReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// CheckDeploymentRolledOut polls the named Deployment until its rollout has
// finished (UpdatedReplicas and ReadyReplicas both equal the desired
// replica count, and the controller has observed the latest spec
// generation) or timeout elapses. Used by the four Deployment-targeting
// actions; CheckPodHealthy remains restart_pod's own check since it
// verifies a specific replacement pod by label, not a whole rollout.
//
// An empty deploymentName is treated as unverifiable and returns (false,
// nil) immediately, mirroring CheckPodHealthy's empty-labels guard.
func CheckDeploymentRolledOut(ctx context.Context, clientset kubernetes.Interface, namespace, deploymentName string, timeout, pollInterval time.Duration) (bool, error) {
	if deploymentName == "" {
		return false, nil
	}
	deadline := time.Now().Add(timeout)
	for {
		d, err := clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if rolledOut(d) {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func rolledOut(d *appsv1.Deployment) bool {
	desired := int32(1)
	if d.Spec.Replicas != nil {
		desired = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation &&
		d.Status.UpdatedReplicas == desired &&
		d.Status.ReadyReplicas == desired
}

// CheckCronJobSuspended reads the named CronJob once and reports whether
// spec.suspend is true: suspend_cronjob's verification. Nothing needs to roll
// out, so there is no polling. A CronJob that cannot be read is an error, never
// "not suspended".
func CheckCronJobSuspended(ctx context.Context, clientset kubernetes.Interface, namespace, name string) (bool, error) {
	if name == "" {
		return false, fmt.Errorf("verify cronjob: no CronJob name to read back")
	}
	cj, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("verify cronjob: get cronjob %s/%s: %w", namespace, name, err)
	}
	return cj.Spec.Suspend != nil && *cj.Spec.Suspend, nil
}

// CheckPodGone polls until the pod that had uid under this name is gone
// (NotFound, or another pod with a different UID now has the name), or timeout
// elapses: cleanup_failed_pod's verification. The same pod still there when
// time runs out is (false, nil). A read that fails, or a missing namespace,
// name or uid, is an error, never "gone".
func CheckPodGone(ctx context.Context, clientset kubernetes.Interface, namespace, name, uid string, timeout, pollInterval time.Duration) (bool, error) {
	if namespace == "" || name == "" || uid == "" {
		return false, fmt.Errorf("verify pod gone: namespace, name and uid are required")
	}
	deadline := time.Now().Add(timeout)
	for {
		pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return true, nil
		case err != nil:
			return false, fmt.Errorf("verify pod gone: get pod %s/%s: %w", namespace, name, err)
		case string(pod.UID) != uid:
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
