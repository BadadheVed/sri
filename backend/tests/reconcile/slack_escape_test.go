// backend/tests/reconcile/slack_escape_test.go
package reconcile_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/reconcile"
)

const hostileText = "<!channel> a & b <https://evil.example|click>"

// An & may only appear as an entity Slack escaping wrote.
var bareAmpersand = regexp.MustCompile(`&(?:amp;|lt;|gt;)?`)

// everySlackText decodes every message posted so far and returns all its mrkdwn text.
func everySlackText(t *testing.T, h *policyHarness) []string {
	t.Helper()
	var texts []string
	for _, body := range h.slackTexts() {
		var post map[string]any
		if err := json.Unmarshal([]byte(body), &post); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, mrkdwnTexts(post)...)
	}
	if len(texts) == 0 {
		t.Fatal("no Slack message was posted")
	}
	return texts
}

// assertNoRawControlText fails on a raw < or > or an & that is not an entity,
// and requires the escaped form of the hostile value in at least one text.
func assertNoRawControlText(t *testing.T, texts []string) {
	t.Helper()
	var sawEscaped bool
	for _, text := range texts {
		if strings.ContainsAny(text, "<>") {
			t.Errorf("raw < or > reached Slack: %s", text)
		}
		for _, m := range bareAmpersand.FindAllString(text, -1) {
			if m == "&" {
				t.Errorf("a raw & reached Slack: %s", text)
				break
			}
		}
		if strings.Contains(text, "&lt;!channel&gt; a &amp; b &lt;https://evil.example|click&gt;") {
			sawEscaped = true
		}
	}
	if !sawEscaped {
		t.Errorf("the escaped value is in none of the messages: %q", texts)
	}
}

func withNote(d analyze.Diagnosis) analyze.Diagnosis {
	params := map[string]any{}
	for k, v := range d.ActionParams {
		params[k] = v
	}
	params["note"] = hostileText
	d.ActionParams = params
	return d
}

// The approval request ("Proposed action") shows the model's params.
func TestSlackEscape_TheApprovalRequestEscapesModelParams(t *testing.T) {
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			d := h.diagnosisFor(analyze.ActionLoosenProbes) // approval-only: asks in both modes
			d.ActionParams = map[string]any{"probe": "liveness", "timeout_seconds": float64(30)}
			h.diagnoseWith("g1", withNote(d))
			if h.auditCount("approval_granted") != 0 || h.executed() != 0 {
				t.Fatal("nothing may run before approval")
			}
			assertNoRawControlText(t, everySlackText(t, h))
		})
	}
}

// The "cannot keep approvals durably" note.
func TestSlackEscape_TheApprovalUnavailableNoteEscapesModelParams(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r = reconcile.New(plainStore{h.store}, h.restarter, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	h.diagnoseWith("g1", withNote(h.diagnosisFor(analyze.ActionRestartPod)))
	if h.auditCount("approval_unavailable") != 1 {
		t.Fatal("expected approval_unavailable")
	}
	assertNoRawControlText(t, everySlackText(t, h))
}

// The note after an action ran (resolved or not) names the action with its params.
func TestSlackEscape_TheOutcomeNoteEscapesModelParams(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnoseWith("g1", withNote(h.diagnosisFor(analyze.ActionRestartPod)))
	if h.executed() != 1 {
		t.Fatalf("restart_pod should have run once, got %d", h.executed())
	}
	assertNoRawControlText(t, everySlackText(t, h))
}

// The "was NOT run" note carries the params and the executor's error text.
func TestSlackEscape_TheExecutorFailureNoteEscapesParamsAndTheError(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.restarter.failWith = errors.New(hostileText)
	d := scaleDiagnosis(h, float64(10))
	d.ActionParams["note"] = hostileText
	h.diagnoseWith("g1", d)
	if h.auditCount("remediation_failed") != 1 {
		t.Fatalf("expected a remediation_failed audit event, got %+v", h.store.AuditEntries)
	}
	assertNoRawControlText(t, everySlackText(t, h))
	// The audit keeps the error as it was.
	var raw bool
	for _, e := range h.store.AuditEntries {
		if e.EventType == "remediation_failed" && strings.Contains(e.Detail["error"].(string), "<!channel>") {
			raw = true
		}
	}
	if !raw {
		t.Error("the audit row should keep the raw error")
	}
}

// A panic while running an approved action posts a note that names the params.
func TestSlackEscape_ThePanicNoteEscapesModelParams(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeManual)
	h.r = reconcile.New(h.store, panickingRemediator{h.restarter}, h.publisher, h.slack, h.clientset, h.mode, 60*time.Second, 200*time.Millisecond)
	h.diagnoseWith("g1", withNote(h.diagnosisFor(analyze.ActionRestartPod)))
	h.decide(soleActionID(t, h), "alice", "approved")
	if h.auditCount("remediation_panicked") != 1 {
		t.Fatalf("expected remediation_panicked, got %+v", h.store.AuditEntries)
	}
	assertNoRawControlText(t, everySlackText(t, h))
}
