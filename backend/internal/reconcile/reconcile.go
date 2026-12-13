// backend/internal/reconcile/reconcile.go
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/kubernetes"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/correlate"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/k8sresolve"
	"sre-platform/backend/internal/mcpexecute"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/verify"
)

// Remediator is satisfied by both execute.Executor (direct client-go calls)
// and mcpexecute.Client (calls tools over MCP). The four Deployment-
// targeting methods return the resolved Deployment name so
// executeAndVerify can verify against it without re-resolving Pod->RS->
// Deployment itself.
type Remediator interface {
	RestartPod(ctx context.Context, namespace, name string) error
	ScaleDeployment(ctx context.Context, namespace, podName string, replicas int32) (deploymentName string, err error)
	PatchResources(ctx context.Context, namespace, podName, memoryLimit, cpuLimit string) (deploymentName string, err error)
	RollbackDeployment(ctx context.Context, namespace, podName string) (deploymentName string, err error)
	RolloutRestart(ctx context.Context, namespace, podName string) (deploymentName string, err error)
	LoosenProbes(ctx context.Context, namespace, podName, probe string, changes map[string]int32) (deploymentName string, err error)
	// SuspendCronJob takes the failed Job's name and returns the name of the
	// CronJob it suspended (or found already suspended).
	SuspendCronJob(ctx context.Context, namespace, jobName string) (cronJobName string, err error)
	// SetImagePullSecret adds secretName (picked by the approver in Slack) to
	// the Deployment's pod template imagePullSecrets.
	SetImagePullSecret(ctx context.Context, namespace, deployment, secretName string) error
	// CleanupFailedPod removes one dead (Failed, controller-owned) pod through the
	// Eviction API (UID precondition, no delete verb); a pod
	// already gone is success.
	CleanupFailedPod(ctx context.Context, namespace, podName string) error
}

// IncidentPublisher dispatches a newly-detected, not-yet-diagnosed incident
// to ai/ for diagnosis. Satisfied by *incidentqueue.Client in production.
type IncidentPublisher interface {
	PublishPendingIncident(ctx context.Context, incidentID string, incident correlate.Incident) error
}

// defaultMaxAuto caps how many times SAGE will auto-execute any remediation
// action for the same underlying object (see signal.Signal.GroupKey) before
// giving up and alerting a human instead, when no runtime policy source is
// set. With one, the cap comes from policy.Policy.MaxAuto. The count is
// in-memory and resets on backend restart; that's an accepted tradeoff for a
// v1 safety cap, not a persisted circuit breaker.
const defaultMaxAuto = 5

// staticPolicy is the policy used until SetPolicySource is called: the mode
// New was given, the original fixed cap, and every remediation action
// enabled, i.e. exactly how the reconciler behaved before policy could change
// at runtime.
type staticPolicy struct{ p policy.Policy }

func (s staticPolicy) Snapshot() policy.Policy { return s.p }

func newStaticPolicy(mode gate.Mode) staticPolicy {
	return staticPolicy{p: policy.New(mode, defaultMaxAuto, policy.RemediationActions())}
}

// DispatchPublishRetries and DispatchPublishBackoff bound how hard
// dispatchIncident retries a failed NATS publish before giving up and
// dead-lettering the incident. Exported vars, not consts, so tests can
// shrink the backoff instead of eating real wall-clock time.
var (
	DispatchPublishRetries = 3
	DispatchPublishBackoff = 150 * time.Millisecond
)

// defaultApprovalTTL is how long a posted approval request stays decidable
// unless SetApprovalTTL says otherwise (APPROVAL_TTL / Helm approvalTtl).
const defaultApprovalTTL = 24 * time.Hour

type Reconciler struct {
	mu              sync.Mutex
	pending         []signal.Signal
	restartAttempts map[string]int
	// awaiting holds the correlate.Incident context for every incident
	// currently dispatched to ai/ and not yet diagnosed — namespace/name/
	// GroupKey/Signals aren't retrievable from store.Store, so this is the
	// only place OnDiagnosis can find them again. In-memory only, same
	// accepted tradeoff as restartAttempts: lost on backend restart, which
	// OnDiagnosis's orphaned-callback path exists specifically to handle
	// safely rather than pretend it can't happen.
	awaiting map[string]correlate.Incident
	// diagnosed marks incident IDs that have already had a diagnosis
	// callback processed, so NATS at-least-once redelivery or an ai/-side
	// retry can't run gate->execute->verify twice. Grows for the process
	// lifetime — acceptable for v1, same tradeoff as the two maps above.
	diagnosed map[string]bool
	// jobFailedSeen is when an incident for a JobFailed group was last created,
	// bounded and pruned by noteJobFailed; jobFailedWindow is how long it
	// suppresses the group's next JobFailed signal (0 = off). Both guarded by mu.
	jobFailedSeen   map[string]time.Time
	jobFailedWindow time.Duration

	store store.Store
	// approvals keeps posted approval requests durably (nil when the store has
	// no store.ApprovalStore, in which case actions that need approval fail
	// closed, see rejectApprovalUnavailable). approvalTTL is guarded by mu.
	approvals         store.ApprovalStore
	approvalTTL       time.Duration
	bg                sync.WaitGroup // remediations started by Decide, see Wait
	restarter         Remediator
	publisher         IncidentPublisher
	slack             *slackapproval.Client
	clientset         kubernetes.Interface
	correlationWindow time.Duration
	verifyTimeout     time.Duration

	// policy is read once per OnDiagnosis; guarded by mu because
	// SetPolicySource may be called after the reconciler is already receiving
	// callbacks.
	policy policy.Source
}

func New(s store.Store, restarter Remediator, publisher IncidentPublisher, slack *slackapproval.Client, clientset kubernetes.Interface, mode gate.Mode, correlationWindow, verifyTimeout time.Duration) *Reconciler {
	r := &Reconciler{
		store: s, restarter: restarter, publisher: publisher, slack: slack, clientset: clientset,
		policy: newStaticPolicy(mode), correlationWindow: correlationWindow, verifyTimeout: verifyTimeout,
		approvalTTL:     defaultApprovalTTL,
		restartAttempts: make(map[string]int),
		awaiting:        make(map[string]correlate.Incident),
		diagnosed:       make(map[string]bool),
		jobFailedSeen:   make(map[string]time.Time),
		jobFailedWindow: DefaultJobFailedDedupeWindow,
	}
	// A store that cannot keep approvals leaves r.approvals nil: see OnDiagnosis.
	if as, ok := s.(store.ApprovalStore); ok {
		r.approvals = as
	}
	return r
}

// SetPolicySource makes mode, per-group cap and enabled actions follow src
// from the next diagnosis on, replacing the constructor's static values. A nil
// src is ignored: callers wire this once at startup, and silently dropping a
// working policy for nothing would be worse than keeping it.
func (r *Reconciler) SetPolicySource(src policy.Source) {
	if src == nil {
		return
	}
	r.mu.Lock()
	r.policy = src
	r.mu.Unlock()
}

// policySnapshot returns the current policy as one consistent copy.
func (r *Reconciler) policySnapshot() policy.Policy {
	r.mu.Lock()
	src := r.policy
	r.mu.Unlock()
	return src.Snapshot()
}

// recordRemediationAttempt increments and returns the running
// remediation-attempt count for groupKey.
func (r *Reconciler) recordRemediationAttempt(groupKey string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restartAttempts[groupKey]++
	return r.restartAttempts[groupKey]
}

// OnSignal is the watcher's callback: append the new signal, re-correlate
// everything pending, and dispatch any newly-recognized incident to ai/ for
// diagnosis.
//
// Once dispatchIncident has accepted an incident, every pending signal for
// that object is dropped (forgetObjectSignals) so it can never be
// re-correlated and re-dispatched by a later, unrelated signal arrival. A
// genuinely new failure for the same object produces a fresh signal, which
// starts a new incident from scratch — the correct behavior.
func (r *Reconciler) OnSignal(ctx context.Context, s signal.Signal) {
	if r.dropJobFailed(ctx, s) {
		return
	}
	r.mu.Lock()
	r.pending = append(r.pending, s)
	pendingCopy := append([]signal.Signal{}, r.pending...)
	r.mu.Unlock()

	for _, incident := range correlate.Correlate(pendingCopy, r.correlationWindow) {
		if r.dispatchIncident(ctx, incident) {
			r.noteJobFailed(incident)
			r.forgetObjectSignals(incident.Namespace, incident.Kind, incident.Name)
		}
	}
}

// dispatchIncident persists incident as pending_diagnosis, remembers its
// context in r.awaiting keyed by the new incident ID, and publishes it to
// ai/ over NATS. Diagnosis, gating, execution, and verification all resume
// later from OnDiagnosis, once ai/ calls back — unlike the old synchronous
// analyzer, Go never itself decides an incident is "unrecognized" anymore.
//
// Returns true if the incident was durably persisted (has an ID and is
// tracked in r.awaiting), whether or not the subsequent NATS publish
// succeeded — a failed publish still leaves the incident with a durable ID,
// so the caller must not re-dispatch it (that would create a duplicate
// incident row); it should instead be surfaced via alertStrandedIncident.
func (r *Reconciler) dispatchIncident(ctx context.Context, incident correlate.Incident) bool {
	incidentID, err := r.store.CreatePendingIncident(ctx, incident.Namespace, incident.Kind, incident.Name, incident.FirstSeen, incident.LastSeen)
	if err != nil {
		slog.Error("CreatePendingIncident failed", "namespace", incident.Namespace, "kind", incident.Kind, "name", incident.Name, "error", err)
		return false
	}
	slog.Info("incident detected, dispatching for diagnosis", "incident_id", incidentID, "namespace", incident.Namespace, "kind", incident.Kind, "name", incident.Name)

	r.mu.Lock()
	r.awaiting[incidentID] = incident
	r.mu.Unlock()

	var publishErr error
	for attempt := 1; attempt <= DispatchPublishRetries; attempt++ {
		publishErr = r.publisher.PublishPendingIncident(ctx, incidentID, incident)
		if publishErr == nil {
			return true
		}
		slog.Warn("PublishPendingIncident attempt failed", "incident_id", incidentID, "attempt", attempt, "max_attempts", DispatchPublishRetries, "error", publishErr)
		if attempt < DispatchPublishRetries {
			time.Sleep(DispatchPublishBackoff)
		}
	}

	if publishErr == nil {
		// Only reachable if DispatchPublishRetries is misconfigured to <= 0,
		// so the loop body above never ran — guard here rather than let
		// alertStrandedIncident's publishErr.Error() call panic on nil.
		publishErr = fmt.Errorf("no publish attempts made (DispatchPublishRetries=%d)", DispatchPublishRetries)
	}
	slog.Error("PublishPendingIncident exhausted retries, dead-lettering incident", "incident_id", incidentID, "attempts", DispatchPublishRetries, "error", publishErr)
	r.alertStrandedIncident(ctx, incidentID, incident, publishErr)
	if err := r.store.CreateDeadLetterDispatch(ctx, incidentID, incident.Namespace, incident.Kind, incident.Name, publishErr.Error(), DispatchPublishRetries); err != nil {
		slog.Error("CreateDeadLetterDispatch failed", "incident_id", incidentID, "error", err)
	}
	return true
}

// alertStrandedIncident posts a Slack alert and audit entry when an
// incident was durably persisted (has an ID, is in r.awaiting) but never
// actually reached ai/ because the NATS publish failed. Without this,
// nothing else retries a failed publish — the incident would otherwise
// sit in pending_diagnosis forever with only a log line as the only trace.
func (r *Reconciler) alertStrandedIncident(ctx context.Context, incidentID string, incident correlate.Incident, publishErr error) {
	if err := r.store.WriteAudit(ctx, incidentID, "dispatch_failed", map[string]any{
		"reason": "PublishPendingIncident failed, incident stranded in pending_diagnosis", "error": publishErr.Error(),
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: "unknown", Action: "none — failed to dispatch for diagnosis, manual review required",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "dispatch_failed",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("dispatch-failure alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// OnDiagnosis resumes the pipeline for incidentID once ai/ has diagnosed it:
// restart-limit check, gate, execute, verify — the same logic the old
// synchronous analyzer used to trigger inline, now triggered by an HTTP
// callback instead (see httpserver's diagnosis route).
func (r *Reconciler) OnDiagnosis(ctx context.Context, incidentID string, diag analyze.Diagnosis) {
	// One snapshot for the whole diagnosis, so a settings change mid-way can
	// never give it one incident's mode with another's cap or permissions.
	pol := r.policySnapshot()

	r.mu.Lock()
	if r.diagnosed[incidentID] {
		r.mu.Unlock()
		slog.Info("duplicate diagnosis callback ignored", "incident_id", incidentID)
		return
	}
	incident, ok := r.awaiting[incidentID]
	if ok {
		delete(r.awaiting, incidentID)
	}
	// Marked unconditionally (not just on the ok branch) so a redelivered
	// orphaned diagnosis is just as much a no-op on retry as a redelivered
	// recognized one — both checked-and-marked atomically under the same
	// lock acquisition as the r.diagnosed[incidentID] read above.
	r.diagnosed[incidentID] = true
	r.mu.Unlock()

	if !ok {
		r.handleOrphanedDiagnosis(ctx, incidentID, diag)
		return
	}

	if err := r.store.RecordDiagnosis(ctx, incidentID, diag.FailureMode); err != nil {
		slog.Error("RecordDiagnosis failed", "incident_id", incidentID, "error", err)
	}
	slog.Info("diagnosis received", "incident_id", incidentID, "failure_mode", diag.FailureMode, "recommended_action", diag.RecommendedAction, "confidence", diag.Confidence)

	if diag.RecommendedAction == analyze.ActionNone {
		r.handleNoActionDiagnosis(ctx, incident, incidentID, &diag)
		return
	}

	// A Pod or Deployment action for a Job incident (or suspend_cronjob for
	// anything but a Job) would act on the wrong object, so it is refused before
	// the gate, before any action row and before the attempt cap.
	if !analyze.AppliesToKind(diag.RecommendedAction, incident.Kind) {
		r.rejectNotApplicable(ctx, incident, incidentID, &diag, "")
		return
	}
	// An evicted pod is decided by a rule: only cleanup_failed_pod (or none)
	// may come from it, and cleanup_failed_pod fits nothing else.
	if reason := evictedMismatch(incident, &diag); reason != "" {
		r.rejectNotApplicable(ctx, incident, incidentID, &diag, reason)
		return
	}
	// set_image_pull_secret only fits an image pull that failed on registry
	// authentication; for any other cause a pull secret changes nothing.
	if analyze.NeedsPullCauseAuth(diag.RecommendedAction) && !hasPullCauseAuth(incident) {
		r.rejectNotApplicable(ctx, incident, incidentID, &diag, notAuthPullReason)
		return
	}

	// Checked before recordRemediationAttempt on purpose: an action the
	// operator has switched off must not use up the group's attempt cap, or
	// re-enabling it later would find the cap already spent.
	if !pol.ActionEnabled(diag.RecommendedAction) {
		r.rejectDisabledAction(ctx, incident, incidentID, "", &diag, "")
		return
	}

	// Also before recordRemediationAttempt, and before the gate: a value the
	// action can never accept (scale_deployment to 0 or to 1000, say) is
	// escalated to a human, not silently logged and dropped by execute, and it
	// does not use up the cap either.
	if err := validateActionParams(&diag); err != nil {
		r.rejectInvalidParams(ctx, incident, incidentID, &diag, err)
		return
	}

	// set_image_pull_secret patches a Deployment, so a pod no Deployment manages
	// (bare, StatefulSet, DaemonSet, Job) is refused here, before the attempt
	// cap and before any action row. Only the structural answer refuses: a
	// failed API call falls through to requestApproval's lookup_failed path.
	if analyze.ActionSetImagePullSecret == diag.RecommendedAction && r.notDeploymentManaged(ctx, incident) {
		r.rejectNotApplicable(ctx, incident, incidentID, &diag, notDeploymentReason)
		return
	}

	// cleanup_failed_pod is hygiene, not a remediation attempt: it never asks a
	// human and is exempt from the per-group cap (evicted pods of one
	// ReplicaSet share a group key), so it is handled apart from here on.
	if diag.RecommendedAction == analyze.ActionCleanupFailedPod {
		r.onCleanupDiagnosis(ctx, incident, incidentID, pol, &diag)
		return
	}

	// diag.RecommendedAction is never analyze.ActionNone here — that case
	// already returned above via handleNoActionDiagnosis — so the cap
	// applies to every auto-remediation action, not just restart_pod.
	attempts := r.recordRemediationAttempt(incident.GroupKey)
	if attempts > pol.MaxAuto {
		r.suppressRemediation(ctx, incident, incidentID, &diag, attempts, pol.MaxAuto)
		return
	}

	decision := gate.Evaluate(diag.RecommendedAction, pol.Mode)
	if decision.RequiresApproval && r.approvals == nil {
		r.rejectApprovalUnavailable(ctx, incident, incidentID, &diag)
		return
	}
	actionID, err := r.store.CreateRemediationAction(ctx, incidentID, diag.RecommendedAction, decision.RequiresApproval, decision.Reason)
	if err != nil {
		slog.Error("CreateRemediationAction failed", "incident_id", incidentID, "error", err)
		return
	}
	slog.Info("gate decision", "incident_id", incidentID, "action_id", actionID, "action", diag.RecommendedAction, "requires_approval", decision.RequiresApproval, "reason", decision.Reason)

	if decision.RequiresApproval {
		r.requestApproval(ctx, incident, incidentID, actionID, &diag)
		return // execution resumes in Decide, called by the Slack interaction handler
	}

	r.executeAndVerify(ctx, incident, incidentID, actionID, "", &diag, approvedChoice{})
}

// handleOrphanedDiagnosis handles a diagnosis callback whose incident ID
// isn't in r.awaiting — almost always because backend restarted while ai/
// was still working. The Signals needed for verify.CheckPodHealthy are
// gone, so this deliberately does not attempt gate/execute — it records the
// diagnosis for the audit trail and asks a human to look, rather than
// silently dropping it or guessing at execution without the context to
// verify it worked. Same fail-closed instinct gate.go documents for its own
// unrecognized-mode branch.
func (r *Reconciler) handleOrphanedDiagnosis(ctx context.Context, incidentID string, diag analyze.Diagnosis) {
	slog.Warn("diagnosis callback for unknown/orphaned incident, escalating to Slack", "incident_id", incidentID, "failure_mode", diag.FailureMode)

	if err := r.store.RecordDiagnosis(ctx, incidentID, diag.FailureMode); err != nil {
		slog.Error("RecordDiagnosis failed", "incident_id", incidentID, "error", err)
	}
	if err := r.store.WriteAudit(ctx, incidentID, "diagnosis_orphaned", map[string]any{
		"reason":             "incident context lost, likely a backend restart while awaiting diagnosis",
		"failure_mode":       diag.FailureMode,
		"recommended_action": diag.RecommendedAction,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: diag.FailureMode,
		Action:      "none — incident context lost after a backend restart, manual review required for incident " + slackapproval.EscapeMrkdwn(incidentID),
		Outcome:     "orphaned",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("orphaned-diagnosis alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// handleNoActionDiagnosis handles a diagnosis whose recommended_action is
// "none" — ai/ concluded restarting the pod would not fix the underlying
// problem (or couldn't parse a confident answer, in which case "none" is
// its documented safe fallback — see ai/ai/investigate.py). There is no
// automated remediation for "none" today (executeAndVerify only knows how
// to restart a pod), so this records the outcome and alerts a human rather
// than silently doing nothing or, worse, restarting anyway.
//
// A quiet failure mode (analyze.IsQuietNoAction, e.g. an evicted pod) is
// audited with quiet=true and logged but not posted: "none" is the expected
// rule answer there, and a node-pressure storm would otherwise post one
// misleading Slack message per evicted pod. The failure mode is text the model
// wrote, so it only counts when the incident really carries a PodEvicted
// signal; otherwise an injected "PodEvicted" would silence the escalation.
func (r *Reconciler) handleNoActionDiagnosis(ctx context.Context, incident correlate.Incident, incidentID string, diag *analyze.Diagnosis) {
	quiet := analyze.IsQuietNoAction(diag.FailureMode) && hasEvictedSignal(incident)
	slog.Info("diagnosis recommended no action, skipping execution", "incident_id", incidentID, "failure_mode", diag.FailureMode, "quiet", quiet)

	detail := map[string]any{"failure_mode": diag.FailureMode, "confidence": diag.Confidence}
	if quiet {
		detail["quiet"] = true
	}
	// The rule's explanation: with a quiet mode nothing goes to Slack, so this
	// entry is where a human reads why.
	if diag.Summary != "" {
		detail["summary"] = diag.Summary
	}
	if err := r.store.WriteAudit(ctx, incidentID, "diagnosis_no_action", detail); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	if quiet {
		return
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: diag.FailureMode, Action: "none — ai/ could not find an automated fix; please check the incident report",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "no_action",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("no-action diagnosis alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// rejectDisabledAction handles a diagnosis whose recommended action the
// operator has switched off in Settings: nothing executes and no action row
// is created, but the audit trail and Slack say why. The caller has already
// marked the incident as diagnosed, so a redelivered callback never reaches
// here a second time. decidedBy is the approver when this is an approved
// request found disabled by Decide, "" for a fresh diagnosis. actionID is the
// action row of that approved request, which is recorded as not executed so
// the incident does not read "executing" for good; "" when there is none.
func (r *Reconciler) rejectDisabledAction(ctx context.Context, incident correlate.Incident, incidentID, actionID string, diagnosis *analyze.Diagnosis, decidedBy string) {
	action := diagnosis.RecommendedAction
	slog.Warn("recommended action is disabled in settings, not executing",
		"incident_id", incidentID, "action", action, "namespace", incident.Namespace, "name", incident.Name)

	detail := map[string]any{"action": action, "reason": "disabled_in_settings"}
	if decidedBy != "" {
		detail["decided_by"] = decidedBy
	}
	if err := r.store.WriteAudit(ctx, incidentID, "action_disabled", detail); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	r.markNotExecuted(ctx, actionID)

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: diagnosis.FailureMode, Action: "none — " + action + " is disabled in Settings, manual intervention required",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "action_disabled",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("disabled-action alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// rejectInvalidParams handles a diagnosis whose action_params the action can
// never accept, for example scale_deployment with replicas 0: scale-to-zero is
// a human decision, so it is not clamped and run but audited and escalated on
// Slack like the no-action and disabled-action cases. Nothing executes, no
// action row is created and nothing is parked for approval. The caller has
// already marked the incident as diagnosed, so a redelivered callback never
// reaches here twice.
func (r *Reconciler) rejectInvalidParams(ctx context.Context, incident correlate.Incident, incidentID string, diagnosis *analyze.Diagnosis, reason error) {
	action := diagnosis.RecommendedAction
	slog.Warn("recommended action has invalid params, not executing",
		"incident_id", incidentID, "action", action, "namespace", incident.Namespace, "name", incident.Name, "reason", reason)

	if err := r.store.WriteAudit(ctx, incidentID, "action_rejected_invalid_params", map[string]any{
		"action": action, "reason": reason.Error(), "params": diagnosis.ActionParams,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: diagnosis.FailureMode,
		// The parameter values come from the model and the reason can quote them, so
		// both are escaped for Slack mrkdwn. The audit row above keeps them raw.
		Action: "none — " + slackapproval.EscapeMrkdwn(FormatActionParams(action, diagnosis.ActionParams)) +
			" has invalid params (" + slackapproval.EscapeMrkdwn(reason.Error()) + "), nothing was run; manual intervention required",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "invalid_params",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("invalid-params alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// notAuthPullReason is the action_not_applicable reason for
// set_image_pull_secret on an incident without a pull_cause=auth signal.
const notAuthPullReason = "the image pull did not fail on registry authentication (no pull_cause=auth signal)"

// Reasons for action_not_applicable on an evicted pod (see evictedMismatch).
const (
	notEvictedReason       = "cleanup_failed_pod fits only a Pod incident that was diagnosed PodEvicted and saw a PodEvicted signal"
	evictedRuleOnlyReason  = "an evicted pod is decided by a rule: only cleanup_failed_pod or no action may be taken for it"
	cleanupNeedsAutoReason = "cleanup_needs_auto_mode"
)

// evictedMismatch is "" when the diagnosis's action fits the incident as far as
// PodEvicted goes, else the action_not_applicable reason. The diagnosis half is
// analyze.AppliesToFailureMode, the one definition (PodEvicted fits only the
// actions that NeedEvictedPod, and they fit nothing else); the incident's own
// signals are the second half: cleanup_failed_pod needs a PodEvicted signal, and
// any other action is refused when one is present, since PodEvicted is
// rule-only and ai/ never asks the model about it. Names outside the catalog are
// left to their own checks.
func evictedMismatch(incident correlate.Incident, diag *analyze.Diagnosis) string {
	action := diag.RecommendedAction
	if !analyze.ValidActions[action] || action == analyze.ActionNone {
		return ""
	}
	needsEvicted := analyze.NeedsEvictedPod(action)
	switch {
	case !analyze.AppliesToFailureMode(action, diag.FailureMode):
	case needsEvicted && !hasEvictedSignal(incident):
	case !needsEvicted && hasEvictedSignal(incident):
	default:
		return ""
	}
	if needsEvicted {
		return notEvictedReason
	}
	return evictedRuleOnlyReason
}

// hasEvictedSignal reports whether any of the incident's signals is a PodEvicted.
func hasEvictedSignal(incident correlate.Incident) bool {
	for _, s := range incident.Signals {
		if s.Type == analyze.FailureModePodEvicted {
			return true
		}
	}
	return false
}

// notDeploymentReason is the action_not_applicable reason for
// set_image_pull_secret on a pod that no Deployment manages.
const notDeploymentReason = "pod is not managed by a Deployment"

// notDeploymentManaged reports whether the incident's pod is structurally not
// owned by a Deployment (k8sresolve.ErrNotDeploymentManaged). It is false when
// there is no cluster client or the lookup failed for any other reason, so
// those cases keep their existing path.
func (r *Reconciler) notDeploymentManaged(ctx context.Context, incident correlate.Incident) bool {
	if r.clientset == nil {
		return false
	}
	_, err := k8sresolve.OwningDeployment(ctx, r.clientset, incident.Namespace, incident.Name)
	return errors.Is(err, k8sresolve.ErrNotDeploymentManaged)
}

// hasPullCauseAuth reports whether any of the incident's signals says its image
// pull failed on registry authentication.
func hasPullCauseAuth(incident correlate.Incident) bool {
	for _, s := range incident.Signals {
		if s.Labels[signal.LabelPullCause] == analyze.PullCauseAuth {
			return true
		}
	}
	return false
}

// rejectNotApplicable handles a diagnosis whose action does not fit the
// incident: its Kind (analyze.AppliesToKind, reason "") or, with reason set,
// something else about it (set_image_pull_secret without a pull_cause=auth
// signal, or on a pod no Deployment manages). Nothing executes, no action row is created, nothing is parked and
// the attempt cap is untouched, but the audit trail and Slack say why, like
// rejectInvalidParams.
func (r *Reconciler) rejectNotApplicable(ctx context.Context, incident correlate.Incident, incidentID string, diagnosis *analyze.Diagnosis, reason string) {
	action := diagnosis.RecommendedAction
	slog.Warn("recommended action does not apply to the incident, not executing",
		"incident_id", incidentID, "action", action, "kind", incident.Kind, "namespace", incident.Namespace, "name", incident.Name, "reason", reason)

	detail := map[string]any{"action": action, "incident_kind": incident.Kind}
	note := "none — " + action + " does not apply to a " + incident.Kind + " incident, nothing was run; manual intervention required"
	if reason != "" {
		detail["reason"] = reason
		switch reason {
		case notDeploymentReason:
			note = "none — " + action + " applies only to a pod managed by a Deployment, and this one is not (a bare pod, or owned by a StatefulSet, DaemonSet or Job); nothing was run; manual intervention required"
		case notEvictedReason:
			note = "none — " + action + " does not apply to this incident: it fits only a pod the kubelet evicted (PodEvicted); nothing was run; manual intervention required"
		case evictedRuleOnlyReason:
			note = "none — " + action + " does not apply to an evicted pod: only cleanup_failed_pod or no action may be taken for it; nothing was run; manual intervention required"
		default:
			note = "none — " + action + " applies only to an image pull that failed on registry authentication, and this one did not; nothing was run; manual intervention required"
		}
	}
	if err := r.store.WriteAudit(ctx, incidentID, "action_not_applicable", detail); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	r.postNote(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, FailureMode: diagnosis.FailureMode,
		Action:    note,
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "not_applicable",
	}, "not-applicable")
}

// suppressRemediation records that auto-remediation has given up on
// incident's object after limit attempts, and alerts a human via Slack — an
// object that still needs remediating after that many tries has a permanent
// problem auto-remediation can't fix, and silently continuing would just
// churn the cluster forever.
func (r *Reconciler) suppressRemediation(ctx context.Context, incident correlate.Incident, incidentID string, diagnosis *analyze.Diagnosis, attempts, limit int) {
	slog.Warn("remediation limit exceeded, suppressing further auto-remediation",
		"incident_id", incidentID, "group_key", incident.GroupKey, "namespace", incident.Namespace, "name", incident.Name,
		"attempts", attempts, "limit", limit)

	if err := r.store.WriteAudit(ctx, incidentID, "remediation_suppressed", map[string]any{
		"reason": "remediation_limit_exceeded", "group_key": incident.GroupKey, "attempts": attempts, "limit": limit,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: "",
		FailureMode: diagnosis.FailureMode, Action: "none — remediation limit reached, manual intervention required",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "suppressed",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("remediation-limit alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
}

// forgetObjectSignals removes every currently-pending signal belonging to the
// given object from r.pending, so it can't be re-correlated later.
func (r *Reconciler) forgetObjectSignals(namespace, kind, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	remaining := make([]signal.Signal, 0, len(r.pending))
	for _, s := range r.pending {
		if s.Namespace == namespace && s.Kind == kind && s.Name == name {
			continue
		}
		remaining = append(remaining, s)
	}
	r.pending = remaining
}

// approvedChoice is what the approver picked in Slack for an action that
// needs a pick (set_image_pull_secret), with the Deployment it was offered
// for. Zero for every other action and for auto mode.
type approvedChoice struct {
	SecretName string
	Deployment string
}

// describeAction is the action as Slack notes name it: its params, or for a
// picked choice the name the human picked and where it goes.
//
// The result goes into Slack mrkdwn and params come from the model, so it is
// escaped here (once); the audit rows keep the raw values.
func describeAction(diagnosis *analyze.Diagnosis, choice approvedChoice) string {
	if choice.SecretName != "" {
		return slackapproval.EscapeMrkdwn(FormatActionParams(diagnosis.RecommendedAction, map[string]any{"secret_name": choice.SecretName, "deployment": choice.Deployment}))
	}
	return slackapproval.EscapeMrkdwn(FormatActionParams(diagnosis.RecommendedAction, diagnosis.ActionParams))
}

// approvedBy is the person who approved the action on Slack, or "" when auto
// mode ran it with no approval step; it only changes the wording of the Slack
// notification afterwards. choice is what they picked, if the action needs it.
func (r *Reconciler) executeAndVerify(ctx context.Context, incident correlate.Incident, incidentID, actionID, approvedBy string, diagnosis *analyze.Diagnosis, choice approvedChoice) {
	label := describeAction(diagnosis, choice)
	target, err := r.execute(ctx, incident, diagnosis, choice)
	if err != nil {
		r.recordExecutionFailure(ctx, incident, incidentID, actionID, approvedBy, target, diagnosis, label, err)
		return
	}
	slog.Info("remediation executed", "incident_id", incidentID, "action_id", actionID, "action", diagnosis.RecommendedAction, "namespace", incident.Namespace, "name", incident.Name)
	// What follows a long wait is recorded on a context of its own: ctx may be
	// at its deadline already, and a record written on it would be lost.
	recCtx, recCancel := recordContext(ctx)
	if err := r.store.MarkExecuted(recCtx, actionID); err != nil {
		slog.Error("MarkExecuted failed", "action_id", actionID, "error", err)
	}
	recCancel()

	healthy, err := r.verify(ctx, incident, diagnosis, target)
	// verify may have used up the whole budget: record on a fresh context.
	ctx, cancelRecord := recordContext(ctx)
	defer cancelRecord()
	if err != nil {
		slog.Error("verification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
		// The action did run (executed_at stays set), but nobody knows whether
		// it helped.
		r.failRemediation(ctx, incident, incidentID, actionID, approvedBy, suspendedCronJob(incident, diagnosis, target), diagnosis, "verification_failed", "unverified",
			label+" ran, but could not be verified ("+slackapproval.EscapeMrkdwn(err.Error())+"); check the workload, manual intervention may be required", err)
		return
	}
	if !healthy && diagnosis.RecommendedAction == analyze.ActionSetImagePullSecret {
		// A pull secret that is wrong for the registry leaves the rollout
		// stuck. It is reported once and never retried: picking another
		// secret is a human's call.
		r.failRemediation(ctx, incident, incidentID, actionID, approvedBy, "", diagnosis, "verification_failed", "unresolved",
			label+" ran, but Deployment "+incident.Namespace+"/"+slackapproval.EscapeMrkdwn(target)+" did not finish rolling out: the secret may be wrong for this registry, or the cause is elsewhere. "+
				"It is not retried. To undo, remove "+slackapproval.EscapeMrkdwn(choice.SecretName)+" from spec.template.spec.imagePullSecrets: kubectl edit deployment "+slackapproval.EscapeMrkdwn(target)+" -n "+incident.Namespace,
			fmt.Errorf("deployment %s/%s did not finish rolling out after adding pull secret %s", incident.Namespace, target, choice.SecretName))
		return
	}
	outcome := "resolved"
	switch {
	case !healthy:
		outcome = "unresolved"
	case diagnosis.RecommendedAction == analyze.ActionSuspendCronJob:
		// Suspending stops new Jobs; the cause is still there.
		outcome = slackapproval.OutcomeContained
	}
	// Named only when the action changed something other than the incident's
	// own object, which only suspend_cronjob does.
	noteTarget := suspendedCronJob(incident, diagnosis, target)
	slog.Info("remediation verified", "incident_id", incidentID, "action_id", actionID, "outcome", outcome)
	if err := r.store.MarkVerified(ctx, actionID, outcome); err != nil {
		slog.Error("MarkVerified failed", "action_id", actionID, "error", err)
	}
	if err := r.store.WriteAudit(ctx, incidentID, "remediation_verified", map[string]any{"outcome": outcome}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: actionID,
		FailureMode: diagnosis.FailureMode, Action: label,
		Namespace: incident.Namespace, Name: incident.Name, Outcome: outcome, ApprovedBy: approvedBy, Target: noteTarget,
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
	} else {
		slog.Info("remediation notification posted to Slack", "incident_id", incidentID, "action_id", actionID, "slack_ts", ts)
	}
}

func (r *Reconciler) recordExecutionFailure(ctx context.Context, incident correlate.Incident, incidentID, actionID, approvedBy, target string,
	diagnosis *analyze.Diagnosis, label string, err error) {
	slog.Error("remediation execution failed", "incident_id", incidentID, "action_id", actionID, "action", diagnosis.RecommendedAction, "namespace", incident.Namespace, "name", incident.Name, "error", err)
	detail := slackapproval.EscapeMrkdwn(err.Error())
	if errors.Is(err, mcpexecute.ErrOutcomeUnconfirmed) {
		r.failRemediation(ctx, incident, incidentID, actionID, approvedBy, suspendedCronJob(incident, diagnosis, target), diagnosis, "remediation_failed", "unverified",
			label+" may have run, but SAGE could not confirm the result ("+detail+"); check the workload before retrying", err)
		return
	}
	r.failRemediation(ctx, incident, incidentID, actionID, approvedBy, "", diagnosis, "remediation_failed", "not_executed",
		label+" was NOT run: "+detail+"; manual intervention is required", err)
}

// recordContext is a fresh context for writing the end of a remediation: it
// keeps ctx's values but not its cancellation or deadline, and has a bounded
// budget of its own (panicRecordTimeout).
func recordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), panicRecordTimeout)
}

// markNotExecuted records an action row as refused ("not_executed"), which
// takes its incident out of "executing" and "awaiting approval". A blank
// actionID (no row exists) is a no-op.
func (r *Reconciler) markNotExecuted(ctx context.Context, actionID string) {
	if actionID == "" {
		return
	}
	if err := r.store.MarkFailed(ctx, actionID, "not_executed"); err != nil {
		slog.Error("MarkFailed failed", "action_id", actionID, "error", err)
	}
}

// failRemediation records an action that was refused by the executor
// ("not_executed") or ran but could not be verified ("unverified"): an audit
// event, an outcome on the action row (which takes the incident out of
// "executing", see store.DeriveState) and a Slack note, like the other
// escalations above. slackAction is the human-readable sentence for the note.
// target is the CronJob a suspend_cronjob may have suspended ("" when nothing
// may have changed it), so the note can say how to unsuspend it.
func (r *Reconciler) failRemediation(ctx context.Context, incident correlate.Incident, incidentID, actionID, approvedBy, target string,
	diagnosis *analyze.Diagnosis, auditEvent, outcome, slackAction string, cause error) {
	// The run's context is often the one that just expired (a hung executor, a
	// long verify), and a failure recorded on it would be lost.
	ctx, cancel := recordContext(ctx)
	defer cancel()
	if err := r.store.WriteAudit(ctx, incidentID, auditEvent, map[string]any{
		"action": diagnosis.RecommendedAction, "error": cause.Error(), "approved_by": approvedBy,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	if err := r.store.MarkFailed(ctx, actionID, outcome); err != nil {
		slog.Error("MarkFailed failed", "action_id", actionID, "outcome", outcome, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: actionID,
		FailureMode: diagnosis.FailureMode, Action: slackAction,
		Namespace: incident.Namespace, Name: incident.Name, Outcome: outcome, ApprovedBy: approvedBy, Target: target,
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
	} else {
		slog.Info("remediation-failure alert posted to Slack", "incident_id", incidentID, "action_id", actionID, "outcome", outcome, "slack_ts", ts)
	}
}

// execute dispatches to the right Remediator method for diagnosis's
// action, extracting parameters from diagnosis.ActionParams with safe type
// assertions. ai/ already validates these before sending them (see
// ai/ai/investigate.py), but a malformed/missing param here is treated the
// same as a failed Kubernetes call: logged and aborted, never a partial or
// guessed execution. Returns the object verify reads back: the Deployment's
// name, the CronJob's name for suspend_cronjob, "" for restart_pod (which
// verifies by pod label). An action that does not fit the incident's Kind is
// refused here too, though OnDiagnosis already refused it before the gate.
func (r *Reconciler) execute(ctx context.Context, incident correlate.Incident, diagnosis *analyze.Diagnosis, choice approvedChoice) (string, error) {
	if analyze.ValidActions[diagnosis.RecommendedAction] && !analyze.AppliesToKind(diagnosis.RecommendedAction, incident.Kind) {
		return "", fmt.Errorf("%s does not apply to a %s incident", diagnosis.RecommendedAction, incident.Kind)
	}
	if analyze.NeedsPullCauseAuth(diagnosis.RecommendedAction) && !hasPullCauseAuth(incident) {
		return "", fmt.Errorf("%s does not apply: %s", diagnosis.RecommendedAction, notAuthPullReason)
	}
	if reason := evictedMismatch(incident, diagnosis); reason != "" {
		return "", fmt.Errorf("%s does not apply: %s", diagnosis.RecommendedAction, reason)
	}
	switch diagnosis.RecommendedAction {
	case analyze.ActionRestartPod:
		return "", r.restarter.RestartPod(ctx, incident.Namespace, incident.Name)
	case analyze.ActionScaleDeployment:
		replicas, err := scaleReplicasParam(diagnosis.ActionParams)
		if err != nil {
			return "", fmt.Errorf("scale_deployment: %w", err)
		}
		return r.restarter.ScaleDeployment(ctx, incident.Namespace, incident.Name, replicas)
	case analyze.ActionPatchResources:
		memoryLimit, _ := diagnosis.ActionParams["memory_limit"].(string)
		cpuLimit, _ := diagnosis.ActionParams["cpu_limit"].(string)
		if memoryLimit == "" && cpuLimit == "" {
			return "", fmt.Errorf("patch_resources: action_params missing both memory_limit and cpu_limit")
		}
		return r.restarter.PatchResources(ctx, incident.Namespace, incident.Name, memoryLimit, cpuLimit)
	case analyze.ActionRollbackDeployment:
		return r.restarter.RollbackDeployment(ctx, incident.Namespace, incident.Name)
	case analyze.ActionRolloutRestart:
		return r.restarter.RolloutRestart(ctx, incident.Namespace, incident.Name)
	case analyze.ActionLoosenProbes:
		probe, changes, err := loosenProbesParams(diagnosis.ActionParams)
		if err != nil {
			return "", fmt.Errorf("loosen_probes: %w", err)
		}
		return r.restarter.LoosenProbes(ctx, incident.Namespace, incident.Name, probe, changes)
	case analyze.ActionSuspendCronJob:
		if len(diagnosis.ActionParams) != 0 {
			return "", fmt.Errorf("suspend_cronjob: takes no action_params")
		}
		// The target comes from the incident (the failed Job), never the model.
		return r.restarter.SuspendCronJob(ctx, incident.Namespace, incident.Name)
	case analyze.ActionSetImagePullSecret:
		if len(diagnosis.ActionParams) != 0 {
			return "", fmt.Errorf("set_image_pull_secret: takes no action_params")
		}
		// The name comes from the approver's pick, the Deployment from the
		// incident; the executor re-checks the name against the candidates.
		if choice.SecretName == "" || choice.Deployment == "" {
			return "", fmt.Errorf("set_image_pull_secret: no pull secret was picked in Slack")
		}
		return choice.Deployment, r.restarter.SetImagePullSecret(ctx, incident.Namespace, choice.Deployment, choice.SecretName)
	case analyze.ActionCleanupFailedPod:
		if len(diagnosis.ActionParams) != 0 {
			return "", fmt.Errorf("cleanup_failed_pod: takes no action_params")
		}
		// The pod is the incident's own, never one the model names.
		return "", r.restarter.CleanupFailedPod(ctx, incident.Namespace, incident.Name)
	default:
		return "", fmt.Errorf("unrecognized recommended_action %q", diagnosis.RecommendedAction)
	}
}

// validateActionParams checks the params of a diagnosis the pipeline is about
// to gate, for the actions whose params can be refused outright. nil means
// nothing is known to be wrong; execute still extracts and checks its own.
func validateActionParams(diagnosis *analyze.Diagnosis) error {
	switch diagnosis.RecommendedAction {
	case analyze.ActionScaleDeployment:
		_, err := scaleReplicasParam(diagnosis.ActionParams)
		return err
	case analyze.ActionSuspendCronJob:
		// The CronJob is derived from the incident; the model names nothing.
		if len(diagnosis.ActionParams) != 0 {
			return fmt.Errorf("suspend_cronjob takes no action_params")
		}
	case analyze.ActionSetImagePullSecret:
		// The secret is picked by a human in Slack; the model names nothing.
		if len(diagnosis.ActionParams) != 0 {
			return fmt.Errorf("set_image_pull_secret takes no action_params (a human picks the secret in Slack)")
		}
	case analyze.ActionCleanupFailedPod:
		// The pod is the incident's own; the model names nothing.
		if len(diagnosis.ActionParams) != 0 {
			return fmt.Errorf("cleanup_failed_pod takes no action_params")
		}
	}
	return nil
}

// scaleReplicasParam extracts and range-checks scale_deployment's replicas: a
// whole number from analyze.ScaleMinReplicas to analyze.ScaleMaxReplicas. 0 is
// out on purpose, since scale-to-zero is a human decision (the scale_to_zero
// safety floor). The executor checks the one-step bounds (up and down) against the live count.
func scaleReplicasParam(params map[string]any) (int32, error) {
	if f, isFloat := params["replicas"].(float64); isFloat && f != math.Trunc(f) {
		return 0, fmt.Errorf("replicas %v is not a whole number", f)
	}
	n, err := intParam(params, "replicas")
	if err != nil {
		return 0, err
	}
	if n < analyze.ScaleMinReplicas || n > analyze.ScaleMaxReplicas {
		return 0, fmt.Errorf("replicas %d is outside %d..%d (scaling to zero needs a human)", n, analyze.ScaleMinReplicas, analyze.ScaleMaxReplicas)
	}
	return int32(n), nil
}

// intParam extracts an int out of a JSON-decoded action_params map.
// encoding/json always decodes a bare JSON number into float64 when the
// target is map[string]any (which is exactly how httpserver/diagnosis.go
// decodes the request body) — int/int32/int64 cases are defense-in-depth
// for any other caller that builds the map directly (e.g. tests).
func intParam(params map[string]any, key string) (int, error) {
	switch v := params[key].(type) {
	case float64:
		return int(v), nil
	case int:
		return v, nil
	case int32:
		return int(v), nil
	case int64:
		return int(v), nil
	default:
		return 0, fmt.Errorf("action_params[%q] missing or not a number (got %T)", key, params[key])
	}
}

// loosenProbesParams extracts loosen_probes' action_params: the probe name and
// every timing field that is present. A present field that is not a whole
// number (or does not fit an int32) is an error, so a bad value rejects the
// whole action instead of being dropped or truncated; the executor checks the
// ranges.
func loosenProbesParams(params map[string]any) (string, map[string]int32, error) {
	probe, ok := params["probe"].(string)
	if !ok || probe == "" {
		return "", nil, fmt.Errorf("action_params[\"probe\"] missing or not a string (got %T)", params["probe"])
	}
	changes := map[string]int32{}
	for _, key := range []string{"timeout_seconds", "failure_threshold", "initial_delay_seconds", "period_seconds"} {
		raw, present := params[key]
		if !present {
			continue
		}
		if f, isFloat := raw.(float64); isFloat && (f != math.Trunc(f) || f < math.MinInt32 || f > math.MaxInt32) {
			return "", nil, fmt.Errorf("action_params[%q] = %v is not a whole number in range", key, f)
		}
		n, err := intParam(params, key)
		if err != nil {
			return "", nil, err
		}
		if n < math.MinInt32 || n > math.MaxInt32 {
			return "", nil, fmt.Errorf("action_params[%q] = %d is out of range", key, n)
		}
		changes[key] = int32(n)
	}
	if len(changes) == 0 {
		return "", nil, fmt.Errorf("action_params has none of timeout_seconds, failure_threshold, initial_delay_seconds, period_seconds")
	}
	return probe, changes, nil
}

// suspendedCronJob is the CronJob a suspend_cronjob that was sent may have
// suspended: the name the executor returned, else the incident's cronjob_name
// signal label. "" for any other action or when neither is known.
func suspendedCronJob(incident correlate.Incident, diagnosis *analyze.Diagnosis, fromExecutor string) string {
	if diagnosis.RecommendedAction != analyze.ActionSuspendCronJob {
		return ""
	}
	if fromExecutor != "" {
		return fromExecutor
	}
	return cronJobLabel(incident)
}

// cronJobLabel is the incident's cronjob_name signal label (k8swatch sets it
// on a JobFailed signal when the Job has a CronJob owner), or "".
func cronJobLabel(incident correlate.Incident) string {
	for _, s := range incident.Signals {
		if name := s.Labels[signal.LabelCronJobName]; name != "" {
			return name
		}
	}
	return ""
}

// FormatActionParams renders diagnosis.ActionParams as a short, human-
// readable suffix for Slack messages — e.g. "scale_deployment
// (replicas=3)" or "patch_resources (memory_limit=512Mi)" — so a human
// approving or reading about a parameterized action can see what it
// actually does, not just its name. Returns action unchanged when there
// are no params (e.g. restart_pod, none, rollback_deployment, rollout_restart).
func FormatActionParams(action string, params map[string]any) string {
	if len(params) == 0 {
		return action
	}
	parts := make([]string, 0, len(params))
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, params[k]))
	}
	return fmt.Sprintf("%s (%s)", action, strings.Join(parts, ", "))
}

// verify checks the outcome, not the command: restart_pod by a ready pod with
// the incident's labels, every Deployment-targeting action (rollout_restart
// included) by the Deployment's rollout finishing, and suspend_cronjob (never
// by pods) by reading spec.suspend back from the CronJob. target is what
// execute returned.
func (r *Reconciler) verify(ctx context.Context, incident correlate.Incident, diagnosis *analyze.Diagnosis, target string) (bool, error) {
	switch diagnosis.RecommendedAction {
	case analyze.ActionRestartPod:
		return verify.CheckPodHealthy(ctx, r.clientset, incident.Namespace, incident.Signals[0].Labels, r.verifyTimeout, time.Second)
	case analyze.ActionSuspendCronJob:
		return verify.CheckCronJobSuspended(ctx, r.clientset, incident.Namespace, target)
	}
	return verify.CheckDeploymentRolledOut(ctx, r.clientset, incident.Namespace, target, r.verifyTimeout, time.Second)
}
