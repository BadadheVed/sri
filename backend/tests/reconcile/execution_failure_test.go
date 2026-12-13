// backend/tests/reconcile/execution_failure_test.go
package reconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/execute"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/mcpexecute"
	"sre-platform/backend/internal/reconcile"
	"sre-platform/backend/internal/store"
)

// The executor ends every guard with "needs a human". Reconcile used to log
// that and stop: no audit row, no Slack note, and an action row with neither
// executed_at nor an outcome, so the incident read "executing" for good.

const refusal = "scale deployment: team-a/web runs 50 replicas, so one step may go down to at least 25 (half of current), not 10; needs a human"

func TestReconciler_UnconfirmedMCPMutationRecordsUnverified(t *testing.T) {
	for _, action := range []string{analyze.ActionRolloutRestart, analyze.ActionCleanupFailedPod} {
		t.Run(action, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			h.restarter.failWith = mcpexecute.ErrOutcomeUnconfirmed
			if action == analyze.ActionCleanupFailedPod {
				h.addPod(t, evictedPod("web-abc-1", "uid-1"))
				h.diagnoseEvicted("web-abc", "web-abc-1", evictedDiagnosis(action))
			} else {
				h.diagnose("g1", action)
			}
			_, row := onlyAction(t, h)
			if row.Outcome != "unverified" || row.ExecutedAt != nil || row.VerifiedAt != nil {
				t.Fatalf("unconfirmed action row = %+v", row)
			}
			note := lastSlackText(t, h)
			if !strings.Contains(note, "could not confirm a remediation outcome") || !strings.Contains(note, "may have run") || strings.Contains(note, "NOT run") {
				t.Fatalf("unconfirmed action note = %q", note)
			}
		})
	}
}

// onlyAction returns the single remediation action the harness's store holds.
func onlyAction(t *testing.T, h *policyHarness) (string, store.ActionRow) {
	t.Helper()
	if len(h.store.Actions) != 1 {
		t.Fatalf("expected exactly one remediation action, got %d", len(h.store.Actions))
	}
	for id := range h.store.Actions {
		detail, err := h.store.IncidentDetail(context.Background(), h.store.Actions[id].IncidentID)
		if err != nil {
			t.Fatal(err)
		}
		return id, detail.Actions[0]
	}
	return "", store.ActionRow{}
}

// lastSlackText is the text of the newest Slack message, decoded from the
// chat.postMessage body the fake Slack received (quotes in it are JSON-escaped
// in the raw body).
func lastSlackText(t *testing.T, h *policyHarness) string {
	t.Helper()
	texts := h.slackTexts()
	if len(texts) == 0 {
		t.Fatal("no Slack message was posted")
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(texts[len(texts)-1]), &payload); err != nil {
		t.Fatalf("Slack body is not JSON: %v", err)
	}
	return payload.Text
}

func stateOf(t *testing.T, h *policyHarness, incidentID string) string {
	t.Helper()
	detail, err := h.store.IncidentDetail(context.Background(), incidentID)
	if err != nil {
		t.Fatal(err)
	}
	return detail.State
}

// assertRefusalRecorded checks everything a refused action must leave behind.
func assertRefusalRecorded(t *testing.T, h *policyHarness, incidentID, wantApprovedBy string, wantError string, wantSlackNotes int) {
	t.Helper()

	events := auditDetail(h, "remediation_failed")
	if len(events) != 1 {
		t.Fatalf("expected one remediation_failed audit event, got %d (%+v)", len(events), h.store.AuditEntries)
	}
	if events[0]["action"] != analyze.ActionScaleDeployment {
		t.Errorf("audit action = %v, want %s", events[0]["action"], analyze.ActionScaleDeployment)
	}
	if got, _ := events[0]["error"].(string); got != wantError {
		t.Errorf("audit error = %q, want %q", got, wantError)
	}
	if events[0]["approved_by"] != wantApprovedBy {
		t.Errorf("audit approved_by = %v, want %q", events[0]["approved_by"], wantApprovedBy)
	}
	for _, e := range h.store.AuditEntries {
		if e.EventType == "remediation_failed" && e.IncidentID != incidentID {
			t.Errorf("remediation_failed must reference incident %q, got %q", incidentID, e.IncidentID)
		}
	}
	if got := h.auditCount("remediation_verified"); got != 0 {
		t.Errorf("a refused action must not be reported as verified, got %d remediation_verified events", got)
	}

	_, a := onlyAction(t, h)
	if a.Outcome != "not_executed" || a.Status != "failed" {
		t.Errorf("action status=%q outcome=%q, want failed / not_executed", a.Status, a.Outcome)
	}
	if a.ExecutedAt != nil {
		t.Errorf("a refused action never ran, so executed_at must stay unset, got %v", a.ExecutedAt)
	}
	if a.VerifiedAt != nil {
		t.Errorf("verified_at must stay unset, got %v", a.VerifiedAt)
	}
	if got := stateOf(t, h, incidentID); got != store.StateUnresolved {
		t.Errorf("incident state = %q, want %q (it must not read executing forever)", got, store.StateUnresolved)
	}

	texts := h.slackTexts()
	if len(texts) != wantSlackNotes {
		t.Fatalf("expected %d Slack messages, got %d: %v", wantSlackNotes, len(texts), texts)
	}
	note := lastSlackText(t, h)
	for _, want := range []string{analyze.ActionScaleDeployment, "replicas=10", "NOT run", wantError, "manual intervention is required", "not_executed"} {
		if !strings.Contains(note, want) {
			t.Errorf("the Slack note must contain %q, got: %s", want, note)
		}
	}
}

func TestExecutionFailure_AutoModeRefusalIsAuditedToldAndNotLeftExecuting(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.restarter.failWith = errors.New(refusal)

	id := h.diagnoseWith("web", scaleDiagnosis(h, float64(10)))

	assertRefusalRecorded(t, h, id, "", refusal, 1)
}

// The approver clicked Approve and the executor refused: they must hear it.
func TestExecutionFailure_ApprovalResumeRefusalIsAuditedToldAndNotLeftExecuting(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.restarter.failWith = errors.New(refusal)
	incidentID := h.diagnoseWith("web", scaleDiagnosis(h, float64(10)))
	var actionID string
	for id := range h.store.Actions {
		actionID = id
	}

	h.decide(actionID, "alice", "approved")

	// The approval request, then the failure note.
	assertRefusalRecorded(t, h, incidentID, "alice", refusal, 2)
}

// scaleAwareClientset bridges the fake clientset's missing scale subresource
// (the same gap tests/execute works around) so the real executor can read it.
func scaleAwareClientset(objects ...runtime.Object) *fake.Clientset {
	clientset := fake.NewSimpleClientset(objects...)
	deployments := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	clientset.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		get, ok := action.(k8stesting.GetAction)
		if !ok || get.GetSubresource() != "scale" {
			return false, nil, nil
		}
		obj, err := clientset.Tracker().Get(deployments, get.GetNamespace(), get.GetName())
		if err != nil {
			return true, nil, err
		}
		dep := obj.(*appsv1.Deployment)
		return true, &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Name: dep.Name, Namespace: dep.Namespace},
			Spec:       autoscalingv1.ScaleSpec{Replicas: *dep.Spec.Replicas},
		}, nil
	})
	return clientset
}

// The concrete case from the review: a 50-replica Deployment, the model asks
// for 10, reconcile accepts it (1..100) and the real executor refuses because
// one step may go down only to half of what runs now.
func TestExecutionFailure_RealExecutorRefusesScaleFrom50To10(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := context.Background()
			h := newPolicyHarness(t, mode)

			replicas := int32(50)
			depUID := types.UID("web-uid")
			clientset := scaleAwareClientset(
				&appsv1.Deployment{
					ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team-a", UID: depUID},
					Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
				},
				&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
					Name: "web-abc123", Namespace: "team-a",
					OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: depUID}},
				}},
				// The harness names the pod "<group>-<n>": group "web", first incident.
				&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
					Name: "web-1", Namespace: "team-a",
					OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "web-abc123"}},
				}},
			)
			h.r = reconcile.New(h.store, execute.NewExecutor(clientset), h.publisher, h.slack, clientset, mode, 60*time.Second, 200*time.Millisecond)

			incidentID := h.diagnoseWith("web", scaleDiagnosis(h, float64(10)))
			wantApprovedBy, wantNotes := "", 1
			if mode == gate.ModeManual {
				var actionID string
				for id := range h.store.Actions {
					actionID = id
				}
				h.decide(actionID, "alice", "approved")
				wantApprovedBy, wantNotes = "alice", 2
			}

			events := auditDetail(h, "remediation_failed")
			if len(events) != 1 {
				t.Fatalf("expected one remediation_failed audit event, got %+v", h.store.AuditEntries)
			}
			errText, _ := events[0]["error"].(string)
			if !strings.Contains(errText, "one step may go down to at least 25") || !strings.Contains(errText, "needs a human") {
				t.Fatalf("the audited error must be the executor's own sentence, got %q", errText)
			}
			assertRefusalRecorded(t, h, incidentID, wantApprovedBy, errText, wantNotes)

			dep, err := clientset.AppsV1().Deployments("team-a").Get(ctx, "web", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if *dep.Spec.Replicas != 50 {
				t.Fatalf("the refused scale must leave the Deployment at 50, got %d", *dep.Spec.Replicas)
			}
		})
	}
}

// The action ran and the rollout check itself failed (here: the Deployment it
// should watch is gone). That is not "resolved" and not "unresolved" either:
// nobody knows, so say so, keep executed_at, and stop showing "executing".
func TestExecutionFailure_VerificationErrorIsAuditedToldAndNotLeftExecuting(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			h.restarter.deploymentName = "vanished" // not in the clientset: the rollout check cannot read it

			incidentID := h.diagnose("g1", analyze.ActionRolloutRestart)
			wantApprovedBy, wantNotes := "", 1
			if mode == gate.ModeManual {
				var actionID string
				for id := range h.store.Actions {
					actionID = id
				}
				h.decide(actionID, "alice", "approved")
				wantApprovedBy, wantNotes = "alice", 2
			}
			if got := h.executed(); got != 1 {
				t.Fatalf("the action must have run once, got %d", got)
			}

			events := auditDetail(h, "verification_failed")
			if len(events) != 1 {
				t.Fatalf("expected one verification_failed audit event, got %+v", h.store.AuditEntries)
			}
			errText, _ := events[0]["error"].(string)
			if events[0]["action"] != analyze.ActionRolloutRestart || errText == "" || events[0]["approved_by"] != wantApprovedBy {
				t.Errorf("verification_failed detail = %+v, want action, a non-empty error and approved_by %q", events[0], wantApprovedBy)
			}
			if got := h.auditCount("remediation_verified"); got != 0 {
				t.Errorf("an unverified action must not be reported as verified, got %d remediation_verified events", got)
			}
			if got := h.auditCount("remediation_failed"); got != 0 {
				t.Errorf("the action did run, so there must be no remediation_failed event, got %d", got)
			}

			_, a := onlyAction(t, h)
			if a.Outcome != "unverified" || a.Status != "failed" {
				t.Errorf("action status=%q outcome=%q, want failed / unverified", a.Status, a.Outcome)
			}
			if a.ExecutedAt == nil {
				t.Errorf("the action ran, so executed_at must stay set")
			}
			if a.VerifiedAt != nil {
				t.Errorf("verified_at must stay unset, got %v", a.VerifiedAt)
			}
			if got := stateOf(t, h, incidentID); got != store.StateUnresolved {
				t.Errorf("incident state = %q, want %q", got, store.StateUnresolved)
			}

			texts := h.slackTexts()
			if len(texts) != wantNotes {
				t.Fatalf("expected %d Slack messages, got %d: %v", wantNotes, len(texts), texts)
			}
			note := lastSlackText(t, h)
			for _, want := range []string{analyze.ActionRolloutRestart, "ran", "could not be verified", errText, "unverified"} {
				if !strings.Contains(note, want) {
					t.Errorf("the Slack note must contain %q, got: %s", want, note)
				}
			}
		})
	}
}
