// backend/tests/reconcile/invalid_params_escape_test.go
package reconcile_test

import (
	"encoding/json"
	"strings"
	"testing"

	"sre-platform/backend/internal/gate"
)

// A model-supplied parameter value is untrusted text. In the "invalid params"
// note it must reach Slack escaped, so <!channel> cannot ping a channel and an
// & cannot start an entity. The audit trail keeps the value as it was.
func TestRejectInvalidParams_ModelSuppliedValuesReachSlackEscaped(t *testing.T) {
	const hostile = "<!channel> a & b <https://evil.example|click>"
	for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
		t.Run(string(mode), func(t *testing.T) {
			h := newPolicyHarness(t, mode)
			id := h.diagnoseWith("g1", scaleDiagnosis(h, hostile))

			if got := h.executed(); got != 0 {
				t.Fatalf("nothing may run, got %d remediator calls", got)
			}
			if got := h.auditCount("action_rejected_invalid_params"); got != 1 {
				t.Fatalf("want one action_rejected_invalid_params audit event, got %d", got)
			}

			var texts []string
			for _, body := range h.slackTexts() {
				var post map[string]any
				if err := json.Unmarshal([]byte(body), &post); err != nil {
					t.Fatal(err)
				}
				texts = append(texts, mrkdwnTexts(post)...)
			}
			if len(texts) == 0 {
				t.Fatalf("no Slack text was posted for incident %s", id)
			}
			for _, text := range texts {
				if strings.ContainsAny(text, "<>") {
					t.Errorf("raw < or > reached Slack: %s", text)
				}
				if strings.Contains(text, " & ") || strings.Contains(text, "& b") {
					t.Errorf("a raw & reached Slack: %s", text)
				}
				if !strings.Contains(text, "&lt;!channel&gt; a &amp; b &lt;https://evil.example|click&gt;") {
					t.Errorf("the escaped value is missing: %s", text)
				}
			}

			// The audit trail is for people with database access and keeps the raw value.
			for _, e := range h.store.AuditEntries {
				if e.EventType != "action_rejected_invalid_params" {
					continue
				}
				params, _ := e.Detail["params"].(map[string]any)
				if params["replicas"] != hostile {
					t.Errorf("audit params should keep the raw value, got %v", e.Detail["params"])
				}
			}
		})
	}
}
