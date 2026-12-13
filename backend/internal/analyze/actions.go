package analyze

const (
	ActionRestartPod         = "restart_pod"
	ActionScaleDeployment    = "scale_deployment"
	ActionPatchResources     = "patch_resources"
	ActionRollbackDeployment = "rollback_deployment"
	ActionRolloutRestart     = "rollout_restart"
	ActionLoosenProbes       = "loosen_probes"
	ActionSuspendCronJob     = "suspend_cronjob"
	ActionSetImagePullSecret = "set_image_pull_secret"
	ActionCleanupFailedPod   = "cleanup_failed_pod"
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
// ScaleMaxReplicas. It bounds increases only; ScaleDownLimit is its pair for
// decreases. Together they bound one step in both directions, and anything
// bigger than a step is a human decision.
func ScaleUpLimit(current int32) int32 {
	limit := max(2*int64(current), int64(current)+2)
	return int32(min(limit, ScaleMaxReplicas))
}

// ScaleDownLimit is the fewest replicas a Deployment now running current may be
// scaled to in one step: half of current, rounded up, and never below
// ScaleMinReplicas. It bounds decreases only (50 -> 25, 3 -> 2, 2 -> 1); scaling
// up, or to the same count, is never limited by it. See ScaleUpLimit.
func ScaleDownLimit(current int32) int32 {
	half := (int64(current) + 1) / 2
	return int32(max(half, ScaleMinReplicas))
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
	// TargetsJob means the action acts on a Job incident (Kind "Job", the
	// failed Job's name) and on nothing else. Every other action acts on a
	// Pod or its Deployment and is never sent for a Job incident.
	TargetsJob bool
	// NeedsPullCauseAuth means the action fits only an incident whose image
	// pull failed on registry authentication (a signal labelled pull_cause=auth).
	NeedsPullCauseAuth bool
	// NeedsEvictedPod means the action fits only a Pod incident whose failure
	// mode is PodEvicted, and that failure mode (a rule-only one) fits no
	// other action.
	NeedsEvictedPod bool
}

// IncidentKindJob is the incident Kind of a failed Job (k8swatch's JobFailed).
const IncidentKindJob = "Job"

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
	{
		Name: ActionSuspendCronJob, Label: "Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)",
		ApprovalOnly: true, TargetsJob: true,
	},
	{
		// No params: the secret's name is picked by the approver in Slack from
		// names already used in the namespace, never named by the model.
		Name: ActionSetImagePullSecret, Label: "Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)",
		ApprovalOnly: true, NeedsPullCauseAuth: true,
	},
	{
		// No params and never asks: a rule (never the model) recommends it for
		// an evicted pod, and it runs only in auto mode (see reconcile).
		Name: ActionCleanupFailedPod, Label: "Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)",
		NeedsEvictedPod: true,
	},
}

// PullCauseAuth is the pull_cause label value of an image pull that failed on
// registry authentication (k8swatch.ImagePullCause).
const PullCauseAuth = "auth"

// NeedsPullCauseAuth reports whether the catalog action name fits only an
// incident with a pull_cause=auth signal. Unknown names do not.
func NeedsPullCauseAuth(name string) bool {
	for _, s := range catalog {
		if s.Name == name {
			return s.NeedsPullCauseAuth
		}
	}
	return false
}

// NeedsEvictedPod reports whether the catalog action name fits only an
// evicted pod (failure mode PodEvicted). Unknown names do not.
func NeedsEvictedPod(name string) bool {
	for _, s := range catalog {
		if s.Name == name {
			return s.NeedsEvictedPod
		}
	}
	return false
}

// AppliesToFailureMode reports whether the catalog action name may be run for
// an incident of this failure mode. PodEvicted is decided by a rule and fits
// only the actions that NeedEvictedPod; every other mode fits every other
// action. "none" and unknown names apply to nothing.
func AppliesToFailureMode(name, failureMode string) bool {
	for _, s := range catalog {
		if s.Name == name {
			return s.NeedsEvictedPod == (failureMode == FailureModePodEvicted)
		}
	}
	return false
}

// IncidentKindPod is the incident Kind of a pod. AppliesToKind requires exactly
// this Kind for an action that NeedsEvictedPod.
const IncidentKindPod = "Pod"

// AppliesToKind reports whether the catalog action name may be run for an
// incident of this Kind: a Job-targeting action only for a Job, an action that
// NeedsEvictedPod only for a Pod, every other action only for anything but a
// Job. "none" and unknown names apply to nothing.
func AppliesToKind(name, kind string) bool {
	for _, s := range catalog {
		if s.Name == name {
			if s.NeedsEvictedPod {
				return kind == IncidentKindPod
			}
			return s.TargetsJob == (kind == IncidentKindJob)
		}
	}
	return false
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
