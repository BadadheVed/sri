// backend/tests/reconcile/policy_test.go
package reconcile_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

// policyHarness wires a Reconciler to in-memory fakes plus an httptest Slack
// so a test can see exactly which notes were posted.
type policyHarness struct {
	r         *reconcile.Reconciler
	slack     *slackapproval.Client
	store     *store.MemoryStore
	restarter *countingRestarter
	publisher *fakePublisher

	slackMu     sync.Mutex
	slackBodies []string
	server      *httptest.Server
	seq         int

	clientset *fake.Clientset
	mode      gate.Mode
	// slackDown makes the fake chat.postMessage answer {"ok":false}.
	slackDown atomic.Bool
}

func newPolicyHarness(t *testing.T, mode gate.Mode) *policyHarness {
	t.Helper()
	h := &policyHarness{
		store:     store.NewMemoryStore(),
		restarter: newCountingRestarter(),
		publisher: &fakePublisher{},
		mode:      mode,
	}
	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		h.slackMu.Lock()
		h.slackBodies = append(h.slackBodies, string(body))
		h.slackMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if h.slackDown.Load() {
			w.Write([]byte(`{"ok":false,"error":"boom"}`))
			return
		}
		w.Write([]byte(`{"ok":true,"ts":"1"}`))
	}))
	t.Cleanup(h.server.Close)

	// Every restart_pod / deployment verification finds a ready pod, so an
	// executed remediation completes instead of waiting out verifyTimeout.
	ready := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ready", Namespace: "team-a", Labels: map[string]string{"app": "worker"}},
		Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
	// A rolled-out Deployment, so an executed Deployment-targeting action
	// (named by restarter.deploymentName below) verifies as resolved.
	worker := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "team-a"},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}
	clientset := fake.NewSimpleClientset(ready, worker)
	slackClient := slackapproval.NewClient("xoxb-test", "#sre", "signing-secret", h.server.Client())
	slackClient.APIBaseURL = h.server.URL
	h.restarter.deploymentName = "worker"

	h.slack = slackClient
	h.clientset = clientset
	h.r = h.newReconciler()
	return h
}

// newReconciler builds one more reconciler on the same store, Slack, remediator
// and cluster: what a restarted backend looks like.
func (h *policyHarness) newReconciler() *reconcile.Reconciler {
	return reconcile.New(h.store, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
}

// decide settles one click and waits for the remediation it may have started.
func (h *policyHarness) decide(actionID, by, decision string) slackapproval.DecisionOutcome {
	return h.decideOn(h.r, actionID, by, decision)
}

func (h *policyHarness) decideOn(r *reconcile.Reconciler, actionID, by, decision string) slackapproval.DecisionOutcome {
	return h.decideChoosing(r, actionID, by, decision, "")
}

// decideChoosing is decideOn with the dropdown value the click carried.
func (h *policyHarness) decideChoosing(r *reconcile.Reconciler, actionID, by, decision, chosen string) slackapproval.DecisionOutcome {
	out := r.Decide(context.Background(), actionID, by, decision, chosen)
	r.Wait()
	return out
}

func (h *policyHarness) slackTexts() []string {
	h.slackMu.Lock()
	defer h.slackMu.Unlock()
	return append([]string(nil), h.slackBodies...)
}

// diagnose raises a fresh incident in group (so each call is its own incident
// but shares the attempt counter with others in the same group) and delivers
// a diagnosis for it. It returns the incident ID.
func (h *policyHarness) diagnose(group, action string) string {
	return h.diagnoseWith(group, h.diagnosisFor(action))
}

// diagnoseWith is diagnose with an explicit diagnosis (e.g. odd action_params).
func (h *policyHarness) diagnoseWith(group string, diag analyze.Diagnosis) string {
	h.seq++
	ctx := context.Background()
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: "CrashLoopBackOff",
		Namespace: "team-a", Kind: "Pod", Name: fmt.Sprintf("%s-%d", group, h.seq),
		Labels: map[string]string{"app": "worker"}, Timestamp: time.Now(),
		GroupKey: "team-a/ReplicaSet/" + group,
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

func (h *policyHarness) diagnosisFor(action string) analyze.Diagnosis {
	d := analyze.Diagnosis{FailureMode: "CrashLoopBackOff", RecommendedAction: action, Confidence: 0.9}
	if action == analyze.ActionScaleDeployment {
		d.ActionParams = map[string]any{"replicas": float64(3)}
	}
	if action == analyze.ActionPatchResources {
		d.ActionParams = map[string]any{"memory_limit": "512Mi"}
	}
	if action == analyze.ActionLoosenProbes {
		d.ActionParams = map[string]any{"probe": "liveness", "timeout_seconds": float64(10)}
	}
	return d
}

// executed counts every Remediator call across every action.
func (h *policyHarness) executed() int {
	h.restarter.mu.Lock()
	defer h.restarter.mu.Unlock()
	n := 0
	for _, c := range h.restarter.counts {
		n += c
	}
	n += len(h.restarter.scaled) + len(h.restarter.patched) + len(h.restarter.loosened) + len(h.restarter.suspended) + len(h.restarter.pullSecrets) + len(h.restarter.cleaned)
	for _, c := range h.restarter.rolledBack {
		n += c
	}
	for _, c := range h.restarter.rolloutRestart {
		n += c
	}
	return n
}

func (h *policyHarness) auditCount(eventType string) int {
	n := 0
	for _, e := range h.store.AuditEntries {
		if e.EventType == eventType {
			n++
		}
	}
	return n
}

// allActions are the actions that run by themselves in auto mode. loosen_probes
// is left out on purpose: it always waits for a human (see loosen_probes_test.go).
var allActions = []string{
	analyze.ActionRestartPod, analyze.ActionScaleDeployment,
	analyze.ActionPatchResources, analyze.ActionRollbackDeployment,
	analyze.ActionRolloutRestart,
}

// Without SetPolicySource the constructor's mode, a cap of 5 and every
// catalog action apply: the behaviour before runtime policy existed.
func TestPolicy_NoSourceBehavesAsBefore(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	for i, action := range allActions {
		h.diagnose(fmt.Sprintf("g%d", i), action)
	}
	if got := h.executed(); got != len(allActions) {
		t.Fatalf("every catalog action must execute in auto mode with no policy source, got %d of %d", got, len(allActions))
	}
	if got := h.auditCount("action_disabled"); got != 0 {
		t.Fatalf("no action may be disabled without a policy source, got %d action_disabled events", got)
	}

	// Cap is still 5 per group.
	h2 := newPolicyHarness(t, gate.ModeAuto)
	for i := 0; i < 6; i++ {
		h2.diagnose("same", analyze.ActionRestartPod)
	}
	if got := h2.executed(); got != 5 {
		t.Fatalf("default cap must stay 5, got %d executions", got)
	}

	// Mode still comes from the constructor.
	h3 := newPolicyHarness(t, gate.ModeManual)
	h3.diagnose("g", analyze.ActionRestartPod)
	if got := h3.executed(); got != 0 {
		t.Fatalf("manual mode with no policy source must not execute, got %d", got)
	}
}

func TestPolicy_ModeFlipsBetweenDiagnoses(t *testing.T) {
	t.Run("manual to auto", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeAuto) // constructor mode must be ignored once a source is set
		holder := policy.NewHolder(policy.New(gate.ModeManual, 5, policy.RemediationActions()))
		h.r.SetPolicySource(holder)

		h.diagnose("g1", analyze.ActionRestartPod)
		if got := h.executed(); got != 0 {
			t.Fatalf("manual policy must not execute, got %d", got)
		}
		if len(h.store.Actions) != 1 {
			t.Fatalf("manual path must still record the action awaiting approval, got %d", len(h.store.Actions))
		}
		for _, a := range h.store.Actions {
			if !a.RequiresApproval {
				t.Error("manual policy must require approval")
			}
		}

		holder.Set(policy.New(gate.ModeAuto, 5, policy.RemediationActions()))
		h.diagnose("g2", analyze.ActionRestartPod)
		if got := h.executed(); got != 1 {
			t.Fatalf("after flipping to auto the next incident must execute, got %d", got)
		}
	})

	t.Run("auto to manual", func(t *testing.T) {
		h := newPolicyHarness(t, gate.ModeManual)
		holder := policy.NewHolder(policy.New(gate.ModeAuto, 5, policy.RemediationActions()))
		h.r.SetPolicySource(holder)

		h.diagnose("g1", analyze.ActionRestartPod)
		if got := h.executed(); got != 1 {
			t.Fatalf("auto policy must execute, got %d", got)
		}

		holder.Set(policy.New(gate.ModeManual, 5, policy.RemediationActions()))
		h.diagnose("g2", analyze.ActionRestartPod)
		if got := h.executed(); got != 1 {
			t.Fatalf("after flipping to manual the next incident must not execute, got %d total", got)
		}
	})
}

func TestPolicy_DisabledActionIsNotExecutedAndIsReported(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 5, []string{analyze.ActionRestartPod})))

	id := h.diagnose("g1", analyze.ActionScaleDeployment)

	if got := h.executed(); got != 0 {
		t.Fatalf("a disabled action must never execute, got %d remediator calls", got)
	}
	if len(h.store.Actions) != 0 {
		t.Fatalf("a disabled action must not create a remediation action row, got %d", len(h.store.Actions))
	}
	var found bool
	for _, e := range h.store.AuditEntries {
		if e.EventType != "action_disabled" {
			continue
		}
		found = true
		if e.IncidentID != id {
			t.Errorf("action_disabled must reference the incident %q, got %q", id, e.IncidentID)
		}
		if e.Detail["action"] != analyze.ActionScaleDeployment || e.Detail["reason"] != "disabled_in_settings" {
			t.Errorf("unexpected action_disabled detail: %v", e.Detail)
		}
	}
	if !found {
		t.Fatal("expected an action_disabled audit event")
	}

	texts := h.slackTexts()
	if len(texts) != 1 {
		t.Fatalf("expected exactly one Slack note, got %d: %v", len(texts), texts)
	}
	if !strings.Contains(texts[0], "disabled in Settings") || !strings.Contains(texts[0], analyze.ActionScaleDeployment) {
		t.Errorf("Slack note must say the action is disabled in Settings and name it, got: %s", texts[0])
	}
}

// Disabled actions must not burn the per-group cap: with MaxAuto 1, two
// disabled diagnoses followed by an enabled one must still let the enabled
// one run.
func TestPolicy_DisabledActionDoesNotBurnAttemptCap(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, []string{analyze.ActionRestartPod})))

	h.diagnose("grp", analyze.ActionScaleDeployment)
	h.diagnose("grp", analyze.ActionRollbackDeployment)
	h.diagnose("grp", analyze.ActionRestartPod)

	if got := h.executed(); got != 1 {
		t.Fatalf("the enabled action must still get the full cap after disabled ones, got %d executions", got)
	}
	if got := h.auditCount("remediation_suppressed"); got != 0 {
		t.Fatalf("disabled diagnoses must not count towards the cap, got %d suppressions", got)
	}
	if got := h.auditCount("action_disabled"); got != 2 {
		t.Fatalf("expected two action_disabled events, got %d", got)
	}
}

func TestPolicy_CapComesFromPolicy(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 1, policy.RemediationActions())))

	h.diagnose("grp", analyze.ActionRestartPod)
	h.diagnose("grp", analyze.ActionRestartPod)

	if got := h.executed(); got != 1 {
		t.Fatalf("MaxAuto 1 must allow exactly one automatic remediation, got %d", got)
	}
	var detail map[string]any
	for _, e := range h.store.AuditEntries {
		if e.EventType == "remediation_suppressed" {
			detail = e.Detail
		}
	}
	if detail == nil {
		t.Fatal("expected a remediation_suppressed audit event for the second attempt")
	}
	if detail["limit"] != 1 {
		t.Errorf("suppression audit must report the policy's limit, got %v", detail["limit"])
	}
}

type fixedSource struct{ p policy.Policy }

func (f fixedSource) Snapshot() policy.Policy { return f.p }

func TestPolicy_FailClosedSourceNeverExecutes(t *testing.T) {
	for name, src := range map[string]policy.Source{
		"FailClosed":  fixedSource{policy.FailClosed()},
		"zero Holder": &policy.Holder{},
	} {
		t.Run(name, func(t *testing.T) {
			// Constructor says auto; the source must win.
			h := newPolicyHarness(t, gate.ModeAuto)
			h.r.SetPolicySource(src)
			for i, action := range allActions {
				h.diagnose(fmt.Sprintf("g%d", i), action)
			}
			if got := h.executed(); got != 0 {
				t.Fatalf("a fail-closed policy must never execute, got %d remediator calls", got)
			}
			if len(h.store.Actions) != 0 {
				t.Fatalf("a fail-closed policy must not create action rows, got %d", len(h.store.Actions))
			}
			if got := h.auditCount("action_disabled"); got != len(allActions) {
				t.Fatalf("expected an action_disabled event per diagnosis, got %d of %d", got, len(allActions))
			}
		})
	}
}

func TestPolicy_RedeliveredDisabledDiagnosisDoesNotDoubleAudit(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.r.SetPolicySource(policy.NewHolder(policy.New(gate.ModeAuto, 5, nil)))

	id := h.diagnose("g1", analyze.ActionRestartPod)
	h.r.OnDiagnosis(context.Background(), id, h.diagnosisFor(analyze.ActionRestartPod)) // redelivery

	if got := h.auditCount("action_disabled"); got != 1 {
		t.Fatalf("redelivery must not double-audit, got %d action_disabled events", got)
	}
	if got := len(h.slackTexts()); got != 1 {
		t.Fatalf("redelivery must not double-post to Slack, got %d messages", got)
	}
}

// A policy swap while a diagnosis is mid-flight must not tear it: the
// snapshot is taken once, so enabling an action after the check cannot
// retroactively change what OnDiagnosis already decided.
func TestPolicy_OnDiagnosisReadsOneSnapshot(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	src := &countingSource{p: policy.New(gate.ModeAuto, 5, policy.RemediationActions())}
	h.r.SetPolicySource(src)

	h.diagnose("g1", analyze.ActionRestartPod)

	if got := src.calls(); got != 1 {
		t.Fatalf("OnDiagnosis must take exactly one policy snapshot, took %d", got)
	}
}

type countingSource struct {
	mu sync.Mutex
	n  int
	p  policy.Policy
}

func (c *countingSource) Snapshot() policy.Policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return c.p
}

func (c *countingSource) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
