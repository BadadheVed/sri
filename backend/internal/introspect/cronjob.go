package introspect

import (
	"context"
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/k8sresolve"
)

// Bounds on describe_cronjob's output.
const (
	maxCronJobRuns       = 5
	maxJobFailureRunes   = 500
	maxJobFailureReasonR = 100
)

// CronJobSummary is what describe_cronjob returns: how the CronJob is set up
// and how its newest Jobs went.
type CronJobSummary struct {
	CronJobName       string `json:"cronjob_name"`
	Schedule          string `json:"schedule"`
	Suspended         bool   `json:"suspended"`
	ConcurrencyPolicy string `json:"concurrency_policy"`
	// JobsFound counts every Job the CronJob owns; RecentJobs is the newest
	// maxCronJobRuns of them, newest first.
	JobsFound  int          `json:"jobs_found"`
	RecentJobs []CronJobRun `json:"recent_jobs"`
}

// CronJobRun is one Job of a CronJob. Status is "failed", "succeeded",
// "active" or "pending". The failure fields come from the Job's Failed
// condition; the message is cut to 500 characters, "…" included.
type CronJobRun struct {
	Name           string `json:"name"`
	Status         string `json:"status"`
	StartTime      string `json:"start_time,omitempty"`
	FailureReason  string `json:"failure_reason,omitempty"`
	FailureMessage string `json:"failure_message,omitempty"`
}

// DescribeCronJob summarizes a CronJob and its newest Jobs. name may be the
// CronJob's own name or the name of one of its Jobs (an incident carries the
// failed Job's name): a CronJob of that name wins, otherwise the Job is
// resolved to its owning CronJob. A Job with no CronJob owner is an error.
func DescribeCronJob(ctx context.Context, clientset kubernetes.Interface, namespace, name string) (CronJobSummary, error) {
	cronJob, err := clientset.BatchV1().CronJobs(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		owner, rerr := k8sresolve.OwningCronJob(ctx, clientset, namespace, name)
		if rerr != nil {
			return CronJobSummary{}, fmt.Errorf("describe cronjob: no CronJob named %s/%s, and %w", namespace, name, rerr)
		}
		if owner == "" {
			return CronJobSummary{}, fmt.Errorf("describe cronjob: job %s/%s is not owned by a CronJob", namespace, name)
		}
		cronJob, err = clientset.BatchV1().CronJobs(namespace).Get(ctx, owner, metav1.GetOptions{})
	}
	if err != nil {
		return CronJobSummary{}, fmt.Errorf("describe cronjob: %w", err)
	}

	jobs, err := k8sresolve.CronJobJobs(ctx, clientset, cronJob)
	if err != nil {
		return CronJobSummary{}, fmt.Errorf("describe cronjob: %w", err)
	}
	summary := CronJobSummary{
		CronJobName:       cronJob.Name,
		Schedule:          cronJob.Spec.Schedule,
		Suspended:         cronJob.Spec.Suspend != nil && *cronJob.Spec.Suspend,
		ConcurrencyPolicy: string(cronJob.Spec.ConcurrencyPolicy),
		JobsFound:         len(jobs),
		RecentJobs:        []CronJobRun{},
	}
	if summary.ConcurrencyPolicy == "" {
		summary.ConcurrencyPolicy = string(batchv1.AllowConcurrent) // the API default
	}
	for i := range jobs[:min(len(jobs), maxCronJobRuns)] {
		summary.RecentJobs = append(summary.RecentJobs, cronJobRun(&jobs[i]))
	}
	return summary, nil
}

func cronJobRun(job *batchv1.Job) CronJobRun {
	run := CronJobRun{Name: job.Name, Status: "pending"}
	if job.Status.StartTime != nil {
		run.StartTime = job.Status.StartTime.UTC().Format(time.RFC3339)
	}
	failed := k8sresolve.JobFailedCondition(job)
	switch {
	case failed != nil:
		run.Status = "failed"
		// One rune is kept for the "…" truncateRunes adds when it cuts.
		run.FailureReason, _ = truncateRunes(failed.Reason, maxJobFailureReasonR-1)
		run.FailureMessage, _ = truncateRunes(failed.Message, maxJobFailureRunes-1)
	case jobComplete(job):
		run.Status = "succeeded"
	case job.Status.Active > 0:
		run.Status = "active"
	}
	return run
}

func jobComplete(job *batchv1.Job) bool {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobComplete && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}
