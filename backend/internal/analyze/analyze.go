// Diagnosis is produced by ai/ (see docs/superpowers/specs/2026-08-08-ai-diagnosis-service-design.md)
// and delivered to backend/ over the HTTP callback in httpserver.NewRouter's
// diagnosis route. This package now holds only that wire-format shape — the
// analyzers that used to live here (CrashLoopAnalyzer) were ported to
// ai/ai/analyzers/.
package analyze

type Diagnosis struct {
	FailureMode       string
	RecommendedAction string
	Confidence        float64
	ActionParams      map[string]any
	// Summary is the rule's plain-language explanation (for example why a pod
	// was evicted), capped at MaxSummaryRunes; "" when ai/ sent none.
	Summary string
}

// MaxSummaryRunes caps Diagnosis.Summary.
const MaxSummaryRunes = 500

// FailureModePodEvicted is the failure mode of a pod the kubelet evicted
// (k8swatch maps the "Evicted" event reason to it).
const FailureModePodEvicted = "PodEvicted"

// IsQuietNoAction reports whether a "none" diagnosis for failureMode is the
// expected rule answer rather than ai/ failing to find a fix, so reconcile
// audits it without posting to Slack. It mirrors ai/ai/diagnose.py
// RULE_ONLY_MODES: keep the two lists in step.
func IsQuietNoAction(failureMode string) bool {
	for _, m := range QuietNoActionModes() {
		if failureMode == m {
			return true
		}
	}
	return false
}

// QuietNoActionModes lists the failure modes IsQuietNoAction accepts. A test
// pins it to ai/ai/diagnose.py RULE_ONLY_MODES.
func QuietNoActionModes() []string {
	return []string{FailureModePodEvicted}
}
