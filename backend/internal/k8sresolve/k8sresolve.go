// Package k8sresolve holds Pod->ReplicaSet->Deployment resolution and
// revision-annotation parsing shared by execute.Executor (which mutates)
// and mcp-readonly-server's describe_deployment tool (which only reads) —
// extracted here so the two don't carry two copies of the same walk. It also
// resolves a Job's owning CronJob for the event watcher's group key, and lists
// a CronJob's own Jobs for suspend_cronjob's guard and describe_cronjob.
package k8sresolve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// RevisionAnnotation is the key the deployment controller itself sets on
// every ReplicaSet it owns, recording that ReplicaSet's revision number.
const RevisionAnnotation = "deployment.kubernetes.io/revision"

// ErrNotDeploymentManaged is wrapped by OwningDeployment's error when the Pod
// is not managed by a Deployment: no ReplicaSet owner (bare Pod, StatefulSet,
// DaemonSet, Job) or a ReplicaSet with no Deployment owner. It is a structural
// answer, unlike a failed API call, which never wraps it. Test with errors.Is.
var ErrNotDeploymentManaged = errors.New("not managed by a Deployment")

// OwningDeployment walks Pod -> ReplicaSet -> Deployment. Callers only ever
// have a Pod name (see correlate.Incident.Name — always a pod name, never a
// Deployment name), so this is the one place that resolution happens.
func OwningDeployment(ctx context.Context, clientset kubernetes.Interface, namespace, podName string) (string, error) {
	pod, err := clientset.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("resolve owning deployment: get pod %s/%s: %w", namespace, podName, err)
	}
	rsOwner := ownerOfKind(pod.OwnerReferences, "ReplicaSet")
	if rsOwner == nil {
		return "", fmt.Errorf("resolve owning deployment: pod %s/%s has no ReplicaSet owner (not Deployment-managed): %w", namespace, podName, ErrNotDeploymentManaged)
	}
	rs, err := clientset.AppsV1().ReplicaSets(namespace).Get(ctx, rsOwner.Name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("resolve owning deployment: get replicaset %s/%s: %w", namespace, rsOwner.Name, err)
	}
	deployOwner := ownerOfKind(rs.OwnerReferences, "Deployment")
	if deployOwner == nil {
		return "", fmt.Errorf("resolve owning deployment: replicaset %s/%s has no Deployment owner: %w", namespace, rs.Name, ErrNotDeploymentManaged)
	}
	return deployOwner.Name, nil
}

// OwningCronJob returns the name of the CronJob that owns the Job, or "" when
// the Job has no CronJob owner (a Job created by hand is normal, not an
// error). A Job that cannot be read is an error, as in OwningDeployment.
func OwningCronJob(ctx context.Context, clientset kubernetes.Interface, namespace, jobName string) (string, error) {
	job, err := clientset.BatchV1().Jobs(namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("resolve owning cronjob: get job %s/%s: %w", namespace, jobName, err)
	}
	if owner := ownerOfKind(job.OwnerReferences, "CronJob"); owner != nil {
		return owner.Name, nil
	}
	return "", nil
}

// Bounds on CronJobJobs' namespace listing: pages of jobsPageSize, at most
// jobsMaxPages of them. A namespace with more Jobs than that is an error, never
// a silently partial count.
const (
	jobsPageSize = 500
	jobsMaxPages = 10
)

// CronJobJobs returns the Jobs the CronJob owns (an owner reference of Kind
// CronJob with its name and UID, so the Jobs of an older CronJob that had the
// same name do not count), newest first by creation time. Creation times have
// one-second resolution, so Jobs created in the same second are ordered by
// name, descending (the CronJob controller's Job names grow with the scheduled
// time): the order never depends on how the API listed them.
func CronJobJobs(ctx context.Context, clientset kubernetes.Interface, cronJob *batchv1.CronJob) ([]batchv1.Job, error) {
	var owned []batchv1.Job
	opts := metav1.ListOptions{Limit: jobsPageSize}
	for page := 0; ; page++ {
		if page == jobsMaxPages {
			return nil, fmt.Errorf("list jobs in %s: more than %d Jobs in the namespace, not counting a partial list", cronJob.Namespace, jobsPageSize*jobsMaxPages)
		}
		list, err := clientset.BatchV1().Jobs(cronJob.Namespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list jobs in %s: %w", cronJob.Namespace, err)
		}
		for _, j := range list.Items {
			for _, ref := range j.OwnerReferences {
				if ref.Kind == "CronJob" && ref.Name == cronJob.Name && ref.UID == cronJob.UID {
					owned = append(owned, j)
					break
				}
			}
		}
		if list.Continue == "" {
			break
		}
		opts.Continue = list.Continue
	}
	sort.SliceStable(owned, func(a, b int) bool {
		ta, tb := owned[a].CreationTimestamp, owned[b].CreationTimestamp
		if !ta.Equal(&tb) {
			return tb.Before(&ta)
		}
		return owned[a].Name > owned[b].Name
	})
	return owned, nil
}

// JobFailedCondition returns the Job's Failed condition when it is true, nil
// otherwise.
func JobFailedCondition(job *batchv1.Job) *batchv1.JobCondition {
	for i := range job.Status.Conditions {
		c := &job.Status.Conditions[i]
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return c
		}
	}
	return nil
}

func ownerOfKind(refs []metav1.OwnerReference, kind string) *metav1.OwnerReference {
	for i := range refs {
		if refs[i].Kind == kind {
			return &refs[i]
		}
	}
	return nil
}

// Revision parses the deployment-controller-set RevisionAnnotation off a
// Deployment's or ReplicaSet's annotations.
func Revision(annotations map[string]string) (int64, error) {
	raw, ok := annotations[RevisionAnnotation]
	if !ok {
		return 0, fmt.Errorf("missing %s annotation", RevisionAnnotation)
	}
	rev, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("malformed %s annotation %q: %w", RevisionAnnotation, raw, err)
	}
	return rev, nil
}

// OwnedBy reports whether refs contains an owner reference with the given
// UID — UID, not name, is the only safe equality check for ownership.
func OwnedBy(refs []metav1.OwnerReference, uid types.UID) bool {
	for _, ref := range refs {
		if ref.UID == uid {
			return true
		}
	}
	return false
}
