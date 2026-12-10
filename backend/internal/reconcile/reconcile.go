// backend/internal/reconcile/reconcile.go
package reconcile

import (
	"context"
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

// ApprovalContextTTL is how long a posted approval request stays resumable.
// An exported var, not a const, so tests can shrink it.
var ApprovalContextTTL = 24 * time.Hour

// pendingApproval is what ResumeAfterDecision needs to run an action once a
// human approves it: neither the incident's signals nor the diagnosis can be
// read back from store.Store.
type pendingApproval struct {
	incident   correlate.Incident
	incidentID string
	diagnosis  analyze.Diagnosis
	createdAt  time.Time
}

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
	// approvals holds every posted approval request that is waiting for a
	// human, keyed by action ID. In memory only, so, like awaiting, it is LOST
	// ON BACKEND RESTART: an approval that arrives afterwards finds nothing
	// here and ResumeAfterDecision says so rather than guessing (see
	// approvalContextLost). Entries older than ApprovalContextTTL are dropped
	// whenever the map is touched, which bounds it.
	approvals map[string]pendingApproval

	store             store.Store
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
	return &Reconciler{
		store: s, restarter: restarter, publisher: publisher, slack: slack, clientset: clientset,
		policy: newStaticPolicy(mode), correlationWindow: correlationWindow, verifyTimeout: verifyTimeout,
		restartAttempts: make(map[string]int),
		awaiting:        make(map[string]correlate.Incident),
		diagnosed:       make(map[string]bool),
		approvals:       make(map[string]pendingApproval),
	}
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
	r.mu.Lock()
	r.pending = append(r.pending, s)
	pendingCopy := append([]signal.Signal{}, r.pending...)
	r.mu.Unlock()

	for _, incident := range correlate.Correlate(pendingCopy, r.correlationWindow) {
		if r.dispatchIncident(ctx, incident) {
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

	// Checked before recordRemediationAttempt on purpose: an action the
	// operator has switched off must not use up the group's attempt cap, or
	// re-enabling it later would find the cap already spent.
	if !pol.ActionEnabled(diag.RecommendedAction) {
		r.rejectDisabledAction(ctx, incident, incidentID, &diag, "")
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

	// diag.RecommendedAction is never analyze.ActionNone here — that case
	// already returned above via handleNoActionDiagnosis — so the cap
	// applies to every auto-remediation action, not just restart_pod.
	attempts := r.recordRemediationAttempt(incident.GroupKey)
	if attempts > pol.MaxAuto {
		r.suppressRemediation(ctx, incident, incidentID, &diag, attempts, pol.MaxAuto)
		return
	}

	decision := gate.Evaluate(diag.RecommendedAction, pol.Mode)
	actionID, err := r.store.CreateRemediationAction(ctx, incidentID, diag.RecommendedAction, decision.RequiresApproval, decision.Reason)
	if err != nil {
		slog.Error("CreateRemediationAction failed", "incident_id", incidentID, "error", err)
		return
	}
	slog.Info("gate decision", "incident_id", incidentID, "action_id", actionID, "action", diag.RecommendedAction, "requires_approval", decision.RequiresApproval, "reason", decision.Reason)

	if decision.RequiresApproval {
		ts, err := r.slack.PostApproval(ctx, slackapproval.ApprovalRequest{
			IncidentID: incidentID, ActionID: actionID,
			FailureMode: diag.FailureMode, Action: FormatActionParams(diag.RecommendedAction, diag.ActionParams),
			Namespace: incident.Namespace, Name: incident.Name,
		})
		if err != nil {
			slog.Error("PostApproval failed", "incident_id", incidentID, "action_id", actionID, "error", err)
		} else {
			slog.Info("approval request posted to Slack", "incident_id", incidentID, "action_id", actionID, "slack_ts", ts)
			r.parkApproval(actionID, pendingApproval{incident: incident, incidentID: incidentID, diagnosis: diag})
		}
		return // execution resumes in ResumeAfterDecision, called by the Slack interaction handler
	}

	r.executeAndVerify(ctx, incident, incidentID, actionID, "", &diag)
}

// parkApproval remembers p under actionID until a human decides, and drops
// every entry older than ApprovalContextTTL.
func (r *Reconciler) parkApproval(actionID string, p pendingApproval) {
	now := time.Now()
	p.createdAt = now
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneApprovalsLocked(now)
	r.approvals[actionID] = p
}

// takeApproval removes and returns the entry for actionID. Load and delete are
// one step under the lock, so of any number of concurrent or repeated
// decisions for the same action exactly one gets the entry.
func (r *Reconciler) takeApproval(actionID string) (pendingApproval, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneApprovalsLocked(time.Now())
	p, ok := r.approvals[actionID]
	delete(r.approvals, actionID)
	return p, ok
}

func (r *Reconciler) pruneApprovalsLocked(now time.Time) {
	for id, p := range r.approvals {
		if now.Sub(p.createdAt) > ApprovalContextTTL {
			delete(r.approvals, id)
		}
	}
}

// PendingApprovals reports how many approval requests are waiting for a human.
func (r *Reconciler) PendingApprovals() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.approvals)
}

// ResumeAfterDecision continues a remediation that was waiting for a human, once
// the Slack interaction handler has recorded decision ("approved" or "denied")
// by decidedBy for actionID. It is safe to call more than once for the same
// action (double click, Slack retry): only the first call finds the parked
// request, so the action runs at most once.
//
// The auto cap is not counted again: OnDiagnosis counted this attempt when the
// request was created.
func (r *Reconciler) ResumeAfterDecision(ctx context.Context, actionID, decidedBy, decision string) {
	p, ok := r.takeApproval(actionID)

	// Anything but an explicit approval is a denial: fail closed.
	if decision != "approved" {
		slog.Info("approval denied, not executing", "incident_id", p.incidentID, "action_id", actionID, "decided_by", decidedBy)
		if err := r.store.WriteAudit(ctx, p.incidentID, "approval_denied", map[string]any{
			"action_id": actionID, "action": p.diagnosis.RecommendedAction, "decided_by": decidedBy,
		}); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.incidentID, "error", err)
		}
		return
	}
	if !ok {
		r.approvalContextLost(ctx, actionID, decidedBy)
		return
	}

	// The admin may have switched the action off since the request was posted.
	// One snapshot decides; the safety floor is checked too, though nothing
	// should have been parked for it.
	action := p.diagnosis.RecommendedAction
	if gate.IsInSafetyFloor(action) || !r.policySnapshot().ActionEnabled(action) {
		r.rejectDisabledAction(ctx, p.incident, p.incidentID, &p.diagnosis, decidedBy)
		return
	}

	slog.Info("approval received, executing", "incident_id", p.incidentID, "action_id", actionID, "action", action, "decided_by", decidedBy)
	r.executeAndVerify(ctx, p.incident, p.incidentID, actionID, decidedBy, &p.diagnosis)
}

// approvalContextLost handles an approval for an action SAGE is no longer
// holding: the backend restarted, the request expired, or an earlier decision
// already handled it. It cannot tell which incident this was, so it runs
// nothing and tells a human; guessing at an execution without the incident's
// signals would mean acting without being able to verify the result.
func (r *Reconciler) approvalContextLost(ctx context.Context, actionID, decidedBy string) {
	slog.Warn("approval for an action with no pending context, not executing", "action_id", actionID, "decided_by", decidedBy)

	// The incident is unknown, so the audit row has no incident (stored as NULL).
	if err := r.store.WriteAudit(ctx, "", "approval_context_lost", map[string]any{
		"action_id": actionID, "decided_by": decidedBy,
		"reason": "no pending approval for this action: backend restarted, request expired or already handled",
	}); err != nil {
		slog.Error("WriteAudit failed", "action_id", actionID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		ActionID: actionID,
		Action: "none — an approval for action " + actionID + " arrived, but SAGE no longer has the incident context " +
			"(the backend restarted, the request expired, or it was already handled), so nothing was run; " +
			"if the incident is still open it must be re-triggered",
		Outcome: "approval_context_lost",
	})
	if err != nil {
		slog.Error("PostNotification failed", "action_id", actionID, "error", err)
	} else {
		slog.Info("approval-context-lost alert posted to Slack", "action_id", actionID, "slack_ts", ts)
	}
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
		Action:      "none — incident context lost after a backend restart, manual review required for incident " + incidentID,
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
func (r *Reconciler) handleNoActionDiagnosis(ctx context.Context, incident correlate.Incident, incidentID string, diag *analyze.Diagnosis) {
	slog.Info("diagnosis recommended no action, skipping execution", "incident_id", incidentID, "failure_mode", diag.FailureMode)

	if err := r.store.WriteAudit(ctx, incidentID, "diagnosis_no_action", map[string]any{
		"failure_mode": diag.FailureMode, "confidence": diag.Confidence,
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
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
// request found disabled by ResumeAfterDecision, "" for a fresh diagnosis.
func (r *Reconciler) rejectDisabledAction(ctx context.Context, incident correlate.Incident, incidentID string, diagnosis *analyze.Diagnosis, decidedBy string) {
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
		Action:      "none — " + FormatActionParams(action, diagnosis.ActionParams) + " has invalid params (" + reason.Error() + "), nothing was run; manual intervention required",
		Namespace:   incident.Namespace, Name: incident.Name, Outcome: "invalid_params",
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "error", err)
	} else {
		slog.Info("invalid-params alert posted to Slack", "incident_id", incidentID, "slack_ts", ts)
	}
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

// approvedBy is the person who approved the action on Slack, or "" when auto
// mode ran it with no approval step; it only changes the wording of the Slack
// notification afterwards.
func (r *Reconciler) executeAndVerify(ctx context.Context, incident correlate.Incident, incidentID, actionID, approvedBy string, diagnosis *analyze.Diagnosis) {
	deploymentName, err := r.execute(ctx, incident, diagnosis)
	if err != nil {
		slog.Error("remediation execution failed", "incident_id", incidentID, "action_id", actionID, "action", diagnosis.RecommendedAction, "namespace", incident.Namespace, "name", incident.Name, "error", err)
		return
	}
	slog.Info("remediation executed", "incident_id", incidentID, "action_id", actionID, "action", diagnosis.RecommendedAction, "namespace", incident.Namespace, "name", incident.Name)
	if err := r.store.MarkExecuted(ctx, actionID); err != nil {
		slog.Error("MarkExecuted failed", "action_id", actionID, "error", err)
	}

	healthy, err := r.verify(ctx, incident, diagnosis, deploymentName)
	if err != nil {
		slog.Error("verification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
		return
	}
	outcome := "resolved"
	if !healthy {
		outcome = "unresolved"
	}
	slog.Info("remediation verified", "incident_id", incidentID, "action_id", actionID, "outcome", outcome)
	if err := r.store.MarkVerified(ctx, actionID, outcome); err != nil {
		slog.Error("MarkVerified failed", "action_id", actionID, "error", err)
	}
	if err := r.store.WriteAudit(ctx, incidentID, "remediation_verified", map[string]any{"outcome": outcome}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}

	ts, err := r.slack.PostNotification(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, ActionID: actionID,
		FailureMode: diagnosis.FailureMode, Action: FormatActionParams(diagnosis.RecommendedAction, diagnosis.ActionParams),
		Namespace: incident.Namespace, Name: incident.Name, Outcome: outcome, ApprovedBy: approvedBy,
	})
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", incidentID, "action_id", actionID, "error", err)
	} else {
		slog.Info("remediation notification posted to Slack", "incident_id", incidentID, "action_id", actionID, "slack_ts", ts)
	}
}

// execute dispatches to the right Remediator method for diagnosis's
// action, extracting parameters from diagnosis.ActionParams with safe type
// assertions. ai/ already validates these before sending them (see
// ai/ai/investigate.py), but a malformed/missing param here is treated the
// same as a failed Kubernetes call: logged and aborted, never a partial or
// guessed execution. Returns "" for restart_pod (which verifies by pod
// label, not by Deployment name).
func (r *Reconciler) execute(ctx context.Context, incident correlate.Incident, diagnosis *analyze.Diagnosis) (string, error) {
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
	default:
		return "", fmt.Errorf("unrecognized recommended_action %q", diagnosis.RecommendedAction)
	}
}

// validateActionParams checks the params of a diagnosis the pipeline is about
// to gate, for the actions whose params can be refused outright. nil means
// nothing is known to be wrong; execute still extracts and checks its own.
func validateActionParams(diagnosis *analyze.Diagnosis) error {
	if diagnosis.RecommendedAction == analyze.ActionScaleDeployment {
		_, err := scaleReplicasParam(diagnosis.ActionParams)
		return err
	}
	return nil
}

// scaleReplicasParam extracts and range-checks scale_deployment's replicas: a
// whole number from analyze.ScaleMinReplicas to analyze.ScaleMaxReplicas. 0 is
// out on purpose, since scale-to-zero is a human decision (the scale_to_zero
// safety floor). The executor checks the scale-up bound against the live count.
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
// included) by the Deployment's rollout finishing.
func (r *Reconciler) verify(ctx context.Context, incident correlate.Incident, diagnosis *analyze.Diagnosis, deploymentName string) (bool, error) {
	if diagnosis.RecommendedAction == analyze.ActionRestartPod {
		return verify.CheckPodHealthy(ctx, r.clientset, incident.Namespace, incident.Signals[0].Labels, r.verifyTimeout, time.Second)
	}
	return verify.CheckDeploymentRolledOut(ctx, r.clientset, incident.Namespace, deploymentName, r.verifyTimeout, time.Second)
}
