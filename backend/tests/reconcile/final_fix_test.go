// backend/tests/reconcile/final_fix_test.go
package reconcile_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

func TestMain(m *testing.M) {
	// JobFailed storm control is on by default (30 minutes). Most tests raise
	// many JobFailed incidents for one CronJob on purpose, so the package runs
	// with it off; final_fix_test.go switches it on where it is the subject.
	reconcile.DefaultJobFailedDedupeWindow = 0
	m.Run()
}

// assertNotStuck fails when an incident is still "executing" or "awaiting
// approval": a terminal path that records no outcome leaves it open for good.
func assertNotStuck(t *testing.T, h *policyHarness, incidentID string) {
	t.Helper()
	switch st := stateOf(t, h, incidentID); st {
	case store.StateExecuting, store.StateAwaitingApproval:
		t.Fatalf("incident %s is stuck in %q", incidentID, st)
	}
}

func assertActionOutcome(t *testing.T, h *policyHarness, actionID, want string) {
	t.Helper()
	a, ok := h.store.Actions[actionID]
	if !ok {
		t.Fatalf("unknown action %s", actionID)
	}
	if a.Outcome != want || a.Status != "failed" {
		t.Fatalf("action status=%q outcome=%q, want failed / %q", a.Status, a.Outcome, want)
	}
}

// --- F1-I1: an approve that wins and is then refused is a terminal outcome ---

func TestDecide_ApprovedButDisabledRecordsNotExecutedAndSaysNothingRan(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	holder := policy.NewHolder(policy.New(gate.ModeManual, 5, policy.RemediationActions()))
	h.r.SetPolicySource(holder)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)
	holder.Set(policy.New(gate.ModeManual, 5, []string{analyze.ActionScaleDeployment}))

	out := h.decide(actionID, "alice", "approved")

	want := slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeSkipped, Decision: "approved", Reason: slackapproval.SkippedDisabled}
	if out != want {
		t.Fatalf("outcome = %+v, want %+v (not 'decided': nothing is running)", out, want)
	}
	assertActionOutcome(t, h, actionID, "not_executed")
	assertNotStuck(t, h, incidentID)
	if got := stateOf(t, h, incidentID); got != store.StateUnresolved {
		t.Errorf("state = %q, want %q", got, store.StateUnresolved)
	}
}

func TestDecide_ApprovedButContextCorruptRecordsNotExecutedAndSaysNothingRan(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store, mangleContext: true}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	out := h.decide(actionID, "alice", "approved")

	want := slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeSkipped, Decision: "approved", Reason: slackapproval.SkippedContextCorrupt}
	if out != want {
		t.Fatalf("outcome = %+v, want %+v", out, want)
	}
	assertActionOutcome(t, h, actionID, "not_executed")
	assertNotStuck(t, h, incidentID)
}

// --- F1-I2: the record of a failed run is written on a context of its own ---

// ctxStrictStore refuses every write whose context is already done, as a real
// database driver does.
type ctxStrictStore struct{ *store.MemoryStore }

func (s ctxStrictStore) MarkFailed(ctx context.Context, id, outcome string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryStore.MarkFailed(ctx, id, outcome)
}
func (s ctxStrictStore) MarkExecuted(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryStore.MarkExecuted(ctx, id)
}
func (s ctxStrictStore) MarkVerified(ctx context.Context, id, outcome string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryStore.MarkVerified(ctx, id, outcome)
}
func (s ctxStrictStore) WriteAudit(ctx context.Context, incidentID, eventType string, detail map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.MemoryStore.WriteAudit(ctx, incidentID, eventType, detail)
}

// hangingRemediator blocks restart_pod until its context ends, like an MCP
// server that never answers.
type hangingRemediator struct{ *countingRestarter }

func (hangingRemediator) RestartPod(ctx context.Context, _, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestDecide_ARunThatHitsItsDeadlineIsStillRecordedAuditedAndToldAbout(t *testing.T) {
	old := reconcile.ApprovalExecuteTimeout
	reconcile.ApprovalExecuteTimeout = 80 * time.Millisecond
	t.Cleanup(func() { reconcile.ApprovalExecuteTimeout = old })

	h := newPolicyHarness(t, gate.ModeManual)
	h.r = reconcile.New(ctxStrictStore{h.store}, hangingRemediator{h.restarter}, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	h.decide(actionID, "alice", "approved")

	assertActionOutcome(t, h, actionID, "not_executed")
	assertNotStuck(t, h, incidentID)
	if got := h.auditCount("remediation_failed"); got != 1 {
		t.Fatalf("want one remediation_failed audit event, got %d", got)
	}
	if texts := h.slackTexts(); len(texts) != 2 || !strings.Contains(lastSlackText(t, h), "NOT run") {
		t.Fatalf("want the approval request plus a 'NOT run' note, got %q", texts)
	}
}

// --- F1-I3: approvals nobody can answer do not leave the incident waiting ---

func TestApproval_ParkFailureRecordsNotExecuted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	spy := &spyStore{MemoryStore: h.store, parkErr: errors.New("disk full")}
	h.r = reconcile.New(spy, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)

	incidentID := h.diagnose("g1", analyze.ActionRestartPod)

	assertActionOutcome(t, h, soleActionID(t, h), "not_executed")
	assertNotStuck(t, h, incidentID)
}

func TestApproval_PostFailureRecordsNotExecutedAndAudits(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.slackDown.Store(true)

	incidentID := h.diagnose("g1", analyze.ActionRestartPod)

	assertActionOutcome(t, h, soleActionID(t, h), "not_executed")
	assertNotStuck(t, h, incidentID)
	if got := h.auditCount("approval_post_failed"); got != 1 {
		t.Errorf("want one approval_post_failed audit event, got %d", got)
	}
}

func TestApproval_JanitorRecordsNotExecutedAndAuditsExpiredApproval(t *testing.T) {
	oldInterval := reconcile.ApprovalJanitorInterval
	reconcile.ApprovalJanitorInterval = 5 * time.Millisecond
	t.Cleanup(func() { reconcile.ApprovalJanitorInterval = oldInterval })

	h := newPolicyHarness(t, gate.ModeManual)
	h.r.SetApprovalTTL(time.Millisecond)
	incidentID, actionID := pendingApproval(t, h, "g1", analyze.ActionRestartPod)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.r.RunApprovalJanitor(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	for {
		p, err := h.store.GetApproval(ctx, actionID)
		if err != nil {
			t.Fatal(err)
		}
		if p.State == "expired" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("janitor did not expire the approval")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done

	assertActionOutcome(t, h, actionID, "not_executed")
	assertNotStuck(t, h, incidentID)
	var found bool
	for _, e := range h.store.AuditEntries {
		if e.EventType == "approval_expired" && e.Detail["action_id"] == actionID {
			found = true
			if e.IncidentID != incidentID {
				t.Errorf("approval_expired names incident %q, want %q", e.IncidentID, incidentID)
			}
		}
	}
	if !found {
		t.Fatal("expected an approval_expired audit event for the expired approval")
	}
}

// --- F1-I4: model text is escaped and bounded in every message ---

func TestSlackEscape_FailureModeIsEscapedInEveryMessage(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	d := h.diagnosisFor(analyze.ActionRestartPod)
	d.FailureMode = hostileText
	h.diagnoseWith("g1", d)
	h.decide(soleActionID(t, h), "alice", "approved")

	assertNoRawControlText(t, everySlackText(t, h))
}

func TestSlackEscape_AHugeFailureModeAndParamStillPostTheApproval(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	d := h.diagnosisFor(analyze.ActionLoosenProbes)
	d.FailureMode = strings.Repeat("F", 5000)
	d.ActionParams = map[string]any{"probe": "liveness", "timeout_seconds": float64(30), "note": strings.Repeat("N", 5000)}
	h.diagnoseWith("g1", d)

	if len(h.store.Actions) != 1 || len(h.slackTexts()) != 1 {
		t.Fatalf("the approval must be posted: %d actions, %d messages", len(h.store.Actions), len(h.slackTexts()))
	}
	if text := lastSlackText(t, h); len([]rune(text)) > 3000 {
		t.Errorf("approval text is %d characters, Slack refuses sections over 3000", len([]rune(text)))
	}
}

func TestOrphanedDiagnosis_NoteEscapesTheIncidentID(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	h.r.OnDiagnosis(context.Background(), "<!channel>-orphan", h.diagnosisFor(analyze.ActionRestartPod))

	for _, text := range everySlackText(t, h) {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("raw < or > in the orphan note: %s", text)
		}
	}
}

// --- F2-I1: only an incident with a PodEvicted signal may go quiet ---

func (h *policyHarness) diagnoseSignalType(signalType, group string, diag analyze.Diagnosis) string {
	h.seq++
	ctx := context.Background()
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: signalType,
		Namespace: "team-a", Kind: "Pod", Name: fmt.Sprintf("%s-%d", group, h.seq),
		Labels: map[string]string{"app": "worker"}, Timestamp: time.Now(),
		GroupKey: "team-a/ReplicaSet/" + group,
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

func TestReconciler_OnDiagnosis_QuietNoActionNeedsARealPodEvictedSignal(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	h.diagnoseSignalType("PodEvicted", "web", analyze.Diagnosis{FailureMode: "PodEvicted", RecommendedAction: analyze.ActionNone, Confidence: 0.9})

	if audits := h.noActionAudits(); len(audits) != 1 || audits[0]["quiet"] != true {
		t.Fatalf("an evicted pod's none must be audited as quiet, got %+v", audits)
	}
	if posts := h.slackTexts(); len(posts) != 0 {
		t.Fatalf("a quiet no-action must not post, got %d: %v", len(posts), posts)
	}
}

// A model that was talked into answering "PodEvicted" / "none" for a crash
// looping pod must not silence the escalation.
func TestReconciler_OnDiagnosis_ModelSaidPodEvictedForACrashLoopStillPostsToSlack(t *testing.T) {
	for _, mode := range []string{"PodEvicted", "none"} {
		t.Run(mode, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)

			h.diagnoseSignalType("CrashLoopBackOff", "web", analyze.Diagnosis{FailureMode: mode, RecommendedAction: analyze.ActionNone, Confidence: 0.9})

			audits := h.noActionAudits()
			if len(audits) != 1 {
				t.Fatalf("want one diagnosis_no_action audit, got %+v", audits)
			}
			if _, quiet := audits[0]["quiet"]; quiet {
				t.Errorf("a crash loop must not be audited as quiet: %+v", audits[0])
			}
			if posts := h.slackTexts(); len(posts) != 1 {
				t.Fatalf("the escalation must reach Slack, got %d messages", len(posts))
			}
		})
	}
}

// --- F2-I2: JobFailed storm control ---

func (h *policyHarness) jobFailed(group, job, cronJob string) {
	h.r.OnSignal(context.Background(), signal.Signal{
		Source: signal.SourceK8sEvent, Type: "JobFailed",
		Namespace: "team-a", Kind: "Job", Name: job,
		Labels:    map[string]string{signal.LabelJobName: job, signal.LabelCronJobName: cronJob},
		Timestamp: time.Now(), GroupKey: group,
	})
}

func (h *policyHarness) dispatches() int {
	h.publisher.mu.Lock()
	defer h.publisher.mu.Unlock()
	return h.publisher.calls
}

func TestJobFailed_SecondFailureOfTheSameCronJobWithinTheWindowIsDropped(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)

	h.jobFailed("team-a/CronJob/nightly", "nightly-1", "nightly")
	h.jobFailed("team-a/CronJob/nightly", "nightly-2", "nightly")

	if got := h.dispatches(); got != 1 {
		t.Fatalf("dispatches = %d, want 1 (the second run of the same CronJob is dropped)", got)
	}
	if got := len(h.store.AuditEntries); got != 0 {
		t.Errorf("a dropped signal must not write audit rows (noise), got %+v", h.store.AuditEntries)
	}
}

func TestJobFailed_ADifferentGroupIsAccepted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)

	h.jobFailed("team-a/CronJob/nightly", "nightly-1", "nightly")
	h.jobFailed("team-a/CronJob/other", "other-1", "other")

	if got := h.dispatches(); got != 2 {
		t.Fatalf("dispatches = %d, want 2", got)
	}
}

func TestJobFailed_IsAcceptedAgainOnceTheWindowHasPassed(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(60 * time.Millisecond)

	h.jobFailed("team-a/CronJob/nightly", "nightly-1", "nightly")
	time.Sleep(120 * time.Millisecond)
	h.jobFailed("team-a/CronJob/nightly", "nightly-2", "nightly")

	if got := h.dispatches(); got != 2 {
		t.Fatalf("dispatches = %d, want 2 (the window passed)", got)
	}
}

func TestJobFailed_AlreadySuspendedCronJobIsDropped(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)
	h.seedCronJob(t, true)

	h.jobFailed("team-a/CronJob/nightly", "nightly-1", "nightly")

	if got := h.dispatches(); got != 0 {
		t.Fatalf("dispatches = %d, want 0 (the owning CronJob is already suspended)", got)
	}
}

func TestJobFailed_UnsuspendedCronJobIsAccepted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)
	h.seedCronJob(t, false)

	h.jobFailed("team-a/CronJob/nightly", "nightly-1", "nightly")

	if got := h.dispatches(); got != 1 {
		t.Fatalf("dispatches = %d, want 1", got)
	}
}

func TestJobFailed_OtherSignalsAreNeverDeduplicated(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)

	h.diagnoseSignalType("CrashLoopBackOff", "web", analyze.Diagnosis{FailureMode: "CrashLoopBackOff", RecommendedAction: analyze.ActionNone})
	h.diagnoseSignalType("CrashLoopBackOff", "web", analyze.Diagnosis{FailureMode: "CrashLoopBackOff", RecommendedAction: analyze.ActionNone})

	if got := h.dispatches(); got != 2 {
		t.Fatalf("dispatches = %d, want 2", got)
	}
}

// The memory kept for this is bounded: a flood of distinct groups cannot grow it
// without limit.
func TestJobFailed_DedupeMemoryStaysBounded(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(time.Hour)

	for i := 0; i < reconcile.MaxJobFailedKeys+250; i++ {
		h.jobFailed(fmt.Sprintf("team-a/CronJob/cj-%d", i), fmt.Sprintf("cj-%d-1", i), fmt.Sprintf("cj-%d", i))
	}

	if got := h.r.JobFailedKeys(); got > reconcile.MaxJobFailedKeys {
		t.Fatalf("remembered %d groups, the cap is %d", got, reconcile.MaxJobFailedKeys)
	}
}

func TestJobFailed_EntriesOlderThanTheWindowArePruned(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetJobFailedDedupeWindow(40 * time.Millisecond)
	for i := 0; i < 20; i++ {
		h.jobFailed(fmt.Sprintf("team-a/CronJob/cj-%d", i), fmt.Sprintf("cj-%d-1", i), fmt.Sprintf("cj-%d", i))
	}
	time.Sleep(100 * time.Millisecond)

	h.jobFailed("team-a/CronJob/fresh", "fresh-1", "fresh")

	if got := h.r.JobFailedKeys(); got != 1 {
		t.Fatalf("remembered %d groups after the window passed, want only the fresh one", got)
	}
}
