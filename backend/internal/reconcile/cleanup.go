// backend/internal/reconcile/cleanup.go
package reconcile

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/correlate"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/verify"
)

// maxEvidenceChars is how much of a dead pod's status.reason and
// status.message the failed_pod_evidence audit entry keeps.
const maxEvidenceChars = 500

// onCleanupDiagnosis handles a cleanup_failed_pod diagnosis that already
// passed the applicability, enabled and params checks. The action never asks a
// human (one question per evicted pod would recreate the noise that PodEvicted's
// quiet path removed), so it follows the mode like any non-approval-only action:
// auto runs it, anything else records a quiet no-action and runs nothing. It
// never reaches recordRemediationAttempt or the MaxAuto cap: evicted pods of
// one ReplicaSet share a group key, and deleting a dead pod is hygiene, not a
// remediation attempt.
func (r *Reconciler) onCleanupDiagnosis(ctx context.Context, incident correlate.Incident, incidentID string, pol policy.Policy, diag *analyze.Diagnosis) {
	decision := gate.Evaluate(diag.RecommendedAction, pol.Mode)
	if decision.RequiresApproval {
		r.skipCleanupNeedsAutoMode(ctx, incidentID, diag)
		return
	}
	// The pod is read (and the evidence audited) before anything is recorded, so
	// a pod that is skipped quietly leaves no action row behind.
	ev := r.recordFailedPodEvidence(ctx, incident, incidentID)
	switch ev.kind {
	case evidenceNoController:
		r.quietCleanupSkip(ctx, incidentID, diag, skipNoController)
		return
	case evidenceNotFailed:
		r.quietCleanupSkip(ctx, incidentID, diag, skipNotFailedYet)
		return
	}
	actionID, err := r.store.CreateRemediationAction(ctx, incidentID, diag.RecommendedAction, false, decision.Reason)
	if err != nil {
		slog.Error("CreateRemediationAction failed", "incident_id", incidentID, "error", err)
		return
	}
	slog.Info("gate decision", "incident_id", incidentID, "action_id", actionID, "action", diag.RecommendedAction, "requires_approval", false, "reason", decision.Reason)
	r.cleanupAndVerify(ctx, incident, incidentID, actionID, diag, ev)
}

// Reasons of a quiet cleanup skip (diagnosis_no_action, quiet:true).
const (
	skipNeedsAutoMode = cleanupNeedsAutoReason
	skipNoController  = "no_controller"
	skipNotFailedYet  = "not_failed_yet"
	skipStillDeleting = "still_terminating"
)

func (r *Reconciler) skipCleanupNeedsAutoMode(ctx context.Context, incidentID string, diag *analyze.Diagnosis) {
	r.quietCleanupSkip(ctx, incidentID, diag, skipNeedsAutoMode)
}

// quietCleanupSkip is the existing quiet no-action path for a cleanup that will
// not run, with the reason: audited as diagnosis_no_action quiet:true, nothing
// posted to Slack, nothing parked or run. A storm of evicted pods must not turn
// into one note per pod (manual mode, bare pods, pods not Failed yet, pods stuck
// terminating).
func (r *Reconciler) quietCleanupSkip(ctx context.Context, incidentID string, diag *analyze.Diagnosis, reason string) {
	slog.Info("cleanup_failed_pod skipped quietly", "incident_id", incidentID, "failure_mode", diag.FailureMode, "reason", reason)
	detail := map[string]any{
		"failure_mode": diag.FailureMode, "confidence": diag.Confidence, "quiet": true,
		"reason": reason, "action": diag.RecommendedAction,
	}
	if diag.Summary != "" {
		detail["summary"] = diag.Summary
	}
	if err := r.store.WriteAudit(ctx, incidentID, "diagnosis_no_action", detail); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
}

// evidenceKind says what recordFailedPodEvidence found.
type evidenceKind int

const (
	evidenceOK           evidenceKind = iota // Failed, controller-owned, not being deleted: go on
	evidenceGone                             // NotFound
	evidenceUnavailable                      // the evidence could not be read or stored: do not delete
	evidenceNotFailed                        // any phase but Failed: quiet skip, never evict
	evidenceNoController                     // a bare pod: quiet skip, never evict
	evidenceDeleting                         // has a deletionTimestamp: wait for it to go
)

// failedPodEvidence is what recordFailedPodEvidence found.
type failedPodEvidence struct {
	kind evidenceKind
	uid  string
	err  error // set for evidenceUnavailable
}

// recordFailedPodEvidence reads the dead pod with the backend's own client and
// writes the failed_pod_evidence audit entry BEFORE anything is evicted: its
// status reason and message (each cut to maxEvidenceChars), phase, node, owner
// and UID. Whatever it finds, including a failed read, is audited, and the
// caller acts on the kind: only evidenceOK is evicted after the audit commits.
// The executor re-checks UID, phase, controller and deletionTimestamp itself.
func (r *Reconciler) recordFailedPodEvidence(ctx context.Context, incident correlate.Incident, incidentID string) failedPodEvidence {
	detail := map[string]any{"pod": incident.Name, "namespace": incident.Namespace}
	var ev failedPodEvidence

	var pod *corev1.Pod
	var err error
	if r.clientset == nil {
		err = fmt.Errorf("no cluster client to read the pod with")
	} else {
		pod, err = r.clientset.CoreV1().Pods(incident.Namespace).Get(ctx, incident.Name, metav1.GetOptions{})
	}
	switch {
	case apierrors.IsNotFound(err):
		ev.kind = evidenceGone
		detail["error"] = "pod not found: it is already gone"
	case err != nil:
		ev.kind = evidenceUnavailable
		ev.err = fmt.Errorf("could not read the pod: %w", err)
		detail["error"] = ev.err.Error()
	default:
		detail["reason"] = truncateChars(pod.Status.Reason, maxEvidenceChars)
		detail["message"] = truncateChars(pod.Status.Message, maxEvidenceChars)
		detail["phase"] = string(pod.Status.Phase)
		detail["node"] = pod.Spec.NodeName
		owner := metav1.GetControllerOf(pod)
		if owner != nil {
			detail["owner_kind"], detail["owner_name"] = owner.Kind, owner.Name
		}
		detail["uid"] = string(pod.UID)
		ev.uid = string(pod.UID)
		switch {
		case pod.Status.Phase != corev1.PodFailed:
			// The kubelet's Evicted event can precede the Failed phase.
			ev.kind = evidenceNotFailed
			detail["skipped"] = skipNotFailedYet
		case owner == nil:
			ev.kind = evidenceNoController
			detail["skipped"] = skipNoController
		case pod.DeletionTimestamp != nil:
			ev.kind = evidenceDeleting
			detail["deleting"] = true
		}
	}
	if werr := r.store.WriteAudit(ctx, incidentID, "failed_pod_evidence", detail); werr != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", werr)
		if ev.kind == evidenceOK {
			return failedPodEvidence{kind: evidenceUnavailable, err: fmt.Errorf("could not preserve failed pod evidence: %w", werr)}
		}
	}
	return ev
}

// truncateChars cuts s to at most n characters (runes).
func truncateChars(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// cleanupAndVerify runs one cleanup_failed_pod: evidence first, then the
// eviction (the executor's, never a direct delete), then a check that the pod is gone. A success posts nothing to Slack
// (it is hygiene; the audit trail records it) and a failure posts the normal
// failure note.
func (r *Reconciler) cleanupAndVerify(ctx context.Context, incident correlate.Incident, incidentID, actionID string, diag *analyze.Diagnosis, ev failedPodEvidence) {
	label := diag.RecommendedAction

	switch ev.kind {
	case evidenceGone:
		// Nothing left to read or evict: what the action was for is already true.
		r.markCleanupResolved(ctx, incident, incidentID, actionID, "already_gone")
		return
	case evidenceUnavailable:
		r.failRemediation(ctx, incident, incidentID, actionID, "", "", diag, "remediation_failed", "not_executed",
			label+" was NOT run for pod "+incident.Namespace+"/"+incident.Name+": "+slackapproval.EscapeMrkdwn(ev.err.Error())+"; manual intervention is required", ev.err)
		return
	case evidenceDeleting:
		// Already on its way out: no second eviction, just wait for it to go. If it
		// does not within the poll it is skipped quietly, never reported as a failure.
		gone, err := verify.CheckPodGone(ctx, r.clientset, incident.Namespace, incident.Name, ev.uid, r.verifyTimeout, time.Second)
		switch {
		case err != nil:
			r.failRemediation(ctx, incident, incidentID, actionID, "", "", diag, "verification_failed", "unverified",
				label+" could not be verified ("+slackapproval.EscapeMrkdwn(err.Error())+"); check pod "+incident.Namespace+"/"+incident.Name, err)
		case gone:
			r.markCleanupResolved(ctx, incident, incidentID, actionID, "already_deleting")
		default:
			if err := r.store.MarkFailed(ctx, actionID, "not_executed"); err != nil {
				slog.Error("MarkFailed failed", "action_id", actionID, "error", err)
			}
			r.quietCleanupSkip(ctx, incidentID, diag, skipStillDeleting)
		}
		return
	}

	if err := r.restarter.CleanupFailedPod(ctx, incident.Namespace, incident.Name, ev.uid); err != nil {
		r.recordExecutionFailure(ctx, incident, incidentID, actionID, "", "", diag, label, err)
		return
	}
	slog.Info("remediation executed", "incident_id", incidentID, "action_id", actionID, "action", label, "namespace", incident.Namespace, "name", incident.Name)
	if err := r.store.MarkExecuted(ctx, actionID); err != nil {
		slog.Error("MarkExecuted failed", "action_id", actionID, "error", err)
	}

	gone, err := verify.CheckPodGone(ctx, r.clientset, incident.Namespace, incident.Name, ev.uid, r.verifyTimeout, time.Second)
	if err != nil {
		slog.Error("verification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
		r.failRemediation(ctx, incident, incidentID, actionID, "", "", diag, "verification_failed", "unverified",
			label+" ran, but could not be verified ("+slackapproval.EscapeMrkdwn(err.Error())+"); check pod "+incident.Namespace+"/"+incident.Name, err)
		return
	}
	if !gone {
		r.failRemediation(ctx, incident, incidentID, actionID, "", "", diag, "verification_failed", "unverified",
			label+" ran, but pod "+incident.Namespace+"/"+incident.Name+" is still there; check it (a finalizer may be holding it)",
			fmt.Errorf("pod %s/%s (uid %s) still exists after the eviction", incident.Namespace, incident.Name, ev.uid))
		return
	}
	r.markCleanupResolved(ctx, incident, incidentID, actionID, "evicted")
}

// markCleanupResolved records a verified cleanup (outcome "resolved") with no
// Slack message.
func (r *Reconciler) markCleanupResolved(ctx context.Context, incident correlate.Incident, incidentID, actionID, how string) {
	slog.Info("remediation verified", "incident_id", incidentID, "action_id", actionID, "outcome", "resolved", "how", how)
	if err := r.store.MarkVerified(ctx, actionID, "resolved"); err != nil {
		slog.Error("MarkVerified failed", "action_id", actionID, "error", err)
	}
	if err := r.store.WriteAudit(ctx, incidentID, "remediation_verified", map[string]any{
		"outcome": "resolved", "action": analyze.ActionCleanupFailedPod, "pod": incident.Name, "how": how,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
}
