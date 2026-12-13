// backend/internal/reconcile/approvals.go
package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/correlate"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/k8sresolve"
	"sre-platform/backend/internal/pullsecrets"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

// ApprovalJanitorInterval is how often RunApprovalJanitor sweeps. An exported
// var, not a const, so a test can shorten it.
var ApprovalJanitorInterval = 10 * time.Minute

// ApprovalExecuteTimeout bounds one approved remediation, execute and verify.
// An exported var, not a const, so a test can shorten it.
var ApprovalExecuteTimeout = 2 * time.Minute

const (
	// panicRecordTimeout bounds recording the end of a remediation (audit,
	// outcome, Slack note) on a context of its own: the run's own context may
	// already be gone, and a record written on a dead context is lost.
	panicRecordTimeout = 30 * time.Second
	// approvalCountTimeout bounds the read behind PendingApprovals.
	approvalCountTimeout = 5 * time.Second
	// What an approval's stored context keeps of the incident: enough to run and
	// verify the action after a restart, bounded so one noisy incident cannot
	// hit the store's size limit.
	maxContextSignals = 20
	maxSignalRawBytes = 2 << 10
)

// approvalContext is what is parked with an approval and read back by Decide:
// the incident (its signals give verify the pod labels) and the diagnosis (the
// action and its params). Neither can be read back from store.Store otherwise.
//
// For an action the approver must pick something for (set_image_pull_secret),
// Choices are the names the message offered, so a click can only pick one of
// them, and Deployment is the one they were computed for. NeedsChoice is set
// even when there was nothing to offer.
type approvalContext struct {
	Incident    correlate.Incident `json:"incident"`
	Diagnosis   analyze.Diagnosis  `json:"diagnosis"`
	NeedsChoice bool               `json:"needs_choice,omitempty"`
	Choices     []string           `json:"choices,omitempty"`
	Deployment  string             `json:"deployment,omitempty"`
}

// chosenSecretKey is the chosen_params key of set_image_pull_secret's pick.
const chosenSecretKey = "secret_name"

// SetApprovalTTL sets how long a posted approval request can be decided
// (default 24h). A non-positive ttl is ignored, so a zero value can never make
// every approval expire on arrival. Call it at startup.
func (r *Reconciler) SetApprovalTTL(ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	r.mu.Lock()
	r.approvalTTL = ttl
	r.mu.Unlock()
}

// Wait blocks until the remediations and notifications started by Decide finish.
func (r *Reconciler) Wait() { r.bg.Wait() }

// buildApprovalContext renders the context to park. Every Signal.Raw is cut to
// maxSignalRawBytes (on a rune boundary), at most maxContextSignals signals are
// kept (the oldest, so Signals[0] is still the one verify reads), and U+0000 is
// removed from every string and object key: Go writes a NUL as \u0000, which
// Postgres JSONB refuses, so one NUL in a log line would stop the approval from
// being stored.
func buildApprovalContext(incident correlate.Incident, diag analyze.Diagnosis, choice choiceOffer) ([]byte, error) {
	signals := incident.Signals
	if len(signals) > maxContextSignals {
		signals = signals[:maxContextSignals]
	}
	trimmed := make([]signal.Signal, 0, len(signals))
	for _, s := range signals {
		s.Raw = truncateUTF8(s.Raw, maxSignalRawBytes)
		trimmed = append(trimmed, s)
	}
	incident.Signals = trimmed
	raw, err := json.Marshal(approvalContext{
		Incident: incident, Diagnosis: diag,
		NeedsChoice: choice.needed, Choices: choice.names, Deployment: choice.deployment,
	})
	if err != nil {
		return nil, err
	}
	return stripNUL(raw)
}

// truncateUTF8 cuts s to at most max bytes without splitting a character.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// stripNUL re-encodes a JSON document with U+0000 removed from every string
// and key. Numbers go through json.Number so none is rewritten.
func stripNUL(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(withoutNUL(v))
}

func withoutNUL(v any) any {
	switch t := v.(type) {
	case string:
		return strings.ReplaceAll(t, "\x00", "")
	case []any:
		for i := range t {
			t[i] = withoutNUL(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[strings.ReplaceAll(k, "\x00", "")] = withoutNUL(e)
		}
		return out
	}
	return v
}

// requestApproval stores an approval request and asks a human on Slack. The
// order matters: the row is parked FIRST so a fast click cannot beat it, and
// the message is posted only once the row exists. If the row cannot be stored
// nothing is posted or run; if the post fails the row is abandoned so it cannot
// be decided later by a message nobody saw.
func (r *Reconciler) requestApproval(ctx context.Context, incident correlate.Incident, incidentID, actionID string, diag *analyze.Diagnosis) {
	r.mu.Lock()
	ttl := r.approvalTTL
	r.mu.Unlock()

	offer := r.pullSecretOffer(ctx, incident, diag.RecommendedAction)
	contextJSON, err := buildApprovalContext(incident, *diag, offer)
	if err == nil {
		err = r.approvals.ParkApproval(ctx, actionID, incidentID, contextJSON, time.Now().Add(ttl))
	}
	if err != nil {
		slog.Error("parking the approval failed, not asking for it and not executing", "incident_id", incidentID, "action_id", actionID, "error", err)
		if aerr := r.store.WriteAudit(ctx, incidentID, "approval_park_failed", map[string]any{
			"action": diag.RecommendedAction, "action_id": actionID, "error": err.Error(),
		}); aerr != nil {
			slog.Error("WriteAudit failed", "incident_id", incidentID, "error", aerr)
		}
		// Nothing was asked and nothing can be: the action is not left
		// "awaiting approval" for good.
		r.markNotExecuted(ctx, actionID)
		return
	}

	// Model params reach Slack, so they are escaped; the audit keeps them raw.
	proposed := slackapproval.EscapeMrkdwn(FormatActionParams(diag.RecommendedAction, diag.ActionParams))
	if cj := cronJobLabel(incident); cj != "" && diag.RecommendedAction == analyze.ActionSuspendCronJob {
		// The incident names the failed Job; the approver must see which
		// CronJob would stop starting new Jobs.
		proposed += " — pauses CronJob " + incident.Namespace + "/" + cj + " (no new Jobs until a human unsuspends it; contained, not fixed)"
	}
	req := slackapproval.ApprovalRequest{
		IncidentID: incidentID, ActionID: actionID,
		FailureMode: diag.FailureMode, Action: proposed,
		Namespace: incident.Namespace, Name: incident.Name,
	}
	if offer.needed {
		req.Choices, req.ChoicePrompt, req.NoChoice = offer.names, offer.prompt(incident.Namespace), len(offer.names) == 0
	}
	ts, err := r.slack.PostApproval(ctx, req)
	if offer.needed && len(offer.names) == 0 {
		// Nothing to pick, so nothing can be approved: the row is not left
		// pending for its whole TTL, and the action is recorded as not run so
		// the incident does not read "awaiting approval".
		r.abandonUnanswerable(ctx, incident, incidentID, actionID, diag, offer)
		if err != nil {
			slog.Error("PostApproval failed for an approval with nothing to pick", "incident_id", incidentID, "action_id", actionID, "error", err)
		}
		return
	}
	if err != nil {
		slog.Error("PostApproval failed, abandoning the stored approval", "incident_id", incidentID, "action_id", actionID, "error", err)
		if aerr := r.approvals.AbandonApproval(ctx, actionID); aerr != nil {
			slog.Error("AbandonApproval failed", "action_id", actionID, "error", aerr)
		}
		if aerr := r.store.WriteAudit(ctx, incidentID, "approval_post_failed", map[string]any{
			"action": diag.RecommendedAction, "action_id": actionID, "error": err.Error(),
		}); aerr != nil {
			slog.Error("WriteAudit failed", "incident_id", incidentID, "error", aerr)
		}
		return
	}
	slog.Info("approval request posted to Slack", "incident_id", incidentID, "action_id", actionID, "slack_ts", ts)
}

// choiceOffer is what an approval offers to pick from. needed is false for
// every action but set_image_pull_secret; names may then be empty, with
// lookupErr saying why when the lookup failed.
type choiceOffer struct {
	needed     bool
	names      []string
	deployment string
	lookupErr  error
}

// prompt is the sentence the approval message carries about the pick.
func (o choiceOffer) prompt(namespace string) string {
	// The text is Slack mrkdwn, where & < > are control syntax: everything
	// dynamic is escaped, and the how-to uses UPPERCASE placeholders, not <...>.
	ns := slackapproval.EscapeMrkdwn(namespace)
	switch {
	case o.lookupErr != nil:
		return "SAGE could not list the image pull secrets in namespace " + ns + " (" + slackapproval.EscapeMrkdwn(o.lookupErr.Error()) + "), so there is nothing to pick. " +
			"SAGE will not create or read Secrets. Check the Deployment's imagePullSecrets yourself, or add a pull secret to it by hand."
	case len(o.names) == 0:
		return "No image pull secret was found in namespace " + ns + " (no Pod or ServiceAccount there uses one), so there is nothing to pick. " +
			"SAGE will not create or read Secrets. To fix it yourself (replace the capitalised words with your own values): " +
			"kubectl create secret docker-registry NAME --docker-server=REGISTRY " +
			"--docker-username=USER --docker-password=PASSWORD -n " + ns + ", then add it to the ServiceAccount the pods run as " +
			"(kubectl patch serviceaccount SERVICEACCOUNT -n " + ns + ` -p '{"imagePullSecrets":[{"name":"NAME"}]}')` +
			" or to the pod spec. The next pull failure will offer it here."
	}
	return "Pick the pull secret to add to Deployment " + ns + "/" + slackapproval.EscapeMrkdwn(o.deployment) + " from the list, then Approve. " +
		"The names are pull secrets other Pods or ServiceAccounts in " + ns + " already use; SAGE cannot read Secrets, " +
		"so it cannot check that the one you pick fits this registry."
}

// pullSecretOffer computes the dropdown for set_image_pull_secret: the pod's
// Deployment and pullsecrets.Candidates for it, at post time. A failed lookup
// is not an error here: it becomes an offer with nothing in it.
func (r *Reconciler) pullSecretOffer(ctx context.Context, incident correlate.Incident, action string) choiceOffer {
	if action != analyze.ActionSetImagePullSecret {
		return choiceOffer{}
	}
	offer := choiceOffer{needed: true}
	if r.clientset == nil {
		offer.lookupErr = fmt.Errorf("no cluster client")
		return offer
	}
	deployment, err := k8sresolve.OwningDeployment(ctx, r.clientset, incident.Namespace, incident.Name)
	if err != nil {
		offer.lookupErr = err
		return offer
	}
	offer.deployment = deployment
	names, err := pullsecrets.Candidates(ctx, r.clientset, incident.Namespace, deployment)
	if err != nil {
		offer.lookupErr = err
		return offer
	}
	for _, n := range names {
		// A name Slack cannot carry as an option value is left out.
		if len(n) <= slackapproval.MaxChoiceValueLen && len(offer.names) < slackapproval.MaxChoices {
			offer.names = append(offer.names, n)
		}
	}
	return offer
}

// abandonUnanswerable closes an approval that offered nothing to pick:
// audited (approval_no_choices), the parked row abandoned and the action
// recorded as not executed. The message posted already says why.
func (r *Reconciler) abandonUnanswerable(ctx context.Context, incident correlate.Incident, incidentID, actionID string, diag *analyze.Diagnosis, offer choiceOffer) {
	detail := map[string]any{"action": diag.RecommendedAction, "action_id": actionID, "namespace": incident.Namespace, "reason": "no_candidates"}
	if offer.deployment != "" {
		detail["deployment"] = offer.deployment
	}
	if offer.lookupErr != nil {
		detail["reason"], detail["error"] = "lookup_failed", offer.lookupErr.Error()
	}
	slog.Warn("approval has nothing to pick, abandoning it", "incident_id", incidentID, "action_id", actionID, "reason", detail["reason"])
	if err := r.store.WriteAudit(ctx, incidentID, "approval_no_choices", detail); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	if err := r.approvals.AbandonApproval(ctx, actionID); err != nil {
		slog.Error("AbandonApproval failed", "action_id", actionID, "error", err)
	}
}

// rejectApprovalUnavailable handles an action that needs a human when the store
// cannot keep approvals: nothing is parked, posted for approval or run, and the
// audit trail and Slack say why. No action row is created either.
func (r *Reconciler) rejectApprovalUnavailable(ctx context.Context, incident correlate.Incident, incidentID string, diag *analyze.Diagnosis) {
	action := diag.RecommendedAction
	slog.Error("action needs approval but the store cannot keep approvals, not executing",
		"incident_id", incidentID, "action", action, "namespace", incident.Namespace, "name", incident.Name)

	if err := r.store.WriteAudit(ctx, incidentID, "approval_unavailable", map[string]any{
		"action": action, "reason": "the store cannot keep approvals durably",
	}); err != nil {
		slog.Error("WriteAudit failed", "incident_id", incidentID, "error", err)
	}
	r.postNote(ctx, slackapproval.NotificationRequest{
		IncidentID: incidentID, FailureMode: diag.FailureMode,
		Action: "none — " + slackapproval.EscapeMrkdwn(FormatActionParams(action, diag.ActionParams)) + " needs a human's approval, but this deployment cannot keep approvals durably, " +
			"so nothing was asked and nothing was run; manual intervention is required",
		Namespace: incident.Namespace, Name: incident.Name, Outcome: "approval_unavailable",
	}, "approval-unavailable")
}

// postNote posts a Slack notification and logs the result; a failure is only
// logged, as in every other escalation here.
func (r *Reconciler) postNote(ctx context.Context, req slackapproval.NotificationRequest, what string) {
	ts, err := r.slack.PostNotification(ctx, req)
	if err != nil {
		slog.Error("PostNotification failed", "incident_id", req.IncidentID, "action_id", req.ActionID, "error", err)
		return
	}
	slog.Info(what+" alert posted to Slack", "incident_id", req.IncidentID, "action_id", req.ActionID, "slack_ts", ts)
}

// PendingApprovals reports how many approval requests are waiting for a human
// and have not expired. A store error is logged and counts as none.
func (r *Reconciler) PendingApprovals() int {
	if r.approvals == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), approvalCountTimeout)
	defer cancel()
	n, err := r.approvals.PendingApprovalCount(ctx, time.Now())
	if err != nil {
		slog.Error("PendingApprovalCount failed", "error", err)
		return 0
	}
	return n
}

// RunApprovalJanitor marks approvals past their expiry as expired every
// ApprovalJanitorInterval until ctx ends. Nothing depends on it for safety (a
// click on a stale row is refused by DecideApproval anyway); it keeps the table
// tidy and the pending count honest.
func (r *Reconciler) RunApprovalJanitor(ctx context.Context) {
	if r.approvals == nil {
		return
	}
	ticker := time.NewTicker(ApprovalJanitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.expireStale(ctx)
		}
	}
}

func (r *Reconciler) expireStale(ctx context.Context) {
	expired, err := r.approvals.ExpireStale(ctx, time.Now())
	if err != nil {
		slog.Error("ExpireStale failed", "error", err)
		return
	}
	if len(expired) != 0 {
		slog.Info("expired stale approvals", "count", len(expired))
	}
}

// Decide settles one Approve or Deny click for actionID by decidedBy. Exactly
// one click per approval wins, in the store, however many arrive or in which
// order, so Approve then Deny runs the action and audits no denial, and Deny
// then Approve never runs it. The winning Approve starts the remediation on a
// goroutine of its own (the caller's context ends with the HTTP request); every
// other outcome runs nothing. Anything but exactly "approved" is a denial.
//
// The auto cap is not counted again: OnDiagnosis counted this attempt when the
// request was created.
//
// chosen is the dropdown value sent with an Approve. For an approval that
// needs a pick, an Approve with none, or with a name its message did not
// offer, claims nothing (choice_required / choice_invalid): the approval stays
// pending. The pick is stored with the winning decision only. Deny ignores it.
func (r *Reconciler) Decide(ctx context.Context, actionID, decidedBy, decision, chosen string) slackapproval.DecisionOutcome {
	if decision != store.ApprovalApproved {
		decision = store.ApprovalDenied
	}
	out := slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeError, Decision: decision}
	if r.approvals == nil {
		slog.Error("approval click received but the store cannot keep approvals, nothing was decided", "action_id", actionID)
		return out
	}

	now := time.Now()
	var chosenParams json.RawMessage
	if decision == store.ApprovalApproved {
		var refused *slackapproval.DecisionOutcome
		chosenParams, refused = r.checkChoice(ctx, actionID, decidedBy, chosen, now)
		if refused != nil {
			return *refused
		}
	}
	res, err := r.approvals.DecideApproval(ctx, actionID, decidedBy, decision, chosenParams, now)
	if err != nil {
		slog.Error("DecideApproval failed, nothing was decided or run", "action_id", actionID, "decided_by", decidedBy, "error", err)
		return out
	}
	p := res.Approval

	switch res.Outcome {
	case store.DecideWon:
		return r.afterWin(ctx, actionID, decidedBy, decision, p)

	case store.DecideAlreadyDecided:
		slog.Info("approval click ignored, already decided", "incident_id", p.IncidentID, "action_id", actionID,
			"decided_by", decidedBy, "decision", decision, "first_decided_by", p.DecidedBy, "first_decision", p.State)
		if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_duplicate_ignored", map[string]any{
			"action_id": actionID, "decided_by": decidedBy, "decision": decision,
			"first_decision": p.State, "first_decided_by": p.DecidedBy,
		}); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
		}
		return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeAlreadyDecided, Decision: decision, By: p.DecidedBy, First: p.State}

	case store.DecideExpired:
		slog.Warn("approval click after expiry, not executing", "incident_id", p.IncidentID, "action_id", actionID, "decided_by", decidedBy)
		if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_expired", map[string]any{
			"action_id": actionID, "decided_by": decidedBy, "decision": decision,
		}); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
		}
		note := slackapproval.NotificationRequest{
			IncidentID: p.IncidentID, ActionID: actionID,
			Action: "none — a decision for action " + slackapproval.EscapeMrkdwn(actionID) + " arrived after the approval expired, so nothing was run; " +
				"if the incident is still open it must be re-triggered",
			Outcome: "approval_expired",
		}
		r.bg.Add(1)
		go func() {
			defer r.bg.Done()
			noteCtx, cancel := recordContext(ctx)
			defer cancel()
			r.postNote(noteCtx, note, "approval-expired")
		}()
		return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeExpired, Decision: decision}

	case store.DecideNotFound:
		r.approvalNotFound(ctx, actionID, decidedBy, decision)
		return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeNotFound, Decision: decision}
	}
	slog.Error("DecideApproval returned an unknown outcome, nothing was run", "action_id", actionID, "outcome", string(res.Outcome))
	return out
}

// checkChoice vets an Approve's pick before anything is claimed. It reads the
// parked approval (choices never change once parked, so the read and the
// later claim cannot disagree). For a pending approval that needs a pick it
// returns the chosen params to store, or a refusal when the pick is missing or
// was not offered. Every other case (no pick needed, already decided, expired,
// unknown) returns nothing, and DecideApproval reports it as usual.
func (r *Reconciler) checkChoice(ctx context.Context, actionID, decidedBy, chosen string, now time.Time) (json.RawMessage, *slackapproval.DecisionOutcome) {
	p, err := r.approvals.GetApproval(ctx, actionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		slog.Error("GetApproval failed, nothing was decided", "action_id", actionID, "error", err)
		return nil, &slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeError, Decision: store.ApprovalApproved}
	}
	if p.State != "pending" || !p.ExpiresAt.After(now) {
		return nil, nil
	}
	var c approvalContext
	if err := json.Unmarshal(p.Context, &c); err != nil || !c.NeedsChoice {
		return nil, nil // an unreadable context is reported by afterWin
	}
	kind, reason := "", ""
	switch {
	case chosen == "":
		kind, reason = slackapproval.OutcomeChoiceRequired, "missing"
	case !pullsecrets.Contains(c.Choices, chosen):
		kind, reason = slackapproval.OutcomeChoiceInvalid, "not_offered"
	}
	if kind != "" {
		slog.Info("approve click without a valid pick, nothing claimed", "incident_id", p.IncidentID, "action_id", actionID, "decided_by", decidedBy, "reason", reason)
		detail := map[string]any{"action_id": actionID, "decided_by": decidedBy, "reason": reason}
		if chosen != "" && len(chosen) <= slackapproval.MaxChoiceValueLen {
			detail["chosen"] = chosen
		}
		if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_choice_rejected", detail); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
		}
		return nil, &slackapproval.DecisionOutcome{Kind: kind, Decision: store.ApprovalApproved}
	}
	raw, err := json.Marshal(map[string]string{chosenSecretKey: chosen})
	if err != nil {
		return nil, &slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeError, Decision: store.ApprovalApproved}
	}
	return raw, nil
}

// afterWin acts on the one click that won: a denial is audited, an approval is
// re-checked against the policy and then run in the background.
func (r *Reconciler) afterWin(ctx context.Context, actionID, decidedBy, decision string, p store.ParkedApproval) slackapproval.DecisionOutcome {
	var c approvalContext
	readErr := json.Unmarshal(p.Context, &c)
	decided := slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeDecided, Decision: decision}

	if decision == store.ApprovalDenied {
		slog.Info("approval denied, not executing", "incident_id", p.IncidentID, "action_id", actionID, "decided_by", decidedBy)
		detail := map[string]any{"action_id": actionID, "decided_by": decidedBy}
		if readErr == nil {
			detail["action"] = c.Diagnosis.RecommendedAction
		}
		if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_denied", detail); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
		}
		return decided
	}

	action := c.Diagnosis.RecommendedAction
	if readErr != nil || action == "" || len(c.Incident.Signals) == 0 {
		// The click is spent (it won) but there is nothing safe to run, so it
		// is reported as approved-but-not-run and the action is recorded as
		// not executed.
		slog.Error("stored approval context is unusable, not executing", "incident_id", p.IncidentID, "action_id", actionID, "read_error", readErr)
		if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_context_corrupt", map[string]any{
			"action_id": actionID, "decided_by": decidedBy,
		}); err != nil {
			slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
		}
		r.postNote(ctx, slackapproval.NotificationRequest{
			IncidentID: p.IncidentID, ActionID: actionID,
			Action: "none — an approval for action " + slackapproval.EscapeMrkdwn(actionID) + " arrived, but its stored context cannot be read, so nothing was run; " +
				"manual intervention is required",
			Outcome: "approval_context_corrupt",
		}, "approval-context-corrupt")
		r.markNotExecuted(ctx, actionID)
		return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeSkipped, Decision: decision, Reason: slackapproval.SkippedContextCorrupt}
	}

	// The pick the winning click stored, checked again against what was offered.
	var choice approvedChoice
	granted := map[string]any{"action_id": actionID, "action": action, "decided_by": decidedBy}
	if c.NeedsChoice {
		var picked map[string]string
		_ = json.Unmarshal(p.ChosenParams, &picked)
		choice = approvedChoice{SecretName: picked[chosenSecretKey], Deployment: c.Deployment}
		granted["chosen"] = map[string]any{chosenSecretKey: choice.SecretName, "deployment": c.Deployment}
		granted["chosen_by"] = decidedBy
	}
	if err := r.store.WriteAudit(ctx, p.IncidentID, "approval_granted", granted); err != nil {
		slog.Error("WriteAudit failed", "incident_id", p.IncidentID, "error", err)
	}
	if c.NeedsChoice && !pullsecrets.Contains(c.Choices, choice.SecretName) {
		// Decide checked this before claiming; reaching here means the stored
		// pick does not match the offer, so nothing is run.
		r.failRemediation(ctx, c.Incident, p.IncidentID, actionID, decidedBy, "", &c.Diagnosis, "remediation_failed", "not_executed",
			describeAction(&c.Diagnosis, choice)+" was NOT run: the stored pick is not one the message offered; manual intervention is required",
			fmt.Errorf("stored pick %q is not among the offered choices", choice.SecretName))
		return decided
	}

	// The admin may have switched the action off since the request was posted.
	// One snapshot decides; the safety floor is checked too, though nothing
	// should have been parked for it.
	if gate.IsInSafetyFloor(action) || !r.policySnapshot().ActionEnabled(action) {
		r.rejectDisabledAction(ctx, c.Incident, p.IncidentID, actionID, &c.Diagnosis, decidedBy)
		return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeSkipped, Decision: decision, Reason: slackapproval.SkippedDisabled}
	}

	slog.Info("approval received, executing", "incident_id", p.IncidentID, "action_id", actionID, "action", action, "decided_by", decidedBy)
	r.bg.Add(1)
	go func() {
		defer r.bg.Done()
		// Outside net/http's per-request recovery: a bug in a remediation must
		// cost this one action, not the backend process.
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("approved remediation panicked", "incident_id", p.IncidentID, "action_id", actionID, "panic", rec, "stack", string(debug.Stack()))
				// runCtx is already cancelled here (its defer ran first), so
				// the record gets its own short context. Whether the action
				// ran before the panic is unknown, hence "unverified".
				recCtx, recCancel := context.WithTimeout(context.Background(), panicRecordTimeout)
				defer recCancel()
				r.failRemediation(recCtx, c.Incident, p.IncidentID, actionID, decidedBy, suspendedCronJob(c.Incident, &c.Diagnosis, ""), &c.Diagnosis, "remediation_panicked", "unverified",
					slackapproval.EscapeMrkdwn(FormatActionParams(c.Diagnosis.RecommendedAction, c.Diagnosis.ActionParams))+" hit an internal error in SAGE and may or may not have run; manual intervention is required",
					fmt.Errorf("panic: %v", rec))
			}
		}()
		runCtx, cancel := context.WithTimeout(context.Background(), ApprovalExecuteTimeout)
		defer cancel()
		r.executeAndVerify(runCtx, c.Incident, p.IncidentID, actionID, decidedBy, &c.Diagnosis, choice)
	}()
	return decided
}

// approvalNotFound handles a click for an action with no pending approval at
// all (never parked, or not even an id): nothing runs and a human is told. The
// incident is unknown, so the audit row has none (stored as NULL).
func (r *Reconciler) approvalNotFound(ctx context.Context, actionID, decidedBy, decision string) {
	slog.Warn("approval click for an action with no pending approval, not executing", "action_id", actionID, "decided_by", decidedBy, "decision", decision)
	if err := r.store.WriteAudit(ctx, "", "approval_context_lost", map[string]any{
		"action_id": actionID, "decided_by": decidedBy, "decision": decision,
		"reason": "no pending approval for this action",
	}); err != nil {
		slog.Error("WriteAudit failed", "action_id", actionID, "error", err)
	}
	r.postNote(ctx, slackapproval.NotificationRequest{
		ActionID: actionID,
		Action: "none — a decision for action " + slackapproval.EscapeMrkdwn(actionID) + " arrived, but SAGE has no pending approval for it, so nothing was run; " +
			"if the incident is still open it must be re-triggered",
		Outcome: "approval_context_lost",
	}, "approval-context-lost")
}
