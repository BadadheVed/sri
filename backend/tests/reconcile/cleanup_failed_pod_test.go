// backend/tests/reconcile/cleanup_failed_pod_test.go
package reconcile_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/execute"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/store"
)

func evictedDiagnosis(action string) analyze.Diagnosis {
	return analyze.Diagnosis{FailureMode: "PodEvicted", RecommendedAction: action, Confidence: 0.9, Summary: "evicted"}
}

// evictedPod is a pod the kubelet evicted: Failed, owned by ReplicaSet web-abc.
func evictedPod(name, uid string) *corev1.Pod {
	yes := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "team-a", UID: types.UID(uid),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-1", Controller: &yes}},
		},
		Spec: corev1.PodSpec{NodeName: "node-7"},
		Status: corev1.PodStatus{
			Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory.",
		},
	}
}

// addPod puts pod in the harness cluster, as the backend's own client sees it.
func (h *policyHarness) addPod(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	if _, err := h.clientset.CoreV1().Pods(pod.Namespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// deletesOnCleanup makes the fake remediator delete the pod from the cluster
// when it is asked to, as the real executor does, and records how many
// failed_pod_evidence audits already existed at that moment.
func (h *policyHarness) deletesOnCleanup(t *testing.T) *[]int {
	t.Helper()
	var evidenceBefore []int
	h.restarter.onCleanup = func(ns, name string) {
		evidenceBefore = append(evidenceBefore, h.auditCount("failed_pod_evidence"))
		_ = h.clientset.CoreV1().Pods(ns).Delete(context.Background(), name, metav1.DeleteOptions{})
	}
	return &evidenceBefore
}

// diagnoseEvicted raises an incident for the pod (group is its ReplicaSet-style
// group key) with a PodEvicted signal, and delivers diag for it.
func (h *policyHarness) diagnoseEvicted(group, pod string, diag analyze.Diagnosis) string {
	h.seq++
	ctx := context.Background()
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: "PodEvicted",
		Namespace: "team-a", Kind: "Pod", Name: pod,
		Labels: map[string]string{"app": "worker"}, Timestamp: time.Now(),
		GroupKey: "team-a/ReplicaSet/" + group,
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

func (h *policyHarness) cleanedPods() []string {
	h.restarter.mu.Lock()
	defer h.restarter.mu.Unlock()
	return append([]string(nil), h.restarter.cleaned...)
}

func TestCleanupFailedPod_AutoModeDeletesQuietlyAndIsResolved(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	evidenceBefore := h.deletesOnCleanup(t)

	id := h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if got := h.cleanedPods(); len(got) != 1 || got[0] != "team-a/web-abc-1" {
		t.Fatalf("cleanup calls = %v, want exactly team-a/web-abc-1", got)
	}
	// Evidence first: the audit entry existed when the delete was dispatched.
	if len(*evidenceBefore) != 1 || (*evidenceBefore)[0] != 1 {
		t.Fatalf("failed_pod_evidence audits before the delete = %v, want [1]", *evidenceBefore)
	}
	ev := h.auditDetails("failed_pod_evidence")
	if len(ev) != 1 {
		t.Fatalf("failed_pod_evidence audits = %v", ev)
	}
	want := map[string]any{
		"pod": "web-abc-1", "reason": "Evicted", "message": "The node was low on resource: memory.",
		"phase": "Failed", "node": "node-7", "owner_kind": "ReplicaSet", "owner_name": "web-abc", "uid": "uid-1",
	}
	for k, v := range want {
		if ev[0][k] != v {
			t.Errorf("evidence[%s] = %v, want %v (detail %v)", k, ev[0][k], v, ev[0])
		}
	}
	if _, has := ev[0]["error"]; has {
		t.Errorf("a clean read has no error key: %v", ev[0])
	}

	a := h.store.Actions[soleActionID(t, h)]
	if a.RequiresApproval || a.Status != "verified" || a.Outcome != "resolved" {
		t.Errorf("action = %+v, want auto, verified, resolved", a)
	}
	if v := h.auditDetails("remediation_verified"); len(v) != 1 || v[0]["outcome"] != "resolved" {
		t.Errorf("remediation_verified audits = %v", v)
	}
	if texts := h.slackTexts(); len(texts) != 0 {
		t.Fatalf("a successful cleanup is hygiene and posts nothing to Slack, got %v", texts)
	}
	if h.r.PendingApprovals() != 0 {
		t.Error("nothing is ever parked for approval")
	}
	d, err := h.store.IncidentDetail(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != "resolved" {
		t.Errorf("incident state = %q, want resolved", d.State)
	}
}

func TestCleanupFailedPod_EvidenceTruncatesReasonAndMessageTo500(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	p := evictedPod("web-abc-1", "uid-1")
	p.Status.Reason = strings.Repeat("r", 800)
	p.Status.Message = strings.Repeat("m", 800) + "END"
	h.addPod(t, p)
	h.deletesOnCleanup(t)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	ev := h.auditDetails("failed_pod_evidence")
	if len(ev) != 1 {
		t.Fatalf("evidence audits = %v", ev)
	}
	for _, k := range []string{"reason", "message"} {
		s, _ := ev[0][k].(string)
		if n := len([]rune(s)); n != 500 {
			t.Errorf("%s has %d characters, want it cut to 500", k, n)
		}
		if strings.Contains(s, "END") {
			t.Errorf("%s was not cut", k)
		}
	}
}

// R2: in manual mode nothing runs and nothing is asked: the recommendation
// becomes the quiet no-action path with its own reason.
func TestCleanupFailedPod_ManualModeIsAQuietNoActionNeverAnApproval(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	h.deletesOnCleanup(t)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	audits := h.noActionAudits()
	if len(audits) != 1 || audits[0]["quiet"] != true || audits[0]["reason"] != "cleanup_needs_auto_mode" {
		t.Fatalf("diagnosis_no_action audits = %v, want one quiet entry with reason cleanup_needs_auto_mode", audits)
	}
	if audits[0]["failure_mode"] != "PodEvicted" {
		t.Errorf("audit = %v, want failure_mode PodEvicted", audits[0])
	}
	if texts := h.slackTexts(); len(texts) != 0 {
		t.Fatalf("manual mode must not post to Slack, got %v", texts)
	}
	if len(h.store.Actions) != 0 || h.r.PendingApprovals() != 0 || h.executed() != 0 {
		t.Fatalf("manual mode must run, record and park nothing: actions=%d pending=%d executed=%d",
			len(h.store.Actions), h.r.PendingApprovals(), h.executed())
	}
	if _, err := h.clientset.CoreV1().Pods("team-a").Get(context.Background(), "web-abc-1", metav1.GetOptions{}); err != nil {
		t.Errorf("the pod must be untouched: %v", err)
	}
}

// An unrecognised mode fails closed here too: the gate would ask, so cleanup
// does not run.
func TestCleanupFailedPod_AnUnrecognisedModeDoesNotRunIt(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New("Manual", 5, policy.RemediationActions())))
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if h.executed() != 0 || len(h.noActionAudits()) != 1 {
		t.Fatalf("executed=%d noAction=%v", h.executed(), h.noActionAudits())
	}
}

// R3: cleanup is hygiene, not a remediation attempt. Ten evicted pods of one
// ReplicaSet are all cleaned up with a cap of 2, each with its own audit
// entries, and a real remediation for the same group still has its full cap.
func TestCleanupFailedPod_IsExemptFromTheGroupCap(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 2, policy.RemediationActions())))
	h.deletesOnCleanup(t)

	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("web-abc-%d", i)
		h.addPod(t, evictedPod(name, fmt.Sprintf("uid-%d", i)))
		h.diagnoseEvicted("web-abc", name, evictedDiagnosis(analyze.ActionCleanupFailedPod))
	}

	if got := len(h.cleanedPods()); got != 10 {
		t.Fatalf("cleanups run = %d, want all 10", got)
	}
	if h.auditCount("remediation_suppressed") != 0 {
		t.Fatal("a cleanup must never be suppressed by the cap")
	}
	if got := h.auditCount("failed_pod_evidence"); got != 10 {
		t.Errorf("evidence audits = %d, want one per deletion (10)", got)
	}
	if got := h.auditCount("remediation_verified"); got != 10 {
		t.Errorf("remediation_verified audits = %d, want one per deletion (10)", got)
	}
	if len(h.store.Actions) != 10 {
		t.Errorf("action rows = %d, want one per deletion", len(h.store.Actions))
	}

	// The same group's real remediations still get their 2 attempts: the ten
	// cleanups used none of them.
	for i := 0; i < 3; i++ {
		h.diagnoseWith("web-abc", h.diagnosisFor(analyze.ActionRestartPod))
	}
	if got := h.auditCount("remediation_suppressed"); got != 1 {
		t.Errorf("suppressions after 3 restarts with cap 2 = %d, want exactly 1 (the third)", got)
	}
	restarts := 0
	h.restarter.mu.Lock()
	for _, c := range h.restarter.counts {
		restarts += c
	}
	h.restarter.mu.Unlock()
	if restarts != 2 {
		t.Errorf("restart_pod ran %d times, want 2 (the cap, untouched by cleanups)", restarts)
	}
}

// The other direction: a spent cap does not stop cleanup either.
func TestCleanupFailedPod_RunsEvenWhenTheGroupCapIsSpent(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, policy.RemediationActions())))
	h.deletesOnCleanup(t)
	h.diagnoseWith("web-abc", h.diagnosisFor(analyze.ActionRestartPod))
	h.diagnoseWith("web-abc", h.diagnosisFor(analyze.ActionRestartPod))
	if h.auditCount("remediation_suppressed") != 1 {
		t.Fatal("setup: the cap should be spent")
	}
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if got := h.cleanedPods(); len(got) != 1 {
		t.Fatalf("cleanup calls = %v, want 1", got)
	}
}

// The action-disabled check still applies, before anything else.
func TestCleanupFailedPod_DisabledInSettingsIsRefusedWithANote(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			h.r.SetPolicySource(policy.NewHolder(policy.New(mode, 5, []string{analyze.ActionRestartPod})))
			h.addPod(t, evictedPod("web-abc-1", "uid-1"))

			h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

			if got := h.auditCount("action_disabled"); got != 1 {
				t.Fatalf("action_disabled audits = %d, want 1", got)
			}
			if h.executed() != 0 || len(h.store.Actions) != 0 || len(h.noActionAudits()) != 0 {
				t.Fatalf("a disabled action runs and records nothing: executed=%d actions=%d", h.executed(), len(h.store.Actions))
			}
		})
	}
}

// Params: none. Anything else is refused before the gate like any other action.
func TestCleanupFailedPod_AnyParamsAreRejectedBeforeAnythingRuns(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	d := evictedDiagnosis(analyze.ActionCleanupFailedPod)
	d.ActionParams = map[string]any{"pod": "kube-apiserver-node-1"}

	h.diagnoseEvicted("web-abc", "web-abc-1", d)

	if got := h.auditCount("action_rejected_invalid_params"); got != 1 {
		t.Fatalf("action_rejected_invalid_params audits = %d, want 1", got)
	}
	if h.executed() != 0 || len(h.store.Actions) != 0 {
		t.Fatalf("nothing may run: executed=%d actions=%d", h.executed(), len(h.store.Actions))
	}
}

// R4: only for a Pod incident whose failure mode is PodEvicted.
func TestCleanupFailedPod_IsRefusedForEveryOtherModeAndKind(t *testing.T) {
	t.Run("Job incident", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		d := evictedDiagnosis(analyze.ActionCleanupFailedPod)
		h.diagnoseJob(d)
		assertNotApplicable(t, h, analyze.ActionCleanupFailedPod, "Job")
	})
	for _, mode := range []string{"CrashLoopBackOff", "ProbeFailure", "ImagePullError", "SchedulingFailed", "JobFailed", ""} {
		t.Run("failure mode "+mode, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			h.addPod(t, evictedPod("web-1", "uid-1"))
			h.deletesOnCleanup(t)
			d := evictedDiagnosis(analyze.ActionCleanupFailedPod)
			d.FailureMode = mode
			h.diagnoseWith("g1", d)
			assertNotApplicable(t, h, analyze.ActionCleanupFailedPod, "Pod")
		})
	}
	// A PodEvicted diagnosis for an incident that never saw an eviction signal
	// (a forged or misrouted callback) is refused too.
	t.Run("no eviction signal on the incident", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		h.diagnoseWith("g1", evictedDiagnosis(analyze.ActionCleanupFailedPod))
		assertNotApplicable(t, h, analyze.ActionCleanupFailedPod, "Pod")
	})
}

// PodEvicted is decided by a rule: it may only ever produce cleanup_failed_pod
// or none, so every other action is refused for it.
func TestCleanupFailedPod_EveryOtherActionIsRefusedForAnEvictedPod(t *testing.T) {
	h0 := newPolicyHarness(t, gate.ModeAuto)
	for _, spec := range analyze.Catalog() {
		if spec.Name == analyze.ActionCleanupFailedPod || spec.TargetsJob {
			continue // suspend_cronjob is already refused by the Kind check, see below
		}
		t.Run(spec.Name, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			h.addPod(t, evictedPod("web-abc-1", "uid-1"))
			d := h0.diagnosisFor(spec.Name)
			d.FailureMode = "PodEvicted"
			h.diagnoseEvicted("web-abc", "web-abc-1", d)
			assertNotApplicable(t, h, spec.Name, "Pod")
		})
	}
	t.Run("suspend_cronjob", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionSuspendCronJob))
		assertNotApplicable(t, h, analyze.ActionSuspendCronJob, "Pod")
	})
	// Also when ai/ labelled it something else but the incident saw an eviction.
	t.Run("mislabelled diagnosis on an evicted incident", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		d := h.diagnosisFor(analyze.ActionRestartPod) // CrashLoopBackOff
		h.diagnoseEvicted("web-abc", "web-abc-1", d)
		assertNotApplicable(t, h, analyze.ActionRestartPod, "Pod")
	})
	// A refusal does not use up the group cap.
	t.Run("a refusal records no attempt", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, policy.RemediationActions())))
		d := h0.diagnosisFor(analyze.ActionRestartPod)
		d.FailureMode = "PodEvicted"
		h.diagnoseEvicted("web-abc", "web-abc-1", d)
		h.diagnoseWith("web-abc", h.diagnosisFor(analyze.ActionRestartPod))
		if h.auditCount("remediation_suppressed") != 0 || h.executed() != 1 {
			t.Fatalf("suppressed=%d executed=%d, want the refused restart to cost no attempt", h.auditCount("remediation_suppressed"), h.executed())
		}
	})
}

// The evidence could not be read: it is still audited, with the error, and
// nothing is deleted. The failure note is the normal one.
func TestCleanupFailedPod_UnreadablePodIsAuditedAndNotDeleted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	h.clientset.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == "web-abc-1" {
			return true, nil, fmt.Errorf("apiserver unavailable")
		}
		return false, nil, nil
	})

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	ev := h.auditDetails("failed_pod_evidence")
	if len(ev) != 1 || !strings.Contains(fmt.Sprint(ev[0]["error"]), "apiserver unavailable") {
		t.Fatalf("evidence audits = %v, want one noting the read error", ev)
	}
	if h.executed() != 0 {
		t.Fatalf("an unread pod must not be deleted, got %d calls", h.executed())
	}
	a := h.store.Actions[soleActionID(t, h)]
	if a.Status != "failed" || a.Outcome != "not_executed" {
		t.Errorf("action = %+v, want failed / not_executed", a)
	}
	if texts := h.slackTexts(); len(texts) != 1 || !strings.Contains(texts[0], "NOT run") || !strings.Contains(texts[0], "cleanup_failed_pod") {
		t.Fatalf("want one failure note, got %v", texts)
	}
}

// assertQuietSkip checks the quiet no-action path for one skipped pod: the
// evidence audit, one quiet diagnosis_no_action with the reason, no Slack, no
// failure audit, no action row, nothing run.
func assertQuietSkip(t *testing.T, h *policyHarness, reason string) {
	t.Helper()
	if h.executed() != 0 {
		t.Fatalf("nothing may be evicted, got %d calls", h.executed())
	}
	if ev := h.auditDetails("failed_pod_evidence"); len(ev) != 1 {
		t.Fatalf("evidence audits = %v, want one", ev)
	}
	audits := h.noActionAudits()
	if len(audits) != 1 || audits[0]["quiet"] != true || audits[0]["reason"] != reason {
		t.Fatalf("diagnosis_no_action audits = %v, want one quiet entry with reason %s", audits, reason)
	}
	if texts := h.slackTexts(); len(texts) != 0 {
		t.Fatalf("a quiet skip posts nothing to Slack, got %v", texts)
	}
	if h.auditCount("remediation_failed") != 0 || h.auditCount("verification_failed") != 0 {
		t.Fatal("a quiet skip is not a failure")
	}
	if len(h.store.Actions) != 0 {
		t.Fatalf("no action row is created for a quiet skip, got %d", len(h.store.Actions))
	}
}

// The kubelet's Evicted event can arrive before the pod reaches Failed: it is
// audited and skipped quietly, never evicted, never a failure note.
func TestCleanupFailedPod_APodNotFailedYetIsAQuietSkip(t *testing.T) {
	for _, phase := range []corev1.PodPhase{corev1.PodRunning, corev1.PodPending, corev1.PodSucceeded} {
		t.Run(string(phase), func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			p := evictedPod("web-abc-1", "uid-1")
			p.Status.Phase = phase
			h.addPod(t, p)

			h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

			assertQuietSkip(t, h, "not_failed_yet")
			if ev := h.auditDetails("failed_pod_evidence"); ev[0]["phase"] != string(phase) {
				t.Errorf("evidence = %v, want the phase recorded", ev[0])
			}
		})
	}
}

// A bare Failed pod is never evicted (nothing would recreate it, and the
// evidence would be lost), and saying so once per pod is the noise PodEvicted's
// quiet path removed: a storm of them posts nothing.
func TestCleanupFailedPod_BareFailedPodsAreAQuietSkipEvenInAStorm(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.deletesOnCleanup(t)
	for i := 1; i <= 15; i++ {
		p := evictedPod(fmt.Sprintf("debug-%d", i), fmt.Sprintf("uid-%d", i))
		p.OwnerReferences = nil
		h.addPod(t, p)
		h.diagnoseEvicted("debug", p.Name, evictedDiagnosis(analyze.ActionCleanupFailedPod))
	}
	if h.executed() != 0 {
		t.Fatalf("no bare pod may be evicted, got %d calls", h.executed())
	}
	if texts := h.slackTexts(); len(texts) != 0 {
		t.Fatalf("15 bare pods posted %d Slack notes, want 0: %v", len(texts), texts)
	}
	if got := h.auditCount("remediation_failed"); got != 0 {
		t.Fatalf("remediation_failed audits = %d, want 0", got)
	}
	if len(h.store.Actions) != 0 {
		t.Errorf("action rows = %d, want none", len(h.store.Actions))
	}
	audits := h.noActionAudits()
	if len(audits) != 15 {
		t.Fatalf("quiet audits = %d, want 15", len(audits))
	}
	for _, a := range audits {
		if a["quiet"] != true || a["reason"] != "no_controller" {
			t.Errorf("audit = %v, want quiet with reason no_controller", a)
		}
	}
	if got := h.auditCount("failed_pod_evidence"); got != 15 {
		t.Errorf("evidence audits = %d, want one per pod", got)
	}
}

// A Failed controller-owned pod that is already being deleted is not evicted
// again: the poll for it to disappear decides, and it is never a failure note.
func TestCleanupFailedPod_APodAlreadyBeingDeletedIsWaitedForNotFailed(t *testing.T) {
	now := metav1.Now()
	t.Run("it disappears", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		p := evictedPod("web-abc-1", "uid-1")
		p.DeletionTimestamp = &now
		h.addPod(t, p)
		go func() {
			time.Sleep(50 * time.Millisecond)
			_ = h.clientset.CoreV1().Pods("team-a").Delete(context.Background(), "web-abc-1", metav1.DeleteOptions{})
		}()

		h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

		if h.executed() != 0 {
			t.Fatal("a pod already being deleted must not be evicted again")
		}
		if texts := h.slackTexts(); len(texts) != 0 {
			t.Fatalf("no Slack note, got %v", texts)
		}
		if a := h.store.Actions[soleActionID(t, h)]; a.Outcome != "resolved" {
			t.Errorf("action = %+v, want resolved", a)
		}
		if h.auditCount("remediation_failed") != 0 || h.auditCount("verification_failed") != 0 {
			t.Error("no failure audits")
		}
	})
	t.Run("it never disappears", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto)
		p := evictedPod("web-abc-1", "uid-1")
		p.DeletionTimestamp = &now
		h.addPod(t, p)

		h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

		if h.executed() != 0 {
			t.Fatal("must not be evicted")
		}
		if texts := h.slackTexts(); len(texts) != 0 {
			t.Fatalf("no Slack note, got %v", texts)
		}
		audits := h.noActionAudits()
		if len(audits) != 1 || audits[0]["quiet"] != true || audits[0]["reason"] != "still_terminating" {
			t.Fatalf("diagnosis_no_action audits = %v, want one quiet entry with reason still_terminating", audits)
		}
		if h.auditCount("remediation_failed") != 0 || h.auditCount("verification_failed") != 0 {
			t.Error("no failure audits")
		}
	})
}

// A pod that is already gone has nothing to delete or to read: it is audited
// with the error and counts as cleaned, quietly.
func TestCleanupFailedPod_APodAlreadyGoneIsAuditedAndResolvedQuietly(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	ev := h.auditDetails("failed_pod_evidence")
	if len(ev) != 1 || !strings.Contains(fmt.Sprint(ev[0]["error"]), "not found") {
		t.Fatalf("evidence audits = %v, want one noting the pod was not found", ev)
	}
	if h.executed() != 0 {
		t.Fatal("nothing to delete")
	}
	a := h.store.Actions[soleActionID(t, h)]
	if a.Outcome != "resolved" {
		t.Errorf("action = %+v, want resolved", a)
	}
	if len(h.slackTexts()) != 0 {
		t.Errorf("an already-gone pod is not worth a message, got %v", h.slackTexts())
	}
}

// The executor refuses (its own guards, or an API error): the normal failure note.
func TestCleanupFailedPod_ExecutorFailurePostsTheFailureNote(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	h.restarter.failWith = fmt.Errorf("cleanup failed pod: pod team-a/web-abc-1 has no controller <script>")

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	a := h.store.Actions[soleActionID(t, h)]
	if a.Status != "failed" || a.Outcome != "not_executed" {
		t.Errorf("action = %+v, want failed / not_executed", a)
	}
	if h.auditCount("remediation_failed") != 1 {
		t.Errorf("remediation_failed audits = %d", h.auditCount("remediation_failed"))
	}
	texts := h.slackTexts()
	if len(texts) != 1 || !strings.Contains(texts[0], "NOT run") || strings.Contains(texts[0], "<script>") {
		t.Fatalf("want one failure note with the error escaped, got %v", texts)
	}
}

// Verify = the pod is gone. A pod still there is a verification failure.
func TestCleanupFailedPod_APodStillThereIsUnverified(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1")) // the fake remediator deletes nothing

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if got := h.cleanedPods(); len(got) != 1 {
		t.Fatalf("cleanup calls = %v", got)
	}
	a := h.store.Actions[soleActionID(t, h)]
	if a.Status != "failed" || a.Outcome != "unverified" {
		t.Errorf("action = %+v, want failed / unverified", a)
	}
	if h.auditCount("verification_failed") != 1 || h.auditCount("remediation_verified") != 0 {
		t.Errorf("verification_failed=%d remediation_verified=%d", h.auditCount("verification_failed"), h.auditCount("remediation_verified"))
	}
	if texts := h.slackTexts(); len(texts) != 1 || !strings.Contains(texts[0], "is still there") || !strings.Contains(texts[0], "unverified") {
		t.Fatalf("want one failure note, got %v", texts)
	}
}

// A different pod under the same name (a new UID) means the dead one is gone.
func TestCleanupFailedPod_ADifferentUIDUnderTheNameCountsAsGone(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	h.restarter.onCleanup = func(ns, name string) {
		_ = h.clientset.CoreV1().Pods(ns).Delete(context.Background(), name, metav1.DeleteOptions{})
		_, err := h.clientset.CoreV1().Pods(ns).Create(context.Background(), evictedPod(name, "uid-2"), metav1.CreateOptions{})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			t.Error(err)
		}
	}

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if a := h.store.Actions[soleActionID(t, h)]; a.Outcome != "resolved" {
		t.Errorf("action = %+v, want resolved", a)
	}
}

// A backend with no cluster client cannot read the evidence, so it deletes
// nothing.
func TestCleanupFailedPod_WithoutAClusterClientNothingIsDeleted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r = reconcile.New(h.store, h.restarter, h.publisher, h.slack, nil, h.mode, 60*time.Second, 200*time.Millisecond)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if h.executed() != 0 {
		t.Fatal("no evidence, no delete")
	}
	if ev := h.auditDetails("failed_pod_evidence"); len(ev) != 1 || ev[0]["error"] == nil {
		t.Fatalf("evidence audits = %v, want one noting the error", ev)
	}
}

type failedPodAuditHook struct {
	*store.MemoryStore
	afterSave func() error
}

func (s failedPodAuditHook) WriteAudit(ctx context.Context, id, event string, detail map[string]any) error {
	err := s.MemoryStore.WriteAudit(ctx, id, event, detail)
	if err == nil && event == "failed_pod_evidence" {
		return s.afterSave()
	}
	return err
}

type refuseFailedPodAudit struct{ *store.MemoryStore }

func (s refuseFailedPodAudit) WriteAudit(ctx context.Context, id, event string, detail map[string]any) error {
	if event == "failed_pod_evidence" {
		return fmt.Errorf("audit unavailable")
	}
	return s.MemoryStore.WriteAudit(ctx, id, event, detail)
}

func TestCleanupFailedPod_PreservesPodWhenEvidenceAuditFails(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r = reconcile.New(refuseFailedPodAudit{h.store}, h.restarter, h.publisher, h.slack, h.clientset, h.mode, time.Minute, 200*time.Millisecond)
	h.addPod(t, evictedPod("web-abc-1", "uid-1"))
	h.deletesOnCleanup(t)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	if got := h.cleanedPods(); len(got) != 0 {
		t.Fatalf("cleanup calls = %v, want none after a failed evidence write", got)
	}
	if _, err := h.clientset.CoreV1().Pods("team-a").Get(context.Background(), "web-abc-1", metav1.GetOptions{}); err != nil {
		t.Fatalf("evidence pod missing: %v", err)
	}
	if a := h.store.Actions[soleActionID(t, h)]; a.Outcome != "not_executed" {
		t.Errorf("action = %+v, want not_executed", a)
	}
}

func TestCleanupFailedPod_PreservesReplacementThatAppearsAfterAudit(t *testing.T) {
	ctx := context.Background()
	h := newPolicyHarness(t, gate.ModeAuto)
	pods := h.clientset.CoreV1().Pods("team-a")
	h.addPod(t, evictedPod("web-abc-1", "old-uid"))
	swapped := failedPodAuditHook{h.store, func() error {
		if err := pods.Delete(ctx, "web-abc-1", metav1.DeleteOptions{}); err != nil {
			return err
		}
		_, err := pods.Create(ctx, evictedPod("web-abc-1", "new-uid"), metav1.CreateOptions{})
		return err
	}}
	h.r = reconcile.New(swapped, execute.NewExecutor(h.clientset), h.publisher, h.slack, h.clientset, h.mode, time.Minute, 200*time.Millisecond)

	h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(analyze.ActionCleanupFailedPod))

	replacement, err := pods.Get(ctx, "web-abc-1", metav1.GetOptions{})
	if err != nil || replacement.UID != "new-uid" {
		t.Fatalf("replacement = %v, err = %v", replacement, err)
	}
	for _, action := range h.clientset.Actions() {
		if action.GetResource().Resource == "pods" && action.GetSubresource() == "eviction" {
			t.Fatalf("replacement must not be evicted, got %v", action)
		}
	}
	if a := h.store.Actions[soleActionID(t, h)]; a.Outcome != "resolved" {
		t.Errorf("the original pod is gone, want resolved action, got %+v", a)
	}
}
