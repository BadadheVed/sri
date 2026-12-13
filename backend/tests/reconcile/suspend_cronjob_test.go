// backend/tests/reconcile/suspend_cronjob_test.go
package reconcile_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/signal"
)

// diagnoseJob raises a fresh JobFailed incident (Kind Job, a Job of the
// "nightly" CronJob) and delivers diag for it. It returns the incident ID.
func (h *policyHarness) diagnoseJob(diag analyze.Diagnosis) string {
	h.seq++
	ctx := context.Background()
	job := fmt.Sprintf("nightly-%d", h.seq)
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: "JobFailed",
		Namespace: "team-a", Kind: "Job", Name: job,
		Labels:    map[string]string{signal.LabelJobName: job, signal.LabelCronJobName: "nightly"},
		Timestamp: time.Now(), GroupKey: "team-a/CronJob/nightly",
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

func jobDiagnosis(action string) analyze.Diagnosis {
	return analyze.Diagnosis{FailureMode: "JobFailed", RecommendedAction: action, Confidence: 0.8}
}

// seedCronJob puts the "nightly" CronJob in the harness cluster, as the fake
// remediator leaves it (it does not patch anything itself).
func (h *policyHarness) seedCronJob(t *testing.T, suspended bool) {
	t.Helper()
	_, err := h.clientset.BatchV1().CronJobs("team-a").Create(context.Background(), &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "team-a"},
		Spec:       batchv1.CronJobSpec{Schedule: "0 2 * * *", Suspend: &suspended},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func (h *policyHarness) suspendCalls() []string {
	h.restarter.mu.Lock()
	defer h.restarter.mu.Unlock()
	return append([]string(nil), h.restarter.suspended...)
}

func (h *policyHarness) auditDetails(eventType string) []map[string]any {
	var out []map[string]any
	for _, e := range h.store.AuditEntries {
		if e.EventType == eventType {
			out = append(out, e.Detail)
		}
	}
	return out
}

func TestSuspendCronJob_AlwaysAsksOnSlackAndRunsNothingFirst(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))

			if got := h.executed(); got != 0 {
				t.Fatalf("suspend_cronjob must not run before a human approves, got %d calls", got)
			}
			a := h.store.Actions[soleActionID(t, h)]
			if !a.RequiresApproval || a.ApprovalReason != "approval_only" {
				t.Errorf("recorded action = %+v, want requires_approval with reason approval_only", a)
			}
			if texts := h.slackTexts(); len(texts) != 1 || !strings.Contains(texts[0], "Remediation approval needed") || !strings.Contains(texts[0], "suspend_cronjob") {
				t.Fatalf("want one approval request naming suspend_cronjob, got %v", texts)
			}
		})
	}
}

// Approved, it runs once on the incident's Job, is read back from the cluster
// and recorded as "contained", never "resolved", and the Slack note says it is
// not fixed and how to unsuspend.
func TestSuspendCronJob_ApprovedRunsOnceAndIsContainedNotResolved(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedCronJob(t, true)
	id := h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))
	actionID := soleActionID(t, h)

	h.decide(actionID, "alice", "approved")
	h.decide(actionID, "alice", "approved") // a double click

	calls := h.suspendCalls()
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "team-a/nightly-") {
		t.Fatalf("suspend calls = %v, want exactly one on the incident's Job", calls)
	}
	a := h.store.Actions[actionID]
	if a.Status != "verified" || a.Outcome != "contained" {
		t.Errorf("action = %+v, want verified with outcome contained", a)
	}
	verified := h.auditDetails("remediation_verified")
	if len(verified) != 1 || verified[0]["outcome"] != "contained" {
		t.Errorf("remediation_verified audits = %v, want one with outcome contained", verified)
	}
	detail, err := h.store.IncidentDetail(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State != "unresolved" {
		t.Errorf("incident state = %q, want unresolved: a suspended CronJob is not fixed", detail.State)
	}
	texts := h.slackTexts()
	last := texts[len(texts)-1]
	for _, want := range []string{"Outcome: contained", "contained but NOT fixed", "approved by alice",
		`kubectl patch cronjob nightly -n team-a -p '{\"spec\":{\"suspend\":false}}'`} {
		if !strings.Contains(last, want) {
			t.Errorf("outcome note missing %q: %s", want, last)
		}
	}
}

// A read-back that says it is not suspended is "unresolved"; one that fails is
// "unverified".
func TestSuspendCronJob_ReadBackDecidesTheOutcome(t *testing.T) {
	cases := map[string]struct {
		seed      bool
		suspended bool
		outcome   string
		status    string
	}{
		"read back not suspended": {seed: true, suspended: false, outcome: "unresolved", status: "verified"},
		"read back fails":         {seed: false, outcome: "unverified", status: "failed"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			if c.seed {
				h.seedCronJob(t, c.suspended)
			}
			h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))
			actionID := soleActionID(t, h)
			h.decide(actionID, "alice", "approved")

			if got := len(h.suspendCalls()); got != 1 {
				t.Fatalf("suspend calls = %d, want 1", got)
			}
			if a := h.store.Actions[actionID]; a.Outcome != c.outcome || a.Status != c.status {
				t.Errorf("action = %+v, want status %s outcome %s", a, c.status, c.outcome)
			}
			// The patch did run, so whatever the read-back said the human is told
			// how to undo it.
			texts := h.slackTexts()
			last := texts[len(texts)-1]
			if !strings.Contains(last, `kubectl patch cronjob nightly -n team-a -p '{\"spec\":{\"suspend\":false}}'`) {
				t.Errorf("the %s note must carry the unsuspend command: %s", c.outcome, last)
			}
		})
	}
}

// suspend_cronjob takes no params: anything else is rejected before the gate,
// like a bad scale value, and nothing is recorded or parked.
func TestSuspendCronJob_AnyParamsAreRejectedBeforeTheGate(t *testing.T) {
	for name, params := range map[string]map[string]any{
		"a cronjob name": {"cronjob": "other"},
		"a namespace":    {"namespace": "kube-system"},
		"anything":       {"x": float64(1)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			d := jobDiagnosis(analyze.ActionSuspendCronJob)
			d.ActionParams = params
			h.diagnoseJob(d)

			if len(h.store.Actions) != 0 || h.r.PendingApprovals() != 0 || h.executed() != 0 {
				t.Fatalf("rejected params must record, park and run nothing: actions=%d pending=%d executed=%d",
					len(h.store.Actions), h.r.PendingApprovals(), h.executed())
			}
			if got := h.auditCount("action_rejected_invalid_params"); got != 1 {
				t.Errorf("want one action_rejected_invalid_params audit, got %d", got)
			}
			if texts := h.slackTexts(); len(texts) != 1 || !strings.Contains(texts[0], "invalid params") {
				t.Errorf("want one Slack escalation about invalid params, got %v", texts)
			}
		})
	}
}

// assertNotApplicable checks the refusal: one action_not_applicable audit naming
// the action and the incident kind, one Slack escalation, and nothing recorded,
// parked or run.
func assertNotApplicable(t *testing.T, h *policyHarness, action, kind string) {
	t.Helper()
	if len(h.store.Actions) != 0 || h.r.PendingApprovals() != 0 || h.executed() != 0 {
		t.Fatalf("a refused action must record, park and run nothing: actions=%d pending=%d executed=%d",
			len(h.store.Actions), h.r.PendingApprovals(), h.executed())
	}
	audits := h.auditDetails("action_not_applicable")
	if len(audits) != 1 || audits[0]["action"] != action || audits[0]["incident_kind"] != kind {
		t.Fatalf("action_not_applicable audits = %v, want one with action %s and incident_kind %s", audits, action, kind)
	}
	texts := h.slackTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], action) || !strings.Contains(texts[0], "does not apply") {
		t.Fatalf("want one Slack escalation naming %s, got %v", action, texts)
	}
}

// A Job incident is never sent a Pod or Deployment action: the executor would
// look for a Pod or Deployment named after the Job.
func TestApplicability_AJobIncidentRefusesPodAndDeploymentActions(t *testing.T) {
	h0 := newPolicyHarness(t, gate.ModeAuto)
	for _, action := range []string{
		analyze.ActionRestartPod, analyze.ActionScaleDeployment, analyze.ActionPatchResources,
		analyze.ActionRollbackDeployment, analyze.ActionRolloutRestart, analyze.ActionLoosenProbes,
	} {
		t.Run(action, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			d := h0.diagnosisFor(action)
			d.FailureMode = "JobFailed"
			h.diagnoseJob(d)
			assertNotApplicable(t, h, action, "Job")
		})
	}
}

// suspend_cronjob is never sent for anything but a Job incident.
func TestApplicability_APodIncidentRefusesSuspendCronJob(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnose("g1", analyze.ActionSuspendCronJob)
	assertNotApplicable(t, h, analyze.ActionSuspendCronJob, "Pod")
}

// The refusal comes before the attempt cap: with a cap of 1, a refused
// diagnosis does not use it up, so the next valid one on the same CronJob is
// still asked for.
func TestApplicability_ARefusalDoesNotUseTheAttemptCap(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, policy.RemediationActions())))

	h.diagnoseJob(jobDiagnosis(analyze.ActionRestartPod))
	h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))

	if got := h.auditCount("remediation_suppressed"); got != 0 {
		t.Fatalf("a refused action must not count against the cap, got %d suppressions", got)
	}
	if got := h.r.PendingApprovals(); got != 1 {
		t.Errorf("pending approvals = %d, want the valid suspend_cronjob to be asked for", got)
	}
}

// The approval request names the CronJob that would be paused, not only the
// Job the incident is about.
func TestSuspendCronJob_TheApprovalRequestNamesTheCronJob(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))
	texts := h.slackTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "suspend_cronjob — pauses CronJob team-a/nightly") {
		t.Fatalf("want the approval request to name the CronJob, got %v", texts)
	}
}

// A refusal by the executor ran nothing, so it carries no unsuspend command.
func TestSuspendCronJob_ARefusalCarriesNoUnsuspendCommand(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.restarter.failWith = errors.New("suspend cronjob: guard refused; needs a human")
	h.diagnoseJob(jobDiagnosis(analyze.ActionSuspendCronJob))
	h.decide(soleActionID(t, h), "alice", "approved")
	texts := h.slackTexts()
	if last := texts[len(texts)-1]; strings.Contains(last, "kubectl patch cronjob") || !strings.Contains(last, "NOT run") {
		t.Errorf("a refused suspend must say it was not run and give no unsuspend command: %s", last)
	}
}
