package execute

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/k8sresolve"
)

type Executor struct {
	clientset kubernetes.Interface
}

func NewExecutor(clientset kubernetes.Interface) *Executor {
	return &Executor{clientset: clientset}
}

// RestartPod evicts the pod through the Eviction API so its controller
// recreates it and any PodDisruptionBudget is honoured. A pod that is already
// gone counts as success, since a remediation action must be safe to retry.
//
// It refuses a pod with no controller owner (nothing would replace it, so the
// restart is permanent) and a DaemonSet pod (it comes straight back to the
// same node, so nothing changes). A PodDisruptionBudget that blocks the
// eviction (HTTP 429) is reported, never worked around by deleting the pod.
func (e *Executor) RestartPod(ctx context.Context, namespace, name string) error {
	pod, err := e.clientset.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("restart pod: get pod %s/%s: %w", namespace, name, err)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return fmt.Errorf("restart pod: pod %s/%s has no controller, so nothing would recreate it; needs a human", namespace, name)
	}
	if owner.Kind == "DaemonSet" {
		return fmt.Errorf("restart pod: pod %s/%s belongs to a DaemonSet and would come straight back unchanged; needs a human", namespace, name)
	}

	err = e.clientset.CoreV1().Pods(namespace).EvictV1(ctx, &policyv1.Eviction{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
	})
	switch {
	case err == nil, apierrors.IsNotFound(err):
		return nil
	case apierrors.IsTooManyRequests(err):
		return fmt.Errorf("restart pod: eviction of %s/%s was blocked by a PodDisruptionBudget; needs a human: %w", namespace, name, err)
	default:
		return fmt.Errorf("restart pod: evict %s/%s: %w", namespace, name, err)
	}
}

// ScaleDeployment resolves podName's owning Deployment and sets its replica
// count via the scale subresource (so RBAC only needs `update` on
// deployments/scale, not on the Deployment object itself).
//
// It refuses replicas below analyze.ScaleMinReplicas (scale-to-zero needs a
// human), above analyze.ScaleMaxReplicas, and a scale-up beyond
// analyze.ScaleUpLimit of the live count. A refusal never calls UpdateScale.
func (e *Executor) ScaleDeployment(ctx context.Context, namespace, podName string, replicas int32) (string, error) {
	deploymentName, err := k8sresolve.OwningDeployment(ctx, e.clientset, namespace, podName)
	if err != nil {
		return "", err
	}
	scale, err := e.clientset.AppsV1().Deployments(namespace).GetScale(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return deploymentName, fmt.Errorf("scale deployment: get scale for %s/%s: %w", namespace, deploymentName, err)
	}
	// Scale-to-zero is a human decision, and a scale-up is bounded against what
	// is running now, so a bad value from any caller never reaches the cluster.
	if replicas < analyze.ScaleMinReplicas {
		return deploymentName, fmt.Errorf("scale deployment: replicas must be at least %d, got %d for %s/%s; scaling to zero needs a human", analyze.ScaleMinReplicas, replicas, namespace, deploymentName)
	}
	if replicas > analyze.ScaleMaxReplicas {
		return deploymentName, fmt.Errorf("scale deployment: replicas must be at most %d, got %d for %s/%s; needs a human", analyze.ScaleMaxReplicas, replicas, namespace, deploymentName)
	}
	if limit := analyze.ScaleUpLimit(scale.Spec.Replicas); replicas > limit {
		return deploymentName, fmt.Errorf("scale deployment: %s/%s runs %d replicas, so one step may go to at most %d (max of 2x current and current+2), not %d; needs a human", namespace, deploymentName, scale.Spec.Replicas, limit, replicas)
	}
	scale.Spec.Replicas = replicas
	if _, err := e.clientset.AppsV1().Deployments(namespace).UpdateScale(ctx, deploymentName, scale, metav1.UpdateOptions{}); err != nil {
		return deploymentName, fmt.Errorf("scale deployment: update scale for %s/%s: %w", namespace, deploymentName, err)
	}
	return deploymentName, nil
}

// PatchResources bumps memory and/or CPU limits on every container in the
// owning Deployment's pod template. At least one of memoryLimit/cpuLimit
// must be non-empty — ai/ enforces this upstream (see investigate.py); this
// re-checks as defense-in-depth. Uses a strategic-merge patch keyed on
// container name so requests, and whichever of memory/cpu wasn't given, are
// left untouched.
func (e *Executor) PatchResources(ctx context.Context, namespace, podName, memoryLimit, cpuLimit string) (string, error) {
	if memoryLimit == "" && cpuLimit == "" {
		return "", fmt.Errorf("patch resources: at least one of memoryLimit or cpuLimit is required")
	}
	deploymentName, err := k8sresolve.OwningDeployment(ctx, e.clientset, namespace, podName)
	if err != nil {
		return "", err
	}
	deployment, err := e.clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return deploymentName, fmt.Errorf("patch resources: get deployment %s/%s: %w", namespace, deploymentName, err)
	}

	limits := map[string]string{}
	if memoryLimit != "" {
		if _, err := resource.ParseQuantity(memoryLimit); err != nil {
			return deploymentName, fmt.Errorf("patch resources: invalid memory quantity %q: %w", memoryLimit, err)
		}
		limits["memory"] = memoryLimit
	}
	if cpuLimit != "" {
		if _, err := resource.ParseQuantity(cpuLimit); err != nil {
			return deploymentName, fmt.Errorf("patch resources: invalid cpu quantity %q: %w", cpuLimit, err)
		}
		limits["cpu"] = cpuLimit
	}

	containerPatches := make([]map[string]any, 0, len(deployment.Spec.Template.Spec.Containers))
	for _, c := range deployment.Spec.Template.Spec.Containers {
		containerPatches = append(containerPatches, map[string]any{
			"name":      c.Name,
			"resources": map[string]any{"limits": limits},
		})
	}
	patch := map[string]any{
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": containerPatches}}},
	}
	patchBytes, err := json.Marshal(patch)
	if err != nil {
		return deploymentName, fmt.Errorf("patch resources: marshal patch: %w", err)
	}
	if _, err := e.clientset.AppsV1().Deployments(namespace).Patch(ctx, deploymentName, types.StrategicMergePatchType, patchBytes, metav1.PatchOptions{}); err != nil {
		return deploymentName, fmt.Errorf("patch resources: patch deployment %s/%s: %w", namespace, deploymentName, err)
	}
	return deploymentName, nil
}

// RollbackDeployment reverts the Deployment owning podName to the
// ReplicaSet revision immediately below its current one — the same
// algorithm `kubectl rollout undo` uses, reimplemented here because
// client-go has no standalone Rollback API (the old extensions/v1beta1
// Rollback subresource is long gone): list every ReplicaSet the Deployment
// owns, read each one's "deployment.kubernetes.io/revision" annotation
// (set by the deployment controller itself, not user-managed), and replace
// the Deployment's spec.template with the ReplicaSet's whose revision is
// the highest one still below the Deployment's own current revision.
// Revision numbers are not guaranteed contiguous (pruned by
// revisionHistoryLimit), so "previous" means "closest below current," not
// "current - 1".
//
// This uses a full Get+Update (not a Patch) deliberately: a strategic
// merge patch on containers/env/volumes only ever adds or overwrites by
// name, it can't remove an entry that existed in the live template but not
// the target one — which is exactly what a real rollback needs to do if a
// container/volume was added between the two revisions. RetryOnConflict
// handles the case where the Deployment changed between our Get and
// Update.
func (e *Executor) RollbackDeployment(ctx context.Context, namespace, podName string) (string, error) {
	deploymentName, err := k8sresolve.OwningDeployment(ctx, e.clientset, namespace, podName)
	if err != nil {
		return "", err
	}

	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		deployment, err := e.clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("rollback deployment: get deployment %s/%s: %w", namespace, deploymentName, err)
		}
		currentRevision, err := k8sresolve.Revision(deployment.Annotations)
		if err != nil {
			return fmt.Errorf("rollback deployment: deployment %s/%s: %w", namespace, deploymentName, err)
		}

		rsList, err := e.clientset.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.Set(deployment.Spec.Selector.MatchLabels).String(),
		})
		if err != nil {
			return fmt.Errorf("rollback deployment: list replicasets for %s/%s: %w", namespace, deploymentName, err)
		}

		var target *appsv1.ReplicaSet
		var targetRevision int64
		for i := range rsList.Items {
			rs := &rsList.Items[i]
			if !k8sresolve.OwnedBy(rs.OwnerReferences, deployment.UID) {
				continue
			}
			rev, err := k8sresolve.Revision(rs.Annotations)
			if err != nil {
				continue // unlabeled/malformed RS — skip rather than fail the whole rollback
			}
			if rev < currentRevision && rev > targetRevision {
				target, targetRevision = rs, rev
			}
		}
		if target == nil {
			return fmt.Errorf("rollback deployment: no revision older than current (%d) found for %s/%s, nothing to roll back to", currentRevision, namespace, deploymentName)
		}

		deployment.Spec.Template = *target.Spec.Template.DeepCopy()
		// The ReplicaSet's template carries the controller's own hash label;
		// `kubectl rollout undo` drops it, and a stale copy would be permanent
		// drift for GitOps tools and a later unexpected rollout.
		delete(deployment.Spec.Template.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
		if deployment.Annotations == nil {
			deployment.Annotations = map[string]string{}
		}
		deployment.Annotations["kubernetes.io/change-cause"] = fmt.Sprintf("sage rollback to revision %d", targetRevision)

		_, err = e.clientset.AppsV1().Deployments(namespace).Update(ctx, deployment, metav1.UpdateOptions{})
		return err
	})
	return deploymentName, err
}

// RolloutRestart restarts every pod of the Deployment owning podName by
// stamping spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]
// with the current time, which is exactly what `kubectl rollout restart`
// does; the Deployment's own rolling-update settings then replace the pods
// a batch at a time.
//
// It refuses a paused Deployment (the controller would ignore the change
// until someone resumes it) and one with fewer than 2 replicas (a rolling
// restart of a single pod is downtime), because both need a person.
func (e *Executor) RolloutRestart(ctx context.Context, namespace, podName string) (string, error) {
	deploymentName, err := k8sresolve.OwningDeployment(ctx, e.clientset, namespace, podName)
	if err != nil {
		return "", err
	}
	deployment, err := e.clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return deploymentName, fmt.Errorf("rollout restart: get deployment %s/%s: %w", namespace, deploymentName, err)
	}
	if deployment.Spec.Paused {
		return deploymentName, fmt.Errorf("rollout restart: deployment %s/%s is paused, so a restart would not roll out; needs a human", namespace, deploymentName)
	}
	replicas := int32(1) // unset means 1 in Kubernetes
	if deployment.Spec.Replicas != nil {
		replicas = *deployment.Spec.Replicas
	}
	if replicas < 2 {
		return deploymentName, fmt.Errorf("rollout restart: deployment %s/%s has fewer than 2 replicas (%d), so a restart means downtime; needs a human", namespace, deploymentName, replicas)
	}

	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339)},
	}}}})
	if err != nil {
		return deploymentName, fmt.Errorf("rollout restart: marshal patch: %w", err)
	}
	if _, err := e.clientset.AppsV1().Deployments(namespace).Patch(ctx, deploymentName, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return deploymentName, fmt.Errorf("rollout restart: patch deployment %s/%s: %w", namespace, deploymentName, err)
	}
	return deploymentName, nil
}

// probeField describes one tunable probe timing: the loosen_probes parameter
// that names it, its field in the pod spec, the value Kubernetes uses when the
// field is unset, and the range this action accepts.
type probeField struct {
	json     string
	def      int32
	min, max int32
	current  func(*corev1.Probe) int32
}

var probeFields = map[string]probeField{
	"timeout_seconds":       {"timeoutSeconds", 1, 1, 30, func(p *corev1.Probe) int32 { return p.TimeoutSeconds }},
	"failure_threshold":     {"failureThreshold", 3, 1, 10, func(p *corev1.Probe) int32 { return p.FailureThreshold }},
	"initial_delay_seconds": {"initialDelaySeconds", 0, 0, 300, func(p *corev1.Probe) int32 { return p.InitialDelaySeconds }},
	"period_seconds":        {"periodSeconds", 10, 1, 60, func(p *corev1.Probe) int32 { return p.PeriodSeconds }},
}

// effective is the value Kubernetes applies: an unset (0) field takes its
// default. initial_delay_seconds defaults to 0, so 0 is simply 0 there.
func (f probeField) effective(p *corev1.Probe) int32 {
	if v := f.current(p); v != 0 {
		return v
	}
	return f.def
}

func probeOf(c *corev1.Container, kind string) *corev1.Probe {
	switch kind {
	case "liveness":
		return c.LivenessProbe
	case "readiness":
		return c.ReadinessProbe
	default:
		return c.StartupProbe
	}
}

// LoosenProbes makes the named probe ("liveness", "readiness" or "startup") of
// the Deployment owning podName more tolerant, so a slow but healthy app stops
// being killed by its own probes. changes holds the new values, keyed by
// timeout_seconds, failure_threshold, initial_delay_seconds and period_seconds.
//
// Any bad probe name, unknown key or out-of-range value rejects the whole call
// before the cluster is touched. It only ever raises: for each container that
// already has that probe, a requested value at or below the current one (an
// unset field counts as the Kubernetes default) is skipped, and a container
// without the probe is left alone, so no probe is ever added. If nothing would
// change it errors instead of patching. One strategic-merge patch, keyed by
// container name, applies the rest; the pod template changes, so Kubernetes
// rolls the pods.
//
// It refuses a paused Deployment (the controller would ignore the change). It
// does not need 2 replicas: a probe change on one replica is a normal rolling
// update.
func (e *Executor) LoosenProbes(ctx context.Context, namespace, podName, probe string, changes map[string]int32) (string, error) {
	if probe != "liveness" && probe != "readiness" && probe != "startup" {
		return "", fmt.Errorf("loosen probes: probe %q must be liveness, readiness or startup", probe)
	}
	if len(changes) == 0 {
		return "", fmt.Errorf("loosen probes: at least one of timeout_seconds, failure_threshold, initial_delay_seconds, period_seconds is required")
	}
	for key, v := range changes {
		f, ok := probeFields[key]
		if !ok {
			return "", fmt.Errorf("loosen probes: unknown field %q", key)
		}
		if v < f.min || v > f.max {
			return "", fmt.Errorf("loosen probes: %s %d is outside %d..%d", key, v, f.min, f.max)
		}
	}

	deploymentName, err := k8sresolve.OwningDeployment(ctx, e.clientset, namespace, podName)
	if err != nil {
		return "", err
	}
	deployment, err := e.clientset.AppsV1().Deployments(namespace).Get(ctx, deploymentName, metav1.GetOptions{})
	if err != nil {
		return deploymentName, fmt.Errorf("loosen probes: get deployment %s/%s: %w", namespace, deploymentName, err)
	}
	if deployment.Spec.Paused {
		return deploymentName, fmt.Errorf("loosen probes: deployment %s/%s is paused, so the change would not roll out; needs a human", namespace, deploymentName)
	}

	var containerPatches []map[string]any
	for i := range deployment.Spec.Template.Spec.Containers {
		c := &deployment.Spec.Template.Spec.Containers[i]
		p := probeOf(c, probe)
		if p == nil {
			continue
		}
		raised := map[string]int32{}
		for key, want := range changes {
			f := probeFields[key]
			if want > f.effective(p) {
				raised[f.json] = want
			}
		}
		if len(raised) > 0 {
			containerPatches = append(containerPatches, map[string]any{"name": c.Name, probe + "Probe": raised})
		}
	}
	if len(containerPatches) == 0 {
		return deploymentName, fmt.Errorf("loosen probes: deployment %s/%s has no container whose %s probe is below the requested values, nothing to loosen; needs a human", namespace, deploymentName, probe)
	}

	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": containerPatches}}}})
	if err != nil {
		return deploymentName, fmt.Errorf("loosen probes: marshal patch: %w", err)
	}
	if _, err := e.clientset.AppsV1().Deployments(namespace).Patch(ctx, deploymentName, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return deploymentName, fmt.Errorf("loosen probes: patch deployment %s/%s: %w", namespace, deploymentName, err)
	}
	return deploymentName, nil
}
