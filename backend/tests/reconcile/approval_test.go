// backend/tests/reconcile/approval_test.go
package reconcile_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/reconcile"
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

func TestResumeAfterDecision_ApprovedRunsTheActionOnceAndVerifiesIt(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	if err := h.store.RecordApprovalDecision(ctx, actionID, "alice", "approved"); err != nil {
		t.Fatal(err)
	}
	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")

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
	texts := h.slackTexts()
	if len(texts) != 2 || !strings.Contains(texts[1], "resolved") {
		t.Fatalf("expected the approval request plus one outcome notification mentioning resolved, got %v", texts)
	}
}

// Approving does not spend another slot of the auto cap: it was counted when
// the request was created, so with MaxAuto 1 the approved action still runs.
func TestResumeAfterDecision_ApprovedDoesNotCountAgainstTheAutoCapAgain(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeManual, 1, policy.RemediationActions())))
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")

	if got := h.executed(); got != 1 {
		t.Fatalf("approval must not be suppressed by the cap it already counted against, got %d executions", got)
	}
	if got := h.auditCount("remediation_suppressed"); got != 0 {
		t.Fatalf("approval must not be suppressed, got %d remediation_suppressed events", got)
	}
}

func TestResumeAfterDecision_DoubleApprovalExecutesOnce(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	// A double click or a Slack retry delivers the same decision several times,
	// possibly at once.
	const clicks = 5
	var wg sync.WaitGroup
	for i := 0; i < clicks; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")
		}()
	}
	wg.Wait()

	if got := h.executed(); got != 1 {
		t.Fatalf("repeated approvals must execute at most once, got %d remediator calls", got)
	}
	if got := h.auditCount("approval_context_lost"); got != clicks-1 {
		t.Fatalf("the repeats find nothing pending and must say so, got %d approval_context_lost events", got)
	}
}

func TestResumeAfterDecision_DeniedNeverExecutesAndIsAudited(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.r.ResumeAfterDecision(ctx, actionID, "bob", "denied")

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

	// The request is settled: a later approval of the same action cannot revive it.
	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")
	if got := h.executed(); got != 0 {
		t.Fatalf("an approval after a denial must not execute, got %d remediator calls", got)
	}
}

func TestResumeAfterDecision_ApprovedAfterTheActionWasDisabledDoesNotExecute(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)
	holder := policy.NewHolder(policy.New(gate.ModeManual, 5, policy.RemediationActions()))
	h.r.SetPolicySource(holder)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	// The admin switches the action off while the request waits in Slack.
	holder.Set(policy.New(gate.ModeManual, 5, []string{analyze.ActionScaleDeployment}))
	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")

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

func TestResumeAfterDecision_ApprovedWithNoPendingEntryDoesNotExecute(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeManual)

	h.r.ResumeAfterDecision(ctx, "action-from-before-a-restart", "alice", "approved")

	if got := h.executed(); got != 0 {
		t.Fatalf("an approval SAGE has no context for must not execute, got %d remediator calls", got)
	}
	lost := auditDetail(h, "approval_context_lost")
	if len(lost) != 1 {
		t.Fatalf("expected one approval_context_lost audit event, got %d", len(lost))
	}
	if lost[0]["action_id"] != "action-from-before-a-restart" || lost[0]["decided_by"] != "alice" {
		t.Errorf("unexpected approval_context_lost detail: %v", lost[0])
	}
	texts := h.slackTexts()
	if len(texts) != 1 {
		t.Fatalf("expected exactly one Slack notification, got %d: %v", len(texts), texts)
	}
	if !strings.Contains(texts[0], "no longer has the incident context") || !strings.Contains(texts[0], "nothing was run") || !strings.Contains(texts[0], "re-trigger") {
		t.Errorf("Slack note must say the context is gone, that nothing ran and that the incident must be re-triggered, got: %s", texts[0])
	}
}

// A denial needs no context to be safe, so a denial for an unknown action is
// audited but does not post a "nothing was run, re-trigger" note.
func TestResumeAfterDecision_DeniedWithNoPendingEntryIsAuditedQuietly(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)

	h.r.ResumeAfterDecision(context.Background(), "unknown-action", "bob", "denied")

	if got := h.executed(); got != 0 {
		t.Fatalf("got %d remediator calls", got)
	}
	if got := h.auditCount("approval_denied"); got != 1 {
		t.Fatalf("expected one approval_denied audit event, got %d", got)
	}
	if got := len(h.slackTexts()); got != 0 {
		t.Fatalf("a denial must not post a Slack note, got %d", got)
	}
}

func TestResumeAfterDecision_ExpiredPendingEntryIsTreatedAsLost(t *testing.T) {
	old := reconcile.ApprovalContextTTL
	reconcile.ApprovalContextTTL = 20 * time.Millisecond
	t.Cleanup(func() { reconcile.ApprovalContextTTL = old })

	h := newPolicyHarness(t, gate.ModeManual)
	_, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	time.Sleep(60 * time.Millisecond)

	h.r.ResumeAfterDecision(context.Background(), actionID, "alice", "approved")

	if got := h.executed(); got != 0 {
		t.Fatalf("an approval older than the retention window must not execute, got %d remediator calls", got)
	}
	if got := h.auditCount("approval_context_lost"); got != 1 {
		t.Fatalf("expected one approval_context_lost audit event, got %d", got)
	}
}

// Expired entries are dropped when the map is touched, so abandoned requests
// cannot pile up: a new request prunes the old one without anyone resuming it.
func TestResumeAfterDecision_NewRequestPrunesExpiredEntries(t *testing.T) {
	old := reconcile.ApprovalContextTTL
	reconcile.ApprovalContextTTL = 20 * time.Millisecond
	t.Cleanup(func() { reconcile.ApprovalContextTTL = old })

	h := newPolicyHarness(t, gate.ModeManual)
	h.diagnose("g1", analyze.ActionRestartPod)
	if got := h.r.PendingApprovals(); got != 1 {
		t.Fatalf("expected one pending approval, got %d", got)
	}
	time.Sleep(60 * time.Millisecond)
	h.diagnose("g2", analyze.ActionRestartPod)

	if got := h.r.PendingApprovals(); got != 1 {
		t.Fatalf("the expired entry must have been dropped when the new one was stored, got %d pending", got)
	}
}

// Auto mode must not park anything: only approval requests wait in memory.
func TestResumeAfterDecision_AutoModeKeepsNothingPending(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnose("g1", analyze.ActionRestartPod)

	if got := h.executed(); got != 1 {
		t.Fatalf("auto mode must still execute, got %d", got)
	}
	if got := h.r.PendingApprovals(); got != 0 {
		t.Fatalf("auto mode must not hold pending approvals, got %d", got)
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
// interaction through the real handler wired to the reconciler. Before this
// change nothing ever ran after "Approve".
func TestApproval_SlackApproveThroughTheHandlerRunsTheAction(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	handler := h.slack.InteractionHandler(h.store, h.r.ResumeAfterDecision)
	rec := httptest.NewRecorder()
	handler(rec, signedInteraction(t, "signing-secret", "approve", actionID, "alice"))
	if rec.Code != http.StatusOK {
		t.Fatalf("handler returned %d: %s", rec.Code, rec.Body.String())
	}

	// The reconciler runs in the handler's background goroutine; its last step
	// is the outcome notification, so wait for that (approval request + outcome).
	deadline := time.Now().Add(5 * time.Second)
	for len(h.slackTexts()) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the outcome notification, Slack saw %v", h.slackTexts())
		}
		time.Sleep(10 * time.Millisecond)
	}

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

	handler := h.slack.InteractionHandler(h.store, h.r.ResumeAfterDecision)
	rec := httptest.NewRecorder()
	handler(rec, signedInteraction(t, "signing-secret", "deny", actionID, "bob"))
	if rec.Code != http.StatusOK {
		t.Fatalf("handler returned %d: %s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		detail, err := h.store.IncidentDetail(context.Background(), incidentID)
		if err != nil {
			t.Fatal(err)
		}
		var audited bool
		for _, e := range detail.AuditEvents {
			audited = audited || e.EventType == "approval_denied"
		}
		if audited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the approval_denied audit event")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.executed(); got != 0 {
		t.Fatalf("Deny in Slack must never run the action, got %d remediator calls", got)
	}
}
