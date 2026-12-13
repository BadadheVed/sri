package reconcile_test

import (
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
)

// noActionAudits returns the detail of every diagnosis_no_action audit entry.
func (h *policyHarness) noActionAudits() []map[string]any {
	var out []map[string]any
	for _, e := range h.store.AuditEntries {
		if e.EventType == "diagnosis_no_action" {
			out = append(out, e.Detail)
		}
	}
	return out
}

// An evicted pod's "none" is the rule-only answer, not a failure to find a
// fix: a node-pressure storm evicts dozens of pods, and each would otherwise
// post one misleading Slack message. It is still audited, marked quiet.
func TestReconciler_OnDiagnosis_QuietNoActionIsAuditedButNotPostedToSlack(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	// The incident really is an eviction (a PodEvicted signal): the failure mode
	// alone is model text and is not trusted (see final_fix_test.go).
	h.diagnoseSignalType("PodEvicted", "web", analyze.Diagnosis{FailureMode: "PodEvicted", RecommendedAction: analyze.ActionNone, Confidence: 0.9})

	audits := h.noActionAudits()
	if len(audits) != 1 {
		t.Fatalf("expected 1 diagnosis_no_action audit entry, got %d (%+v)", len(audits), h.store.AuditEntries)
	}
	if audits[0]["quiet"] != true {
		t.Fatalf("expected quiet=true in the audit detail, got %+v", audits[0])
	}
	if posts := h.slackTexts(); len(posts) != 0 {
		t.Fatalf("expected no Slack message for a quiet no-action diagnosis, got %d: %v", len(posts), posts)
	}
	if h.executed() != 0 {
		t.Fatalf("expected nothing executed, got %d", h.executed())
	}
}

func TestReconciler_OnDiagnosis_NonQuietNoActionStillPostsOneSlackMessage(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)

	h.diagnoseWith("web", analyze.Diagnosis{FailureMode: "ImagePullError", RecommendedAction: analyze.ActionNone, Confidence: 0.7})

	audits := h.noActionAudits()
	if len(audits) != 1 {
		t.Fatalf("expected 1 diagnosis_no_action audit entry, got %d", len(audits))
	}
	if _, ok := audits[0]["quiet"]; ok {
		t.Fatalf("expected no quiet field for a non-quiet failure mode, got %+v", audits[0])
	}
	if posts := h.slackTexts(); len(posts) != 1 {
		t.Fatalf("expected exactly 1 Slack message, got %d: %v", len(posts), posts)
	}
}

// The rule's explanation reaches the audit entry, which is where a human reads
// why when a quiet mode posts nothing to Slack. No summary, no key.
func TestReconciler_OnDiagnosis_NoActionAuditCarriesTheSummary(t *testing.T) {
	h := newPolicyHarness(t, gate.ModeAuto)
	h.diagnoseWith("web", analyze.Diagnosis{FailureMode: "PodEvicted", RecommendedAction: analyze.ActionNone, Confidence: 0.9,
		Summary: "Pod team-a/web-1 was evicted: The node was low on resource: memory."})
	h.diagnoseWith("api", analyze.Diagnosis{FailureMode: "ImagePullError", RecommendedAction: analyze.ActionNone, Confidence: 0.7})

	audits := h.noActionAudits()
	if len(audits) != 2 {
		t.Fatalf("expected 2 diagnosis_no_action audit entries, got %d", len(audits))
	}
	if audits[0]["summary"] != "Pod team-a/web-1 was evicted: The node was low on resource: memory." {
		t.Errorf("audit detail = %+v, want the summary", audits[0])
	}
	if _, ok := audits[1]["summary"]; ok {
		t.Errorf("no summary must mean no summary key, got %+v", audits[1])
	}
}
