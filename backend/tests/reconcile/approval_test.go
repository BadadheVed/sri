// backend/tests/reconcile/approval_test.go
package reconcile_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

// pendingApproval raises one manual-mode incident whose approval request is
// now waiting on a human, and returns its incident ID and action ID.
func pendingApproval(t *testing.T, h *policyHarness, group, action string) (incidentID, actionID string) {
	t.Helper()
	incidentID = h.diagnose(group, action)
	if got := h.executed(); got != 0 {
		t.Fatalf("manual mode must not execute before approval, got %d", got)
	}
	if len(h.store.Actions) != 1 {
		t.Fatalf("expected exactly one pending action, got %d", len(h.store.Actions))
	}
	for id := range h.store.Actions {
		actionID = id
	}
	if got := len(h.slackTexts()); got != 1 {
		t.Fatalf("expected the approval request to have been posted, got %d Slack messages", got)
	}
	return incidentID, actionID
}

func auditDetail(h *policyHarness, eventType string) []map[string]any {
	var out []map[string]any
	for _, e := range h.store.AuditEntries {
		if e.EventType == eventType {
			out = append(out, e.Detail)
		}
	}
	return out
}

func TestDecide_ApprovedRunsTheActionOnceAndVerifiesIt(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	out := h.decide(actionID, "alice", "approved")

	if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeDecided, Decision: "approved"}) {
		t.Fatalf("outcome = %+v, want decided/approved", out)
	}
	if got := h.executed(); got != 1 {
		t.Fatalf("an approved action must run exactly once, got %d remediator calls", got)
	}
	a := h.store.Actions[actionID]
	if a.Status != "verified" || a.Outcome != "resolved" {
		t.Fatalf("approved run must end verified/resolved like an auto run, got status %q outcome %q", a.Status, a.Outcome)
	}
	if got := h.auditCount("remediation_verified"); got != 1 {
		t.Fatalf("expected one remediation_verified audit event, got %d", got)
	}
	detail, err := h.store.IncidentDetail(ctx, incidentID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State != store.StateResolved {
		t.Fatalf("incident state = %q, want %q", detail.State, store.StateResolved)
	}
	if len(detail.Approvals) != 1 || detail.Approvals[0].DecidedBy != "alice" || detail.Approvals[0].Decision != "approved" {
		t.Fatalf("the decision must be stored once as alice/approved: %+v", detail.Approvals)
	}
	texts := h.slackTexts()
	if len(texts) != 2 || !strings.Contains(texts[1], "resolved") {
		t.Fatalf("expected the approval request plus one outcome notification mentioning resolved, got %v", texts)
	}
}

// Approving does not spend another slot of the auto cap: it was counted when
// the request was created, so with MaxAuto 1 the approved action still runs.
func TestDecide_ApprovedDoesNotCountAgainstTheAutoCapAgain(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeManual, 1, policy.RemediationActions())))
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.decide(actionID, "alice", "approved")

	if got := h.executed(); got != 1 {
		t.Fatalf("approval must not be suppressed by the cap it already counted against, got %d executions", got)
	}
	if got := h.auditCount("remediation_suppressed"); got != 0 {
		t.Fatalf("approval must not be suppressed, got %d remediation_suppressed events", got)
	}
}

// A double click or a Slack retry delivers the same decision several times,
// possibly at once: one wins and runs, the rest are told they were late.
func TestDecide_RepeatedAndConcurrentApprovalsExecuteOnce(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	const clicks = 5
	outcomes := make(chan slackapproval.DecisionOutcome, clicks)
	var wg sync.WaitGroup
	for i := 0; i < clicks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcomes <- h.r.Decide(context.Background(), actionID, "alice", "approved", "")
		}()
	}
	wg.Wait()
	h.r.Wait()
	close(outcomes)

	kinds := map[string]int{}
	for o := range outcomes {
		kinds[o.Kind]++
		if o.Kind == slackapproval.OutcomeAlreadyDecided && (o.By != "alice" || o.First != "approved" || o.Decision != "approved") {
			t.Errorf("a late click must name the first decision, got %+v", o)
		}
	}
	if kinds[slackapproval.OutcomeDecided] != 1 || kinds[slackapproval.OutcomeAlreadyDecided] != clicks-1 {
		t.Fatalf("want 1 decided and %d already_decided, got %v", clicks-1, kinds)
	}
	if got := h.executed(); got != 1 {
		t.Fatalf("repeated approvals must execute at most once, got %d remediator calls", got)
	}
	dups := auditDetail(h, "approval_duplicate_ignored")
	if len(dups) != clicks-1 {
		t.Fatalf("expected %d approval_duplicate_ignored events, got %d", clicks-1, len(dups))
	}
	for _, e := range h.store.AuditEntries {
		if e.EventType == "approval_duplicate_ignored" && e.IncidentID != incidentID {
			t.Errorf("approval_duplicate_ignored must name incident %q, got %q", incidentID, e.IncidentID)
		}
	}
	want := map[string]any{"action_id": actionID, "decided_by": "alice", "decision": "approved", "first_decision": "approved", "first_decided_by": "alice"}
	if !reflect.DeepEqual(dups[0], want) {
		t.Errorf("duplicate detail = %v, want %v", dups[0], want)
	}
	if got := h.auditCount("approval_context_lost") + h.auditCount("approval_denied"); got != 0 {
		t.Errorf("a repeat is neither lost nor denied, got %d such events", got)
	}
}

func TestDecide_DeniedNeverExecutesAndIsAudited(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	out := h.decide(actionID, "bob", "denied")

	if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeDecided, Decision: "denied"}) {
		t.Fatalf("outcome = %+v, want decided/denied", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("a denied action must never execute, got %d remediator calls", got)
	}
	var found bool
	for _, e := range h.store.AuditEntries {
		if e.EventType != "approval_denied" {
			continue
		}
		found = true
		if e.IncidentID != incidentID {
			t.Errorf("approval_denied must reference incident %q, got %q", incidentID, e.IncidentID)
		}
		if e.Detail["decided_by"] != "bob" || e.Detail["action"] != analyze.ActionRestartPod || e.Detail["action_id"] != actionID {
			t.Errorf("unexpected approval_denied detail: %v", e.Detail)
		}
	}
	if !found {
		t.Fatal("expected an approval_denied audit event")
	}
}

// Deny first settles it: a later Approve cannot revive the request.
func TestDecide_DenyThenApproveNeverExecutes(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.decide(actionID, "bob", "denied")
	out := h.decide(actionID, "alice", "approved")

	if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeAlreadyDecided, Decision: "approved", By: "bob", First: "denied"}) {
		t.Fatalf("outcome = %+v, want already_decided by bob, first denied", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("an approval after a denial must not execute, got %d remediator calls", got)
	}
	if got := h.auditCount("approval_denied"); got != 1 {
		t.Errorf("only the real denial is audited as approval_denied, got %d", got)
	}
	dups := auditDetail(h, "approval_duplicate_ignored")
	if len(dups) != 1 || dups[0]["first_decision"] != "denied" || dups[0]["first_decided_by"] != "bob" || dups[0]["decision"] != "approved" {
		t.Errorf("unexpected duplicate audit: %v", dups)
	}
}

// The old bug: Approve ran the action and then Deny audited approval_denied
// for an action that had already run.
func TestDecide_ApproveThenDenyExecutesOnceAndIsNotAuditedAsDenied(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.decide(actionID, "alice", "approved")
	out := h.decide(actionID, "bob", "denied")

	if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeAlreadyDecided, Decision: "denied", By: "alice", First: "approved"}) {
		t.Fatalf("outcome = %+v, want already_decided by alice, first approved", out)
	}
	if got := h.executed(); got != 1 {
		t.Fatalf("the approved action must have run exactly once, got %d", got)
	}
	if got := h.auditCount("approval_denied"); got != 0 {
		t.Fatalf("a denial that lost the race must not be audited as approval_denied, got %d", got)
	}
	if got := h.auditCount("approval_duplicate_ignored"); got != 1 {
		t.Fatalf("expected one approval_duplicate_ignored event, got %d", got)
	}
}

// Anything but an exact "approved" is a denial.
func TestDecide_AnythingButApprovedFailsClosedAsADenial(t *testing.T) {
	for _, decision := range []string{"", "Approved", "approve", "yes", "approved "} {
		t.Run(decision, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeManual)
			_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

			out := h.decide(actionID, "mallory", decision)

			if out.Kind != slackapproval.OutcomeDecided || out.Decision != "denied" {
				t.Fatalf("outcome = %+v, want decided/denied", out)
			}
			if got := h.executed(); got != 0 {
				t.Fatalf("got %d remediator calls", got)
			}
			if got := h.auditCount("approval_denied"); got != 1 {
				t.Errorf("expected one approval_denied event, got %d", got)
			}
		})
	}
}

func TestDecide_ApprovedAfterTheActionWasDisabledDoesNotExecute(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	holder := policy.NewHolder(policy.New(gate.ModeManual, 5, policy.RemediationActions()))
	h.r.SetPolicySource(holder)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	// The admin switches the action off while the request waits in Slack.
	holder.Set(policy.New(gate.ModeManual, 5, []string{analyze.ActionScaleDeployment}))
	h.decide(actionID, "alice", "approved")
	assertActionOutcome(t, h, actionID, "not_executed")
	assertNotStuck(t, h, incidentID)

	if got := h.executed(); got != 0 {
		t.Fatalf("an action disabled since the request was made must not run, got %d remediator calls", got)
	}
	var found bool
	for _, e := range h.store.AuditEntries {
		if e.EventType != "action_disabled" {
			continue
		}
		found = true
		if e.IncidentID != incidentID || e.Detail["action"] != analyze.ActionRestartPod || e.Detail["reason"] != "disabled_in_settings" || e.Detail["decided_by"] != "alice" {
			t.Errorf("unexpected action_disabled audit: incident %q detail %v", e.IncidentID, e.Detail)
		}
	}
	if !found {
		t.Fatal("expected an action_disabled audit event")
	}
	texts := h.slackTexts()
	if len(texts) != 2 || !strings.Contains(texts[1], "disabled in Settings") {
		t.Fatalf("expected the approval request plus one disabled-action note, got %v", texts)
	}
}

// An approval SAGE never parked (or one whose id is not even an id) runs
// nothing and tells a human, for Approve and Deny alike.
func TestDecide_NoPendingApprovalDoesNotExecuteAndSaysSo(t *testing.T) {
	for _, tc := range []struct{ decision, id string }{
		{"approved", "action-from-before-a-restart"},
		{"denied", "unknown-action"},
		{"approved", ""},
	} {
		t.Run(tc.decision+"/"+tc.id, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeManual)

			out := h.decide(tc.id, "alice", tc.decision)

			if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeNotFound, Decision: tc.decision}) {
				t.Fatalf("outcome = %+v, want not_found", out)
			}
			if got := h.executed(); got != 0 {
				t.Fatalf("an approval SAGE has no record of must not execute, got %d remediator calls", got)
			}
			lost := auditDetail(h, "approval_context_lost")
			if len(lost) != 1 {
				t.Fatalf("expected one approval_context_lost audit event, got %d", len(lost))
			}
			if lost[0]["action_id"] != tc.id || lost[0]["decided_by"] != "alice" || lost[0]["decision"] != tc.decision || lost[0]["reason"] != "no pending approval for this action" {
				t.Errorf("unexpected approval_context_lost detail: %v", lost[0])
			}
			if got := h.auditCount("approval_denied"); got != 0 {
				t.Errorf("nothing was denied, got %d approval_denied events", got)
			}
			texts := h.slackTexts()
			if len(texts) != 1 {
				t.Fatalf("expected exactly one Slack notification, got %d: %v", len(texts), texts)
			}
			note := lastSlackText(t, h)
			if !strings.Contains(note, "no pending approval") || !strings.Contains(note, "nothing was run") || !strings.Contains(note, "re-trigger") {
				t.Errorf("Slack note must say there is no pending approval, that nothing ran and that the incident must be re-triggered, got: %s", note)
			}
		})
	}
}

// A request that outlived its TTL: nothing runs, the audit names the incident
// and a human is told the incident may still be open.
func TestDecide_ApprovalPastItsTTLIsExpiredNotExecuted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetApprovalTTL(time.Millisecond)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	time.Sleep(30 * time.Millisecond)

	out := h.decide(actionID, "alice", "approved")

	if out != (slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeExpired, Decision: "approved"}) {
		t.Fatalf("outcome = %+v, want expired", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("an expired approval must not execute, got %d remediator calls", got)
	}
	if action := h.store.Actions[actionID]; action.Outcome != "not_executed" || action.ExecutedAt != nil {
		t.Fatalf("expired action must be recorded as not executed, got %+v", action)
	}
	var found bool
	for _, e := range h.store.AuditEntries {
		// The sweep audits one approval_expired per approval it expires (no
		// decided_by); the click that arrived late audits its own.
		if e.EventType == "approval_expired" && e.Detail["decided_by"] != nil {
			found = true
			if e.IncidentID != incidentID || e.Detail["action_id"] != actionID || e.Detail["decided_by"] != "alice" {
				t.Errorf("unexpected approval_expired audit: incident %q detail %v", e.IncidentID, e.Detail)
			}
		}
	}
	if !found {
		t.Fatal("expected an approval_expired audit event")
	}
	if got := h.auditCount("approval_context_lost") + h.auditCount("approval_denied"); got != 0 {
		t.Errorf("an expired approval is neither lost nor denied, got %d", got)
	}
	texts := h.slackTexts()
	if len(texts) != 2 {
		t.Fatalf("expected the approval request plus one expiry note, got %v", texts)
	}
	note := lastSlackText(t, h)
	if !strings.Contains(note, "expired") || !strings.Contains(note, "nothing was run") || !strings.Contains(note, "re-trigger") {
		t.Errorf("the note must say it expired, that nothing ran and that the incident must be re-triggered, got: %s", note)
	}
}

func TestDecide_ExpiredClickDoesNotWaitForSlackNote(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetApprovalTTL(time.Hour)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	if _, err := h.store.ExpireStale(context.Background(), time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	noteStarted := make(chan struct{})
	releaseNote := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(noteStarted)
		<-releaseNote
		_, _ = w.Write([]byte(`{"ok":true,"ts":"2"}`))
	}))
	defer server.Close()
	defer func() {
		close(releaseNote)
		h.r.Wait()
	}()
	h.slack.APIBaseURL = server.URL

	decided := make(chan slackapproval.DecisionOutcome, 1)
	go func() { decided <- h.r.Decide(context.Background(), actionID, "alice", "approved", "") }()
	select {
	case <-noteStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("expiry note did not reach Slack")
	}
	select {
	case out := <-decided:
		if out.Kind != slackapproval.OutcomeExpired {
			t.Fatalf("outcome = %+v, want expired", out)
		}
	case <-time.After(time.Second):
		t.Fatal("expired click waited for the blocked Slack note")
	}
}

// PendingApprovals counts live requests only; one past its TTL is not pending.
func TestPendingApprovals_CountsOnlyLiveRequests(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetApprovalTTL(time.Millisecond)
	h.diagnose("g1", analyze.ActionRestartPod)
	time.Sleep(30 * time.Millisecond)
	h.r.SetApprovalTTL(time.Hour)
	h.diagnose("g2", analyze.ActionRestartPod)

	if got := h.r.PendingApprovals(); got != 1 {
		t.Fatalf("the expired request must not count, got %d pending", got)
	}
}

// Auto mode must not park anything: only approval requests wait.
func TestDecide_AutoModeKeepsNothingPending(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnose("g1", analyze.ActionRestartPod)

	if got := h.executed(); got != 1 {
		t.Fatalf("auto mode must still execute, got %d", got)
	}
	if got := h.r.PendingApprovals(); got != 0 {
		t.Fatalf("auto mode must not hold pending approvals, got %d", got)
	}
}

// The point of durable approvals: reconciler A parks and is gone; reconciler B,
// a new process on the same database, runs the approved action exactly once.
func TestDecide_ApprovalSurvivesARestart(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	h.r = nil // reconciler A is dropped, with everything it held in memory

	b := h.newReconciler()
	if got := b.PendingApprovals(); got != 1 {
		t.Fatalf("the restarted reconciler must see the pending approval, got %d", got)
	}
	out := h.decideOn(b, actionID, "alice", "approved")
	again := h.decideOn(b, actionID, "alice", "approved")

	if out.Kind != slackapproval.OutcomeDecided || again.Kind != slackapproval.OutcomeAlreadyDecided {
		t.Fatalf("outcomes = %+v then %+v", out, again)
	}
	if got := h.executed(); got != 1 {
		t.Fatalf("the approval must run exactly once after a restart, got %d remediator calls", got)
	}
	if a := h.store.Actions[actionID]; a.Status != "verified" || a.Outcome != "resolved" {
		t.Errorf("restarted run must still verify against the stored incident, got %+v", a)
	}
	detail, err := h.store.IncidentDetail(context.Background(), incidentID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State != store.StateResolved {
		t.Errorf("incident state = %q, want %q", detail.State, store.StateResolved)
	}
	if got := h.auditCount("approval_context_lost"); got != 0 {
		t.Errorf("a restart must no longer lose the approval, got %d approval_context_lost events", got)
	}
}

// A context that cannot be read back runs nothing and says so; the click is
// reported as approved-but-not-run, and the action is recorded as not executed.
func TestDecide_CorruptStoredContextRunsNothing(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store, mangleContext: true}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	out := h.decide(actionID, "alice", "approved")

	if out.Kind != slackapproval.OutcomeSkipped || out.Reason != slackapproval.SkippedContextCorrupt {
		t.Fatalf("outcome = %+v, want skipped / context_corrupt", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("a corrupt context must not execute, got %d remediator calls", got)
	}
	if got := h.auditCount("approval_context_corrupt"); got != 1 {
		t.Fatalf("expected one approval_context_corrupt event, got %d", got)
	}
	if texts := h.slackTexts(); len(texts) != 2 || !strings.Contains(lastSlackText(t, h), "nothing was run") {
		t.Fatalf("expected the request plus a note that nothing was run, got %v", texts)
	}
}

// A store failure while settling is an error outcome and nothing runs.
func TestDecide_StoreErrorIsAnErrorOutcomeAndNothingRuns(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	spy.decideErr = errors.New("database is down")

	out := h.decide(actionID, "alice", "approved")

	if out.Kind != slackapproval.OutcomeError {
		t.Fatalf("outcome = %+v, want error", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("a failed decision must not execute, got %d remediator calls", got)
	}
	// Nothing was decided, so the person can click again once the store is back.
	spy.decideErr = nil
	if out := h.decide(actionID, "alice", "approved"); out.Kind != slackapproval.OutcomeDecided || h.executed() != 1 {
		t.Fatalf("the retry must win and run once: %+v, %d calls", out, h.executed())
	}
}

// Clicking one action must not put expiry processing for other incidents in
// Slack's request path. DecideApproval still checks the clicked action's TTL.
func TestDecide_DoesNotSweepUnrelatedApprovals(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	h.decide("whatever", "alice", "approved")

	if got := spy.expireCalls(); got != 0 {
		t.Fatalf("Decide ran %d expiry sweeps", got)
	}
}

func TestRunApprovalJanitor_ExpiresStaleApprovalsUntilTheContextEnds(t *testing.T) {
	old := reconcile.ApprovalJanitorInterval
	reconcile.ApprovalJanitorInterval = 10 * time.Millisecond
	t.Cleanup(func() { reconcile.ApprovalJanitorInterval = old })

	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store}
	r := reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		r.RunApprovalJanitor(ctx)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for spy.expireCalls() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("the janitor only swept %d times", spy.expireCalls())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the janitor did not stop when its context ended")
	}
	n := spy.expireCalls()
	time.Sleep(60 * time.Millisecond)
	if spy.expireCalls() != n {
		t.Error("the janitor kept sweeping after its context ended")
	}
}

// A store without durable approvals cannot hold a request, so approval-
// requiring actions fail closed: audited, escalated, never parked or run.
func TestApproval_StoreWithoutApprovalSupportFailsClosed(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r = reconcile.New(plainStore{h.store}, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	incidentID := h.diagnose("g1", analyze.ActionRestartPod)

	if got := h.executed(); got != 0 {
		t.Fatalf("nothing may run, got %d remediator calls", got)
	}
	events := auditDetail(h, "approval_unavailable")
	if len(events) != 1 || events[0]["action"] != analyze.ActionRestartPod {
		t.Fatalf("expected one approval_unavailable audit event naming the action, got %v", events)
	}
	for _, e := range h.store.AuditEntries {
		if e.EventType == "approval_unavailable" && e.IncidentID != incidentID {
			t.Errorf("approval_unavailable must name incident %q, got %q", incidentID, e.IncidentID)
		}
	}
	texts := h.slackTexts()
	if len(texts) != 1 || strings.Contains(texts[0], "Remediation approval needed") {
		t.Fatalf("expected one escalation note and no approval request, got %v", texts)
	}
	if note := lastSlackText(t, h); !strings.Contains(note, analyze.ActionRestartPod) || !strings.Contains(note, "nothing was run") {
		t.Errorf("the note must name the action and say nothing ran, got: %s", note)
	}
	if got := h.r.PendingApprovals(); got != 0 {
		t.Errorf("nothing may be parked, got %d", got)
	}
	// And a click on it settles nothing.
	if out := h.decide("anything", "alice", "approved"); out.Kind != slackapproval.OutcomeError {
		t.Errorf("a store that cannot decide approvals answers error, got %+v", out)
	}
	// Auto mode never needs the approval store: it still runs.
	auto := newPolicyHarness(t, gate.ModeAuto)
	auto.r = reconcile.New(plainStore{auto.store}, auto.restarter, auto.publisher, auto.slack, auto.clientset, auto.mode, 60*time.Second, 200*time.Millisecond)
	auto.diagnose("g1", analyze.ActionRestartPod)
	if got := auto.executed(); got != 1 {
		t.Errorf("auto mode must not depend on the approval store, got %d executions", got)
	}
}

// The approval is stored before the Slack message exists, so a click can never
// beat the row; and when it cannot be stored nothing is posted or run.
func TestApproval_ParkFailureStopsBeforeSlackAndExecution(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store, parkErr: errors.New("disk full")}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	incidentID := h.diagnose("g1", analyze.ActionRestartPod)

	if got := len(h.slackTexts()); got != 0 {
		t.Fatalf("an approval that was not stored must not be posted, got %d Slack messages", got)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("nothing may run, got %d", got)
	}
	events := auditDetail(h, "approval_park_failed")
	if len(events) != 1 || events[0]["action"] != analyze.ActionRestartPod || events[0]["error"] != "disk full" {
		t.Fatalf("expected one approval_park_failed event with the error, got %v", events)
	}
	for _, e := range h.store.AuditEntries {
		if e.EventType == "approval_park_failed" && e.IncidentID != incidentID {
			t.Errorf("approval_park_failed must name incident %q, got %q", incidentID, e.IncidentID)
		}
	}
}

func TestApproval_ParkHappensBeforeThePost(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store}
	spy.onPark = func() {
		if n := len(h.slackTexts()); n != 0 {
			t.Errorf("the approval must be stored before it is posted, but %d Slack message(s) already exist", n)
		}
	}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	h.diagnose("g1", analyze.ActionRestartPod)

	if !spy.parked() {
		t.Fatal("ParkApproval was never called")
	}
}

// If Slack never got the buttons nobody can click them: the stored approval is
// abandoned so it cannot be decided later, and it does not count as pending.
func TestApproval_PostFailureAbandonsTheApproval(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	h.slackDown.Store(true)

	h.diagnose("g1", analyze.ActionRestartPod)

	var actionID string
	for id := range h.store.Actions {
		actionID = id
	}
	if got := spy.abandonedIDs(); len(got) != 1 || got[0] != actionID {
		t.Fatalf("AbandonApproval calls = %v, want [%s]", got, actionID)
	}
	if got := h.r.PendingApprovals(); got != 0 {
		t.Errorf("an approval nobody can click is not pending, got %d", got)
	}
	h.slackDown.Store(false)
	if out := h.decide(actionID, "alice", "approved"); out.Kind != slackapproval.OutcomeExpired {
		t.Fatalf("a click on an abandoned approval must be expired, got %+v", out)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("nothing may run, got %d", got)
	}
}

// The approver clicked Approve and the executor refuses: the audit and the
// Slack note exist and the incident is not left "executing" (executeAndVerify's
// failRemediation, reached through Decide).
func TestDecide_ExecutorRefusalAfterApproveIsAuditedAndToldAndNotLeftExecuting(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.restarter.failWith = errors.New(refusal)
	incidentID := h.diagnoseWith("web", scaleDiagnosis(h, float64(10)))
	actionID := soleActionID(t, h)

	out := h.decide(actionID, "alice", "approved")

	if out.Kind != slackapproval.OutcomeDecided {
		t.Fatalf("outcome = %+v", out)
	}
	assertRefusalRecorded(t, h, incidentID, "alice", refusal, 2)
}

// The remediation runs on its own goroutine now, so a bug in it must cost that
// one action and not the process.
func TestDecide_PanickingRemediatorDoesNotCrashTheProcess(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r = reconcile.New(h.store, panickingRemediator{h.restarter}, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	out := h.decide(actionID, "alice", "approved")

	if out.Kind != slackapproval.OutcomeDecided {
		t.Fatalf("outcome = %+v", out)
	}
	// The panic must not leave the action "executing": it is recorded, audited
	// and a human is told, exactly once.
	if a := h.store.Actions[actionID]; a.Outcome != "unverified" {
		t.Fatalf("a panicked remediation must end with outcome unverified, got status %q outcome %q", a.Status, a.Outcome)
	}
	var panicked []map[string]any
	for _, e := range h.store.AuditEntries {
		if e.EventType == "remediation_panicked" {
			panicked = append(panicked, e.Detail)
		}
	}
	if len(panicked) != 1 {
		t.Fatalf("expected one remediation_panicked audit event, got %+v", h.store.AuditEntries)
	}
	if panicked[0]["action"] != analyze.ActionRestartPod || panicked[0]["error"] != "panic: boom" {
		t.Fatalf("remediation_panicked detail = %+v", panicked[0])
	}
	texts := h.slackTexts()
	if len(texts) != 2 { // the approval request, then the note
		t.Fatalf("expected the approval request and one note, got %d Slack messages: %q", len(texts), texts)
	}
	if !strings.Contains(texts[1], "internal error") {
		t.Fatalf("the note must say SAGE hit an internal error, got %q", texts[1])
	}
}

// The context handed to the store is what a restarted reconciler works from: it
// holds no NUL (Postgres JSONB refuses one), no more than 20 signals and no
// Signal.Raw over 2 KiB, and still round-trips.
func TestApproval_ParkedContextIsSanitisedAndBounded(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store, failIncidentCreates: 24}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	// The first 24 signals find the store failing, so they pile up pending and
	// the 25th correlates all of them into one incident.
	base := time.Now()
	for i := 0; i < 25; i++ {
		raw := strings.Repeat("é", 2000) // 4000 bytes, every rune two bytes wide
		if i == 0 {
			raw = "boom\x00 after-nul " + strings.Repeat("x", 5000)
		}
		h.r.OnSignal(context.Background(), signal.Signal{
			Source: signal.SourceK8sEvent, Type: "CrashLoop\x00Back", Namespace: "team-a", Kind: "Pod", Name: "web-1",
			Labels: map[string]string{"app": "wor\x00ker"}, Timestamp: base.Add(time.Duration(i) * time.Millisecond),
			GroupKey: "team-a/ReplicaSet/web", Raw: raw,
		})
	}
	h.r.OnDiagnosis(context.Background(), h.publisher.dispatchedID(), analyze.Diagnosis{
		FailureMode: "CrashLoopBackOff", RecommendedAction: analyze.ActionRestartPod, Confidence: 0.9,
		ActionParams: map[string]any{"note": "a\x00b", "n": float64(3)},
	})

	ctxJSON := spy.lastContext()
	if len(ctxJSON) == 0 {
		t.Fatal("nothing was parked")
	}
	if bytes.Contains(ctxJSON, []byte(`\u0000`)) || bytes.IndexByte(ctxJSON, 0) >= 0 {
		t.Fatalf("the parked context must hold no NUL: %s", ctxJSON[:200])
	}
	var parsed struct {
		Incident struct {
			Signals []struct {
				Raw    string
				Type   string
				Labels map[string]string
			}
		}
		Diagnosis analyze.Diagnosis
	}
	if err := json.Unmarshal(ctxJSON, &parsed); err != nil {
		t.Fatalf("the context must be valid JSON: %v", err)
	}
	sigs := parsed.Incident.Signals
	if len(sigs) != 20 {
		t.Fatalf("at most 20 signals are kept, got %d", len(sigs))
	}
	for i, s := range sigs {
		if len(s.Raw) > 2048 || !utf8.ValidString(s.Raw) {
			t.Fatalf("signal %d Raw is %d bytes (valid UTF-8: %v), want at most 2048 and valid", i, len(s.Raw), utf8.ValidString(s.Raw))
		}
	}
	if !strings.HasPrefix(sigs[0].Raw, "boom after-nul xxx") {
		t.Errorf("the NUL must be dropped and the text kept: %q", sigs[0].Raw[:20])
	}
	if sigs[0].Type != "CrashLoopBack" || sigs[0].Labels["app"] != "worker" {
		t.Errorf("NULs must be stripped from every string: type=%q labels=%v", sigs[0].Type, sigs[0].Labels)
	}
	if parsed.Diagnosis.ActionParams["note"] != "ab" || parsed.Diagnosis.ActionParams["n"] != float64(3) {
		t.Errorf("action params must lose the NUL and keep numbers, got %v", parsed.Diagnosis.ActionParams)
	}
	// It parked, so a click can decide it.
	var actionID string
	for id := range h.store.Actions {
		actionID = id
	}
	if out := h.decide(actionID, "alice", "approved"); out.Kind != slackapproval.OutcomeDecided {
		t.Fatalf("outcome = %+v", out)
	}
	if got := h.executed(); got != 1 {
		t.Errorf("the sanitised approval must still run, got %d", got)
	}
}

func signedInteraction(t *testing.T, secret, buttonID, actionID, user string) *http.Request {
	t.Helper()
	form := url.Values{}
	form.Set("payload", fmt.Sprintf(`{"actions":[{"action_id":%q,"value":%q}],"user":{"username":%q}}`, buttonID, actionID, user))
	body := form.Encode()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("v0:%s:%s", ts, body)))
	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

// The whole path: a manual-mode approval request, then a signed Slack
// interaction through the real handler wired to the reconciler.
func TestApproval_SlackApproveThroughTheHandlerRunsTheAction(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	handler := h.slack.InteractionHandler(h.r)
	rec := httptest.NewRecorder()
	handler(rec, signedInteraction(t, "signing-secret", "approve", actionID, "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("handler returned %d: %s", rec.Code, rec.Body.String())
	}

	// The remediation runs on the reconciler's goroutine; its last step is the
	// outcome notification, so wait for that (approval request + outcome).
	deadline := time.Now().Add(5 * time.Second)
	for len(h.slackTexts()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the outcome notification, Slack saw %v", h.slackTexts())
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.r.Wait()

	if got := h.executed(); got != 1 {
		t.Fatalf("Approve in Slack must run the action once, got %d remediator calls", got)
	}
	detail, err := h.store.IncidentDetail(context.Background(), incidentID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State != store.StateResolved {
		t.Fatalf("incident state = %q, want %q", detail.State, store.StateResolved)
	}
	if len(detail.Approvals) != 1 || detail.Approvals[0].DecidedBy != "alice" || detail.Approvals[0].Decision != "approved" {
		t.Fatalf("approval not recorded as alice/approved: %+v", detail.Approvals)
	}
}

func TestApproval_SlackDenyThroughTheHandlerNeverRuns(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	handler := h.slack.InteractionHandler(h.r)
	rec := httptest.NewRecorder()
	handler(rec, signedInteraction(t, "signing-secret", "deny", actionID, "bob"))
	if rec.Code != http.StatusOK {
		t.Fatalf("handler returned %d: %s", rec.Code, rec.Body.String())
	}

	// Deny is settled inside the request, so the audit is already there.
	detail, err := h.store.IncidentDetail(context.Background(), incidentID)
	if err != nil {
		t.Fatal(err)
	}
	var audited bool
	for _, e := range detail.AuditEvents {
		audited = audited || e.EventType == "approval_denied"
	}
	if !audited {
		t.Fatal("expected an approval_denied audit event")
	}
	h.r.Wait()
	if got := h.executed(); got != 0 {
		t.Fatalf("Deny in Slack must never run the action, got %d remediator calls", got)
	}
}

// Approve then Deny through the real handler: 200 both times, one execution, and
// the Deny answer tells the second person they were late.
func TestApproval_SlackApproveThenDenyThroughTheHandlerRunsOnceAndNeverAuditsADenial(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	handler := h.slack.InteractionHandler(h.r)

	for _, click := range []struct{ button, user string }{{"approve", "alice"}, {"deny", "bob"}} {
		rec := httptest.NewRecorder()
		handler(rec, signedInteraction(t, "signing-secret", click.button, actionID, click.user))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: handler returned %d: %s", click.button, rec.Code, rec.Body.String())
		}
	}
	h.r.Wait()

	if got := h.executed(); got != 1 {
		t.Fatalf("expected one execution, got %d", got)
	}
	if got := h.auditCount("approval_denied"); got != 0 {
		t.Fatalf("expected no approval_denied audit, got %d", got)
	}
	if got := h.auditCount("approval_duplicate_ignored"); got != 1 {
		t.Fatalf("expected one approval_duplicate_ignored audit, got %d", got)
	}
}
