// backend/tests/reconcile/loosen_probes_test.go
package reconcile_test

import (
	"context"
	"math"
	"reflect"
	"strings"
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
)

// soleActionID is the ID of the one remediation action the harness recorded.
func soleActionID(t *testing.T, h *policyHarness) string {
	t.Helper()
	if len(h.store.Actions) != 1 {
		t.Fatalf("want exactly one recorded action, got %d", len(h.store.Actions))
	}
	for id := range h.store.Actions {
		return id
	}
	return ""
}

func (h *policyHarness) loosenCalls() []loosenCall {
	h.restarter.mu.Lock()
	defer h.restarter.mu.Unlock()
	return append([]loosenCall(nil), h.restarter.loosened...)
}

func TestLoosenProbes_AutoModeAsksOnSlackAndRunsNothing(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	h.diagnose("g1", analyze.ActionLoosenProbes)

	if got := h.executed(); got != 0 {
		t.Fatalf("auto mode must not run loosen_probes before a human approves, got %d remediator calls", got)
	}
	a := h.store.Actions[soleActionID(t, h)]
	if !a.RequiresApproval || a.ApprovalReason != "approval_only" || a.Status == "executed" || a.Status == "verified" {
		t.Errorf("recorded action = %+v, want requires_approval, reason approval_only, not executed", a)
	}
	texts := h.slackTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "Remediation approval needed") || !strings.Contains(texts[0], "loosen_probes (probe=liveness, timeout_seconds=10)") {
		t.Fatalf("want one approval request that shows the proposed change, got %v", texts)
	}
	if got := h.r.PendingApprovals(); got != 1 {
		t.Errorf("pending approvals = %d, want 1", got)
	}
}

func TestLoosenProbes_ApproveRunsItOnceWithTheProposedChangeAndVerifiesIt(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnoseWith("g1", analyze.Diagnosis{
		FailureMode: "ProbeFailure", RecommendedAction: analyze.ActionLoosenProbes, Confidence: 0.8,
		// JSON numbers arrive as float64.
		ActionParams: map[string]any{"probe": "readiness", "timeout_seconds": float64(10), "failure_threshold": float64(6)},
	})
	actionID := soleActionID(t, h)

	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")
	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved") // a double click

	if got := h.executed(); got != 1 {
		t.Fatalf("an approved loosen_probes must run exactly once, got %d remediator calls", got)
	}
	calls := h.loosenCalls()
	if len(calls) != 1 || calls[0].Namespace != "team-a" || !strings.HasPrefix(calls[0].Pod, "g1-") || calls[0].Probe != "readiness" ||
		!reflect.DeepEqual(calls[0].Changes, map[string]int32{"timeout_seconds": 10, "failure_threshold": 6}) {
		t.Fatalf("loosen calls = %+v, want one readiness call with timeout 10 and threshold 6 on the incident's pod", calls)
	}
	a := h.store.Actions[actionID]
	if a.Status != "verified" || a.Outcome != "resolved" {
		t.Errorf("approved run must be verified by the Deployment rollout check: %+v", a)
	}
	texts := h.slackTexts()
	if len(texts) < 2 || !strings.Contains(texts[1], "approved by alice") {
		t.Errorf("want an outcome note naming the approver, got %v", texts)
	}
}

func TestLoosenProbes_DenyNeverRunsIt(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnose("g1", analyze.ActionLoosenProbes)

	h.r.ResumeAfterDecision(ctx, soleActionID(t, h), "bob", "denied")

	if got := h.executed(); got != 0 {
		t.Fatalf("a denied loosen_probes must never run, got %d remediator calls", got)
	}
	if got := h.auditCount("approval_denied"); got != 1 {
		t.Errorf("want one approval_denied audit event, got %d", got)
	}
}

func TestLoosenProbes_ManualModeAsksToo(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.diagnose("g1", analyze.ActionLoosenProbes)
	if got := h.executed(); got != 0 {
		t.Fatalf("manual mode must not run it, got %d", got)
	}
	if got := h.r.PendingApprovals(); got != 1 {
		t.Errorf("pending approvals = %d, want 1", got)
	}
}

// Approving after an admin switched the action off still runs nothing.
func TestLoosenProbes_ApproveAfterItWasDisabledDoesNotRun(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeAuto)
	holder := policy.NewHolder(policy.New(gate.ModeAuto, 5, policy.RemediationActions()))
	h.r.SetPolicySource(holder)
	h.diagnose("g1", analyze.ActionLoosenProbes)
	actionID := soleActionID(t, h)

	holder.Set(policy.New(gate.ModeAuto, 5, []string{analyze.ActionRestartPod}))
	h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")

	if got := h.executed(); got != 0 {
		t.Fatalf("a disabled action must not run even when approved, got %d", got)
	}
}

// A malformed parameter aborts the whole action after approval, like the other
// actions: nothing runs, nothing is marked executed.
func TestLoosenProbes_MalformedParamsAbortWithoutExecuting(t *testing.T) {
	cases := map[string]map[string]any{
		"no params":                {},
		"nil params":               nil,
		"probe missing":            {"timeout_seconds": float64(5)},
		"probe not a string":       {"probe": float64(1), "timeout_seconds": float64(5)},
		"probe is null":            {"probe": nil, "timeout_seconds": float64(5)},
		"no timing field":          {"probe": "liveness"},
		"timeout is a string":      {"probe": "liveness", "timeout_seconds": "5"},
		"timeout is null":          {"probe": "liveness", "timeout_seconds": nil},
		"timeout is a bool":        {"probe": "liveness", "timeout_seconds": true},
		"timeout is fractional":    {"probe": "liveness", "timeout_seconds": 2.5},
		"timeout overflows int32":  {"probe": "liveness", "timeout_seconds": float64(math.MaxInt32) + 2},
		"timeout wraps to a value": {"probe": "liveness", "timeout_seconds": float64(1<<32 + 5)},
		"good field and bad field": {"probe": "liveness", "timeout_seconds": float64(5), "period_seconds": "x"},
	}
	for name, params := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h := newPolicyHarness(t, gate.ModeAuto)
			h.diagnoseWith("g1", analyze.Diagnosis{FailureMode: "ProbeFailure", RecommendedAction: analyze.ActionLoosenProbes, Confidence: 0.8, ActionParams: params})
			actionID := soleActionID(t, h)

			h.r.ResumeAfterDecision(ctx, actionID, "alice", "approved")

			if got := h.executed(); got != 0 {
				t.Fatalf("malformed params must not reach the remediator, got %d calls: %+v", got, h.loosenCalls())
			}
			if a := h.store.Actions[actionID]; a.Status == "executed" || a.Status == "verified" {
				t.Errorf("action must not be marked executed, status %q", a.Status)
			}
		})
	}
}
