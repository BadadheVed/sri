// backend/tests/reconcile/scale_params_test.go
package reconcile_test

import (
	"strings"
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
)

func scaleDiagnosis(h *policyHarness, replicas any) analyze.Diagnosis {
	d := h.diagnosisFor(analyze.ActionScaleDeployment)
	d.ActionParams = map[string]any{"replicas": replicas}
	return d
}

// A scale_deployment diagnosis with a replica count outside 1..100 (or not a
// whole number) must not silently log and stop: it is audited, escalated on
// Slack, and nothing executes, in auto mode and in manual mode alike. Zero is
// the important one: scale-to-zero is a human decision, never an automatic one.
func TestScaleParams_InvalidReplicasAreRejectedAuditedAndEscalated(t *testing.T) {
	cases := map[string]any{
		"zero":              float64(0),
		"negative":          float64(-1),
		"above the max":     float64(101),
		"far above":         float64(1000),
		"absurdly large":    float64(1e10),
		"fractional":        float64(2.5),
		"a string":          "3",
		"a bool":            true,
		"missing (nil)":     nil,
		"an int past int32": int64(1) << 40,
	}
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		for name, replicas := range cases {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				h := newPolicyHarness(t, mode)
				id := h.diagnoseWith("g1", scaleDiagnosis(h, replicas))

				if got := h.executed(); got != 0 {
					t.Fatalf("an invalid replica count must never reach ScaleDeployment, got %d remediator calls (%+v)", got, h.restarter.scaled)
				}
				if len(h.store.Actions) != 0 {
					t.Fatalf("a rejected action must not create a remediation action row, got %d", len(h.store.Actions))
				}
				if got := h.r.PendingApprovals(); got != 0 {
					t.Fatalf("a rejected action must not park an approval, got %d", got)
				}

				var found bool
				for _, e := range h.store.AuditEntries {
					if e.EventType != "action_rejected_invalid_params" {
						continue
					}
					found = true
					if e.IncidentID != id {
						t.Errorf("audit event must reference incident %q, got %q", id, e.IncidentID)
					}
					if e.Detail["action"] != analyze.ActionScaleDeployment {
						t.Errorf("audit detail action = %v, want %s", e.Detail["action"], analyze.ActionScaleDeployment)
					}
					if reason, _ := e.Detail["reason"].(string); reason == "" {
						t.Errorf("audit detail needs a reason, got %v", e.Detail)
					}
					if _, ok := e.Detail["params"]; !ok {
						t.Errorf("audit detail needs the params, got %v", e.Detail)
					}
				}
				if !found {
					t.Fatalf("expected an action_rejected_invalid_params audit event, got %+v", h.store.AuditEntries)
				}

				texts := h.slackTexts()
				if len(texts) != 1 {
					t.Fatalf("expected exactly one Slack escalation, got %d: %v", len(texts), texts)
				}
				if !strings.Contains(texts[0], analyze.ActionScaleDeployment) || !strings.Contains(texts[0], "invalid") {
					t.Errorf("the Slack note must name the action and say its params were invalid, got: %s", texts[0])
				}
			})
		}
	}
}

// A rejected diagnosis is checked before recordRemediationAttempt, so it does
// not use up the group's cap: with a cap of 1, two invalid diagnoses followed
// by a valid one for the same group must still let the valid one run.
func TestScaleParams_RejectedDiagnosisDoesNotBurnTheAttemptCap(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, policy.RemediationActions())))

	h.diagnoseWith("grp", scaleDiagnosis(h, float64(0)))
	h.diagnoseWith("grp", scaleDiagnosis(h, float64(5000)))
	h.diagnoseWith("grp", scaleDiagnosis(h, float64(3)))

	if got := h.executed(); got != 1 {
		t.Fatalf("the valid diagnosis must still get the full cap after rejected ones, got %d executions", got)
	}
	if got := h.restarter.scaled["team-a/grp-3"]; got != 3 {
		t.Errorf("expected the valid scale to replicas=3, got scaled=%+v", h.restarter.scaled)
	}
	if got := h.auditCount("remediation_suppressed"); got != 0 {
		t.Fatalf("rejected diagnoses must not count towards the cap, got %d suppressions", got)
	}
	if got := h.auditCount("action_rejected_invalid_params"); got != 2 {
		t.Fatalf("expected two action_rejected_invalid_params events, got %d", got)
	}
}

// The valid range is 1..100 inclusive, whole numbers only.
func TestScaleParams_BoundaryValuesStillExecuteInAutoMode(t *testing.T) {
	for _, replicas := range []float64{1, 100} {
		h := newPolicyHarness(t, gate.ModeAuto)
		h.diagnoseWith("g1", scaleDiagnosis(h, replicas))
		if got := h.restarter.scaled["team-a/g1-1"]; got != int32(replicas) {
			t.Errorf("replicas %v should execute, got scaled=%+v", replicas, h.restarter.scaled)
		}
		if got := h.auditCount("action_rejected_invalid_params"); got != 0 {
			t.Errorf("replicas %v is valid, got %d rejections", replicas, got)
		}
	}
}
