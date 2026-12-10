package analyze

const (
	ActionRestartPod         = "restart_pod"
	ActionScaleDeployment    = "scale_deployment"
	ActionPatchResources     = "patch_resources"
	ActionRollbackDeployment = "rollback_deployment"
	ActionRolloutRestart     = "rollout_restart"
	ActionLoosenProbes       = "loosen_probes"
	ActionNone               = "none"
)

// The scale_deployment range, defined once: reconcile rejects a value outside
// it before the gate, and the executor refuses it again against the live
// replica count. ai/ai/investigate.py mirrors it. 0 is deliberately out of
// range: scale-to-zero is a human decision (the scale_to_zero safety-floor
// entry), so no automatic path may reach it.
const (
	ScaleMinReplicas = 1
	ScaleMaxReplicas = 100
)

// ScaleUpLimit is the most replicas a Deployment now running current may be
// scaled to in one step: max(2 x current, current + 2), and never more than
// ScaleMaxReplicas. Scaling down, or to the same count, is never limited by it.
func ScaleUpLimit(current int32) int32 {
	limit := max(2*int64(current), int64(current)+2)
	return int32(min(limit, ScaleMaxReplicas))
}

// ActionSpec is the one definition of a remediation action. The policy list,
// settings validation, the Settings page labels and the actions ai/ may
// recommend are all derived from Catalog.
type ActionSpec struct {
	Name   string   // wire name
	Label  string   // plain-language sentence shown in Settings
	Params []string // allowed action_params keys, empty for none
	// ApprovalOnly means a human is asked on Slack in every mode, auto
	// included. It is not the hard safety floor: once approved the action runs.
	ApprovalOnly bool
}

// catalog is the display order of the switchable actions. Add a new action
// here first; everything else follows from it.
var catalog = []ActionSpec{
	{Name: ActionRestartPod, Label: "Restart one crash-looping pod so its controller recreates it"},
	{Name: ActionScaleDeployment, Label: "Change a deployment's replica count", Params: []string{"replicas"}},
	{Name: ActionPatchResources, Label: "Raise CPU or memory limits", Params: []string{"memory_limit", "cpu_limit"}},
	{Name: ActionRollbackDeployment, Label: "Return a deployment to its previous revision"},
	{Name: ActionRolloutRestart, Label: "Restart all pods of a deployment, one batch at a time"},
	{
		Name: ActionLoosenProbes, Label: "Relax a deployment's health-check timing (always asks first)", ApprovalOnly: true,
		Params: []string{"probe", "timeout_seconds", "failure_threshold", "initial_delay_seconds", "period_seconds"},
	},
}

// IsApprovalOnly reports whether name is a catalog action that always needs a
// human's approval. Unknown names are not.
func IsApprovalOnly(name string) bool {
	for _, s := range catalog {
		if s.Name == name {
			return s.ApprovalOnly
		}
	}
	return false
}

// Catalog returns the remediation actions in display order. Callers get a
// fresh copy and may keep or change it.
func Catalog() []ActionSpec {
	out := make([]ActionSpec, len(catalog))
	for i, s := range catalog {
		s.Params = append([]string(nil), s.Params...)
		out[i] = s
	}
	return out
}

// ValidActions is the complete wire vocabulary diagnosis.go and
// reconcile.go both check against: the catalog plus "none". Built from the
// catalog so the two never drift.
var ValidActions = func() map[string]bool {
	m := map[string]bool{ActionNone: true}
	for _, s := range catalog {
		m[s.Name] = true
	}
	return m
}()
