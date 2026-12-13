// backend/tests/reconcile/set_image_pull_secret_test.go
package reconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/signal"
	"sre-platform/backend/internal/slackapproval"
)

// seedPullSecretWorkload puts the objects a set_image_pull_secret incident
// resolves through in the harness cluster: ReplicaSet "worker-rs" owned by
// the "worker" Deployment, and a ServiceAccount whose pull secrets are the
// candidates (none when secrets is empty).
func (h *policyHarness) seedPullSecretWorkload(t *testing.T, secrets ...string) {
	t.Helper()
	ctx := context.Background()
	isController := true
	if _, err := h.clientset.AppsV1().ReplicaSets("team-a").Create(ctx, &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "worker-rs", Namespace: "team-a",
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "worker", Controller: &isController}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var refs []corev1.LocalObjectReference
	for _, s := range secrets {
		refs = append(refs, corev1.LocalObjectReference{Name: s})
	}
	if _, err := h.clientset.CoreV1().ServiceAccounts("team-a").Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "team-a"}, ImagePullSecrets: refs,
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// diagnosePull raises an ImagePullError incident on a fresh pod of the
// "worker" Deployment, with pull_cause set to cause ("" for no label), and
// delivers diag. With seedPod false the pod does not exist in the cluster.
func (h *policyHarness) diagnosePull(t *testing.T, cause string, seedPod bool, diag analyze.Diagnosis) string {
	t.Helper()
	h.seq++
	ctx := context.Background()
	pod := fmt.Sprintf("worker-rs-%d", h.seq)
	if seedPod {
		isController := true
		if _, err := h.clientset.CoreV1().Pods("team-a").Create(ctx, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: pod, Namespace: "team-a", Labels: map[string]string{"app": "worker"},
				OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "worker-rs", Controller: &isController}}},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	labels := map[string]string{"app": "worker"}
	if cause != "" {
		labels[signal.LabelPullCause] = cause
	}
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: "ImagePullError",
		Namespace: "team-a", Kind: "Pod", Name: pod,
		Labels: labels, Timestamp: time.Now(), GroupKey: "team-a/ReplicaSet/worker-rs",
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

func pullDiagnosis(action string) analyze.Diagnosis {
	return analyze.Diagnosis{FailureMode: "ImagePullError", RecommendedAction: action, Confidence: 0.9}
}

func (h *policyHarness) pullSecretCalls() []string {
	h.restarter.mu.Lock()
	defer h.restarter.mu.Unlock()
	return append([]string(nil), h.restarter.pullSecrets...)
}

func (h *policyHarness) approvalState(t *testing.T, actionID string) string {
	t.Helper()
	p, err := h.store.GetApproval(context.Background(), actionID)
	if err != nil {
		t.Fatal(err)
	}
	return p.State
}

// approvalPost decodes the one chat.postMessage body that asked for approval.
func (h *policyHarness) approvalPost(t *testing.T) map[string]any {
	t.Helper()
	for _, body := range h.slackTexts() {
		if strings.Contains(body, "Remediation approval needed") {
			var m map[string]any
			if err := json.Unmarshal([]byte(body), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	t.Fatalf("no approval request was posted: %v", h.slackTexts())
	return nil
}

func dropdownValues(post map[string]any) []string {
	var out []string
	blocks, _ := post["blocks"].([]any)
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		elements, _ := block["elements"].([]any)
		for _, e := range elements {
			el, _ := e.(map[string]any)
			if el["action_id"] != slackapproval.ChooseActionID {
				continue
			}
			opts, _ := el["options"].([]any)
			for _, o := range opts {
				opt, _ := o.(map[string]any)
				v, _ := opt["value"].(string)
				out = append(out, v)
			}
		}
	}
	return out
}

func TestSetImagePullSecret_AlwaysAsksWithADropdownOfCandidates(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			h.seedPullSecretWorkload(t, "regcred", "ghcr")
			h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))

			if got := h.executed(); got != 0 {
				t.Fatalf("nothing may run before a human picks and approves, got %d calls", got)
			}
			a := h.store.Actions[soleActionID(t, h)]
			if !a.RequiresApproval || a.ApprovalReason != "approval_only" {
				t.Errorf("recorded action = %+v, want approval_only", a)
			}
			post := h.approvalPost(t)
			if got := dropdownValues(post); strings.Join(got, ",") != "ghcr,regcred" {
				t.Errorf("dropdown = %v, want ghcr,regcred", got)
			}
			text, _ := post["text"].(string)
			for _, want := range []string{"Deployment team-a/worker", "cannot read Secrets"} {
				if !strings.Contains(text, want) {
					t.Errorf("approval text missing %q: %s", want, text)
				}
			}
		})
	}
}

// Approve without a pick, or with a name the message never offered, claims
// nothing: the approval stays pending and nothing runs. A valid pick then
// runs the action once with that name, on the incident's Deployment.
func TestSetImagePullSecret_ApproveNeedsAnOfferedChoice(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred", "ghcr")
	id := h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)

	if out := h.decideChoosing(h.r, actionID, "alice", "approved", ""); out.Kind != slackapproval.OutcomeChoiceRequired {
		t.Fatalf("approve without a choice = %+v, want choice_required", out)
	}
	if out := h.decideChoosing(h.r, actionID, "alice", "approved", "made-up"); out.Kind != slackapproval.OutcomeChoiceInvalid {
		t.Fatalf("approve with an unoffered name = %+v, want choice_invalid", out)
	}
	if st := h.approvalState(t, actionID); st != "pending" {
		t.Fatalf("approval state = %q, want still pending", st)
	}
	if h.executed() != 0 || len(h.store.Approvals) != 0 {
		t.Fatalf("a refused click ran %d actions and wrote %d approvals rows", h.executed(), len(h.store.Approvals))
	}

	if out := h.decideChoosing(h.r, actionID, "bob", "approved", "regcred"); out.Kind != slackapproval.OutcomeDecided {
		t.Fatalf("approve with regcred = %+v, want decided", out)
	}
	h.decideChoosing(h.r, actionID, "carol", "approved", "ghcr") // a late second click

	if calls := h.pullSecretCalls(); len(calls) != 1 || calls[0] != "team-a/worker/regcred" {
		t.Fatalf("SetImagePullSecret calls = %v, want exactly team-a/worker/regcred", calls)
	}
	p, err := h.store.GetApproval(context.Background(), actionID)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "approved" || p.DecidedBy != "bob" || !strings.Contains(string(p.ChosenParams), `"secret_name":"regcred"`) {
		t.Errorf("stored approval = %+v (chosen %s), want approved by bob with regcred", p, p.ChosenParams)
	}
	granted := h.auditDetails("approval_granted")
	if len(granted) != 1 || granted[0]["decided_by"] != "bob" || granted[0]["chosen_by"] != "bob" {
		t.Fatalf("approval_granted audits = %v, want one by bob", granted)
	}
	if chosen, _ := granted[0]["chosen"].(map[string]any); chosen["secret_name"] != "regcred" {
		t.Errorf("approval_granted chosen = %v, want secret_name regcred", granted[0]["chosen"])
	}
	a := h.store.Actions[actionID]
	if a.Status != "verified" || a.Outcome != "resolved" {
		t.Errorf("action = %+v, want verified/resolved by the rollout check", a)
	}
	detail, _ := h.store.IncidentDetail(context.Background(), id)
	if detail.State != "resolved" {
		t.Errorf("incident state = %q", detail.State)
	}
	texts := h.slackTexts()
	if last := texts[len(texts)-1]; !strings.Contains(last, "secret_name=regcred") || !strings.Contains(last, "approved by bob") {
		t.Errorf("outcome note = %s, want the chosen secret and the approver", last)
	}
}

// Deny never needs a choice, and after a decision a choiceless Approve is told
// who decided, not asked to pick.
func TestSetImagePullSecret_DenyNeedsNoChoice(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)

	if out := h.decide(actionID, "alice", "denied"); out.Kind != slackapproval.OutcomeDecided || out.Decision != "denied" {
		t.Fatalf("deny = %+v, want decided/denied", out)
	}
	if out := h.decide(actionID, "bob", "approved"); out.Kind != slackapproval.OutcomeAlreadyDecided {
		t.Fatalf("approve after deny = %+v, want already_decided", out)
	}
	if h.executed() != 0 {
		t.Fatal("a denied approval ran")
	}
}

// Only an image pull that failed on registry auth may get this action; any
// other pull cause, no label, or a Job incident is refused before the gate.
func TestSetImagePullSecret_RefusedUnlessThePullFailedOnAuth(t *testing.T) {
	for _, cause := range []string{"not_found", "unknown", ""} {
		t.Run("cause="+cause, func(t *testing.T) {
			h := newPolicyHarness(t, gate.ModeAuto)
			h.seedPullSecretWorkload(t, "regcred")
			h.diagnosePull(t, cause, true, pullDiagnosis(analyze.ActionSetImagePullSecret))

			if len(h.store.Actions) != 0 || h.executed() != 0 {
				t.Fatalf("a refused action recorded %d actions and ran %d", len(h.store.Actions), h.executed())
			}
			got := h.auditDetails("action_not_applicable")
			if len(got) != 1 || got[0]["action"] != "set_image_pull_secret" || !strings.Contains(fmt.Sprint(got[0]["reason"]), "pull_cause") {
				t.Fatalf("action_not_applicable audits = %v", got)
			}
			texts := h.slackTexts()
			if len(texts) != 1 || !strings.Contains(texts[0], "registry authentication") {
				t.Fatalf("want one escalation note about registry authentication, got %v", texts)
			}
		})
	}

	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnoseJob(jobDiagnosis(analyze.ActionSetImagePullSecret))
	if got := h.auditDetails("action_not_applicable"); len(got) != 1 || got[0]["incident_kind"] != "Job" {
		t.Fatalf("a Job incident: action_not_applicable audits = %v", got)
	}
}

// diagnosePullOwnedBy is diagnosePull for a pod that exists with the given
// owner references (none: a bare pod), in the same attempt-cap group.
func (h *policyHarness) diagnosePullOwnedBy(t *testing.T, owners []metav1.OwnerReference, diag analyze.Diagnosis) string {
	t.Helper()
	h.seq++
	ctx := context.Background()
	pod := fmt.Sprintf("owned-%d", h.seq)
	if _, err := h.clientset.CoreV1().Pods("team-a").Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: pod, Namespace: "team-a", Labels: map[string]string{"app": "worker"}, OwnerReferences: owners},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.r.OnSignal(ctx, signal.Signal{
		Source: signal.SourceK8sEvent, Type: "ImagePullError",
		Namespace: "team-a", Kind: "Pod", Name: pod,
		Labels:    map[string]string{"app": "worker", signal.LabelPullCause: "auth"},
		Timestamp: time.Now(), GroupKey: "team-a/ReplicaSet/worker-rs",
	})
	id := h.publisher.dispatchedID()
	h.r.OnDiagnosis(ctx, id, diag)
	return id
}

// A pod that no Deployment manages (bare, StatefulSet, DaemonSet, Job, or a
// ReplicaSet with no Deployment above it) cannot take this action: refused as
// not applicable before any action row, approval or attempt, with the real
// reason, not as a failed secret lookup.
func TestSetImagePullSecret_RefusedWhenThePodIsNotDeploymentManaged(t *testing.T) {
	isController := true
	cases := map[string][]metav1.OwnerReference{
		"bare pod":                        nil,
		"statefulset":                     {{Kind: "StatefulSet", Name: "db", Controller: &isController}},
		"daemonset":                       {{Kind: "DaemonSet", Name: "agent", Controller: &isController}},
		"job pod":                         {{Kind: "Job", Name: "batch", Controller: &isController}},
		"replicaset without a deployment": {{Kind: "ReplicaSet", Name: "loose-rs", Controller: &isController}},
	}
	for name, owners := range cases {
		for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
			t.Run(fmt.Sprintf("%s/%s", name, mode), func(t *testing.T) {
				h := newPolicyHarness(t, mode)
				h.seedPullSecretWorkload(t, "regcred")
				if _, err := h.clientset.AppsV1().ReplicaSets("team-a").Create(context.Background(), &appsv1.ReplicaSet{
					ObjectMeta: metav1.ObjectMeta{Name: "loose-rs", Namespace: "team-a"},
				}, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
				// Cap of 1: a refusal that spent the attempt would suppress the next valid one.
				h.r.SetPolicySource(policy.NewHolder(policy.New(mode, 1, policy.RemediationActions())))

				h.diagnosePullOwnedBy(t, owners, pullDiagnosis(analyze.ActionSetImagePullSecret))

				if len(h.store.Actions) != 0 || h.executed() != 0 || h.r.PendingApprovals() != 0 {
					t.Fatalf("actions=%d executed=%d pending=%d, want none", len(h.store.Actions), h.executed(), h.r.PendingApprovals())
				}
				got := h.auditDetails("action_not_applicable")
				if len(got) != 1 || got[0]["action"] != "set_image_pull_secret" || got[0]["reason"] != "pod is not managed by a Deployment" {
					t.Fatalf("action_not_applicable audits = %v", got)
				}
				if h.auditCount("approval_no_choices") != 0 {
					t.Error("a structural refusal must not be audited as a failed lookup")
				}
				texts := h.slackTexts()
				if len(texts) != 1 || !strings.Contains(texts[0], "managed by a Deployment, and this one is not") {
					t.Fatalf("want one escalation note saying the pod is not Deployment-managed, got %v", texts)
				}

				// The attempt count is untouched: the next valid diagnosis is still asked for.
				h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
				if h.auditCount("remediation_suppressed") != 0 || len(h.store.Actions) != 1 {
					t.Fatalf("suppressions=%d actions=%d: the refusal used up the attempt cap", h.auditCount("remediation_suppressed"), len(h.store.Actions))
				}
			})
		}
	}
}

// A real API failure while resolving the Deployment is not "not managed": it
// keeps the lookup_failed path (a buttonless message, no refusal).
func TestSetImagePullSecret_APIErrorResolvingTheDeploymentStaysLookupFailed(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.clientset.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("etcdserver: request timed out")
	})
	h.diagnosePull(t, "auth", false, pullDiagnosis(analyze.ActionSetImagePullSecret))

	if h.auditCount("action_not_applicable") != 0 {
		t.Fatal("an API error must not be reported as not applicable")
	}
	got := h.auditDetails("approval_no_choices")
	if len(got) != 1 || got[0]["reason"] != "lookup_failed" {
		t.Fatalf("approval_no_choices audits = %v", got)
	}
}

// The other actions on an ImagePullError keep working as before.
func TestSetImagePullSecret_OtherActionsOnAPullErrorStillWork(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.diagnosePull(t, "not_found", true, pullDiagnosis(analyze.ActionRollbackDeployment))
	if h.auditCount("action_not_applicable") != 0 {
		t.Fatal("rollback_deployment on an image pull error must not be refused")
	}
	if got := h.executed(); got != 1 {
		t.Fatalf("rollback_deployment ran %d times in auto mode, want 1", got)
	}
}

// The model never names the secret: any params are refused before the gate.
func TestSetImagePullSecret_AnyParamsAreRejected(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	diag := pullDiagnosis(analyze.ActionSetImagePullSecret)
	diag.ActionParams = map[string]any{"secret_name": "regcred"}
	h.diagnosePull(t, "auth", true, diag)
	if len(h.store.Actions) != 0 || h.auditCount("action_rejected_invalid_params") != 1 {
		t.Fatalf("actions = %d, invalid-params audits = %d; want 0 and 1", len(h.store.Actions), h.auditCount("action_rejected_invalid_params"))
	}
}

// No pull secret in the namespace: the message has no button, says how to
// make one and that SAGE will not; the approval is abandoned and the action
// recorded as not executed, so nothing waits 24 h on a message nobody can answer.
func TestSetImagePullSecret_NoCandidatePostsNoButtonsAndAbandons(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t) // no pull secrets anywhere
	id := h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)

	post := h.approvalPost(t)
	raw, _ := json.Marshal(post)
	if strings.Contains(string(raw), `"button"`) || strings.Contains(string(raw), "static_select") {
		t.Fatalf("no interactive element may be posted: %s", raw)
	}
	text, _ := post["text"].(string)
	for _, want := range []string{"No image pull secret was found", "kubectl create secret docker-registry", "-n team-a", "ServiceAccount", "will not create or read Secrets"} {
		if !strings.Contains(text, want) {
			t.Errorf("message missing %q: %s", want, text)
		}
	}
	if st := h.approvalState(t, actionID); st != "expired" {
		t.Errorf("approval state = %q, want abandoned (expired)", st)
	}
	if a := h.store.Actions[actionID]; a.Outcome != "not_executed" {
		t.Errorf("action = %+v, want outcome not_executed", a)
	}
	detail, _ := h.store.IncidentDetail(context.Background(), id)
	if detail.State != "unresolved" {
		t.Errorf("incident state = %q, want unresolved (not awaiting_approval)", detail.State)
	}
	got := h.auditDetails("approval_no_choices")
	if len(got) != 1 || got[0]["reason"] != "no_candidates" {
		t.Fatalf("approval_no_choices audits = %v", got)
	}
	if out := h.decideChoosing(h.r, actionID, "alice", "approved", "regcred"); out.Kind == slackapproval.OutcomeDecided {
		t.Fatalf("an abandoned approval was decided: %+v", out)
	}
	if h.executed() != 0 {
		t.Fatal("ran without a candidate")
	}
}

// A lookup that fails (here the pod is gone, so no Deployment) gives no
// dropdown either: audited, escalated in Slack, never blocking.
func TestSetImagePullSecret_LookupFailureEscalatesWithoutADropdown(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.diagnosePull(t, "auth", false, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)

	raw, _ := json.Marshal(h.approvalPost(t))
	if strings.Contains(string(raw), `"button"`) || !strings.Contains(string(raw), "could not list") {
		t.Fatalf("want a buttonless message saying the lookup failed: %s", raw)
	}
	got := h.auditDetails("approval_no_choices")
	if len(got) != 1 || got[0]["reason"] != "lookup_failed" || got[0]["error"] == "" {
		t.Fatalf("approval_no_choices audits = %v", got)
	}
	if st := h.approvalState(t, actionID); st != "expired" {
		t.Errorf("approval state = %q, want abandoned", st)
	}
}

// mrkdwnTexts is every mrkdwn string of a decoded chat.postMessage body: the
// top-level text and each section block's text.
func mrkdwnTexts(post map[string]any) []string {
	var out []string
	if t, ok := post["text"].(string); ok {
		out = append(out, t)
	}
	blocks, _ := post["blocks"].([]any)
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		if txt, ok := block["text"].(map[string]any); ok {
			if v, ok := txt["text"].(string); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

// Slack treats < > & in mrkdwn as control syntax (links, mentions), so the
// how-to command uses UPPERCASE placeholders and any dynamic text is escaped.
// Checked on the decoded message, not on raw JSON (which writes < as \u003c).
func TestSetImagePullSecret_NoCandidateMessageHasNoSlackControlCharacters(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t)
	h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))

	texts := mrkdwnTexts(h.approvalPost(t))
	if len(texts) != 2 {
		t.Fatalf("want the top-level text and one section, got %d texts", len(texts))
	}
	for _, text := range texts {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("raw < or > in a mrkdwn text: %s", text)
		}
		for _, want := range []string{"docker-registry NAME", "--docker-server=REGISTRY", "--docker-username=USER", "--docker-password=PASSWORD", "serviceaccount SERVICEACCOUNT", `"name":"NAME"`} {
			if !strings.Contains(text, want) {
				t.Errorf("message missing placeholder text %q: %s", want, text)
			}
		}
	}
}

// The lookup error is not DNS-safe text: its < > & reach Slack escaped.
func TestSetImagePullSecret_LookupErrorTextIsEscapedForSlack(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.clientset.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("proxy said <html><b>502</b> & more</html>")
	})
	h.diagnosePull(t, "auth", false, pullDiagnosis(analyze.ActionSetImagePullSecret))

	for _, text := range mrkdwnTexts(h.approvalPost(t)) {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("raw < or > in a mrkdwn text: %s", text)
		}
		if !strings.Contains(text, "&lt;html&gt;&lt;b&gt;502&lt;/b&gt; &amp; more&lt;/html&gt;") {
			t.Errorf("the lookup error is missing or not escaped: %s", text)
		}
	}
	// The audit trail keeps the error as it was.
	if got := h.auditDetails("approval_no_choices"); len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]["error"]), "<html>") {
		t.Errorf("audit detail should keep the raw error: %v", got)
	}
}

// The rollout check decides: a Deployment that does not finish rolling out
// (a wrong secret, say) is reported through the failure path, once, with how
// to undo it; nothing is retried.
func TestSetImagePullSecret_RolloutThatDoesNotFinishIsReportedNotRetried(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	stuck, _ := h.clientset.AppsV1().Deployments("team-a").Get(context.Background(), "worker", metav1.GetOptions{})
	stuck.Generation, stuck.Status.ObservedGeneration = 2, 1
	if _, err := h.clientset.AppsV1().Deployments("team-a").Update(context.Background(), stuck, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)
	h.decideChoosing(h.r, actionID, "alice", "approved", "regcred")

	if calls := h.pullSecretCalls(); len(calls) != 1 {
		t.Fatalf("calls = %v, want exactly one", calls)
	}
	a := h.store.Actions[actionID]
	if a.Status != "failed" || a.Outcome != "unresolved" {
		t.Errorf("action = %+v, want failed/unresolved", a)
	}
	if got := h.auditDetails("verification_failed"); len(got) != 1 {
		t.Fatalf("verification_failed audits = %v, want one", got)
	}
	texts := h.slackTexts()
	last := texts[len(texts)-1]
	for _, want := range []string{"regcred", "did not finish rolling out", "imagePullSecrets", "not retried"} {
		if !strings.Contains(last, want) {
			t.Errorf("note missing %q: %s", want, last)
		}
	}
}

// The executor's own refusal is recorded as not executed.
func TestSetImagePullSecret_ExecutorRefusalIsNotExecuted(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.seedPullSecretWorkload(t, "regcred")
	h.restarter.failWith = errors.New(`set image pull secret: "regcred" is not one of the pull secrets; needs a human`)
	h.diagnosePull(t, "auth", true, pullDiagnosis(analyze.ActionSetImagePullSecret))
	actionID := soleActionID(t, h)
	h.decideChoosing(h.r, actionID, "alice", "approved", "regcred")
	if a := h.store.Actions[actionID]; a.Outcome != "not_executed" {
		t.Errorf("action = %+v, want not_executed", a)
	}
}
