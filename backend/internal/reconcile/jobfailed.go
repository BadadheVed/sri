// backend/internal/reconcile/jobfailed.go
package reconcile

import (
	"context"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sre-platform/backend/internal/correlate"
	"sre-platform/backend/internal/signal"
)

// DefaultJobFailedDedupeWindow is how long after a JobFailed incident for a
// group (a CronJob, or a bare Job) another JobFailed signal for the same group
// is dropped. A CronJob that fails every minute makes a new Job, and a new
// BackoffLimitExceeded Event, per run, and each would otherwise be a paid
// investigation and a Slack message. An exported var so a test can set it; a
// Reconciler takes it at New. Zero turns JobFailed storm control off.
var DefaultJobFailedDedupeWindow = 30 * time.Minute

// MaxJobFailedKeys is the most groups the dedupe memory holds; the oldest go
// first, so a flood of distinct groups cannot grow it without limit.
const MaxJobFailedKeys = 1000

const signalTypeJobFailed = "JobFailed"

// SetJobFailedDedupeWindow changes the JobFailed dedupe window (0 = off).
func (r *Reconciler) SetJobFailedDedupeWindow(d time.Duration) {
	r.mu.Lock()
	r.jobFailedWindow = d
	r.mu.Unlock()
}

// JobFailedKeys reports how many groups the dedupe memory holds (for tests and
// diagnostics).
func (r *Reconciler) JobFailedKeys() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.jobFailedSeen)
}

// dropJobFailed reports whether a JobFailed signal is storm noise and must not
// start an incident: an incident for its group was created within the window,
// or the owning CronJob is already suspended (nothing more will run, and the
// suspend is what a human or SAGE would do next). Other signals never drop. A
// drop is logged, not audited: it would be noise of the same kind.
func (r *Reconciler) dropJobFailed(ctx context.Context, s signal.Signal) bool {
	if s.Type != signalTypeJobFailed {
		return false
	}
	r.mu.Lock()
	window := r.jobFailedWindow
	last, seen := r.jobFailedSeen[s.GroupKey]
	r.mu.Unlock()
	if window <= 0 {
		return false
	}
	if seen && time.Since(last) < window {
		slog.Info("JobFailed signal dropped, the group already has a recent incident", "group_key", s.GroupKey, "namespace", s.Namespace, "name", s.Name, "window", window)
		return true
	}
	if cronJob := s.Labels[signal.LabelCronJobName]; cronJob != "" && r.clientset != nil {
		cj, err := r.clientset.BatchV1().CronJobs(s.Namespace).Get(ctx, cronJob, metav1.GetOptions{})
		if err == nil && cj.Spec.Suspend != nil && *cj.Spec.Suspend {
			slog.Info("JobFailed signal dropped, the CronJob is already suspended", "namespace", s.Namespace, "cronjob", cronJob, "job", s.Name)
			return true
		}
		// Any other answer (not found, a failed read) lets the signal through:
		// storm control must never hide a failure it cannot vouch for.
	}
	return false
}

// noteJobFailed remembers that incident, which carries a JobFailed signal, was
// created now. Entries older than the window are pruned, and past
// MaxJobFailedKeys the oldest are dropped.
func (r *Reconciler) noteJobFailed(incident correlate.Incident) {
	isJob := false
	for _, s := range incident.Signals {
		if s.Type == signalTypeJobFailed {
			isJob = true
			break
		}
	}
	if !isJob {
		return
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobFailedWindow <= 0 {
		return
	}
	for k, at := range r.jobFailedSeen {
		if now.Sub(at) >= r.jobFailedWindow {
			delete(r.jobFailedSeen, k)
		}
	}
	r.jobFailedSeen[incident.GroupKey] = now
	for len(r.jobFailedSeen) > MaxJobFailedKeys {
		oldestKey, oldest := "", now
		for k, at := range r.jobFailedSeen {
			if !at.After(oldest) {
				oldestKey, oldest = k, at
			}
		}
		delete(r.jobFailedSeen, oldestKey)
	}
}
