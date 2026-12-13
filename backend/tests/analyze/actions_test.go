package analyze_test

import (
	"reflect"
	"testing"

	"sre-platform/backend/internal/analyze"
)

func catalogNames() []string {
	var names []string
	for _, s := range analyze.Catalog() {
		names = append(names, s.Name)
	}
	return names
}

func TestCatalog_StableOrderAndNames(t *testing.T) {
	want := []string{"restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart", "loosen_probes", "suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"}
	if got := catalogNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Catalog names = %v, want %v", got, want)
	}
}

func TestCatalog_EveryEntryHasAPlainLabel(t *testing.T) {
	for _, s := range analyze.Catalog() {
		if s.Label == "" {
			t.Errorf("%s has no label", s.Name)
		}
	}
	for _, s := range analyze.Catalog() {
		if s.Name == analyze.ActionRolloutRestart && s.Label != "Restart all pods of a deployment, one batch at a time" {
			t.Errorf("rollout_restart label = %q", s.Label)
		}
		if s.Name == analyze.ActionLoosenProbes && s.Label != "Relax a deployment's health-check timing (always asks first)" {
			t.Errorf("loosen_probes label = %q", s.Label)
		}
		if s.Name == analyze.ActionSuspendCronJob && s.Label != "Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)" {
			t.Errorf("suspend_cronjob label = %q", s.Label)
		}
		if s.Name == analyze.ActionSetImagePullSecret && s.Label != "Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)" {
			t.Errorf("set_image_pull_secret label = %q", s.Label)
		}
		if s.Name == analyze.ActionCleanupFailedPod && s.Label != "Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)" {
			t.Errorf("cleanup_failed_pod label = %q", s.Label)
		}
	}
}

func TestCatalog_Params(t *testing.T) {
	want := map[string][]string{
		"restart_pod":         nil,
		"scale_deployment":    {"replicas"},
		"patch_resources":     {"memory_limit", "cpu_limit"},
		"rollback_deployment": nil,
		"rollout_restart":     nil,
		"loosen_probes":       {"probe", "timeout_seconds", "failure_threshold", "initial_delay_seconds", "period_seconds"},
		"suspend_cronjob":     nil,
		// The secret's name comes from the Slack click, never from the model.
		"set_image_pull_secret": nil,
		// The pod is the incident's own; the model names nothing.
		"cleanup_failed_pod": nil,
	}
	for _, s := range analyze.Catalog() {
		if len(s.Params) == 0 && len(want[s.Name]) == 0 {
			continue
		}
		if !reflect.DeepEqual(s.Params, want[s.Name]) {
			t.Errorf("%s params = %v, want %v", s.Name, s.Params, want[s.Name])
		}
	}
}

func TestCatalog_ReturnsAFreshCopy(t *testing.T) {
	c := analyze.Catalog()
	c[0].Name = "tampered"
	c[2].Params[0] = "tampered"
	again := analyze.Catalog()
	if again[0].Name != "restart_pod" || again[2].Params[0] != "memory_limit" {
		t.Fatalf("mutating the returned catalog changed it: %+v", again)
	}
}

func TestValidActions_IsTheCatalogPlusNone(t *testing.T) {
	want := map[string]bool{analyze.ActionNone: true}
	for _, n := range catalogNames() {
		want[n] = true
	}
	if !reflect.DeepEqual(analyze.ValidActions, want) {
		t.Fatalf("ValidActions = %v, want %v", analyze.ValidActions, want)
	}
	if !analyze.ValidActions["rollout_restart"] || !analyze.ValidActions["loosen_probes"] {
		t.Error("rollout_restart and loosen_probes must be valid actions")
	}
}

// loosen_probes and suspend_cronjob are the actions a human must always
// approve; every other catalog action, unknown names and "none" are not
// approval-only.
func TestIsApprovalOnly(t *testing.T) {
	var got []string
	for _, s := range analyze.Catalog() {
		if s.ApprovalOnly {
			got = append(got, s.Name)
		}
		if s.ApprovalOnly != analyze.IsApprovalOnly(s.Name) {
			t.Errorf("IsApprovalOnly(%q) disagrees with the catalog entry", s.Name)
		}
	}
	if !reflect.DeepEqual(got, []string{"loosen_probes", "suspend_cronjob", "set_image_pull_secret"}) {
		t.Fatalf("approval-only catalog entries = %v, want loosen_probes, suspend_cronjob and set_image_pull_secret", got)
	}
	for _, name := range []string{"none", "", "delete_pvc", "no_such_action", "Loosen_Probes", "Suspend_CronJob"} {
		if analyze.IsApprovalOnly(name) {
			t.Errorf("IsApprovalOnly(%q) = true, want false", name)
		}
	}
}

func TestScaleUpLimit_IsTheLargerOfDoubleAndPlusTwoAndNeverAboveTheMax(t *testing.T) {
	for current, want := range map[int32]int32{
		0: 2, 1: 3, 2: 4, 3: 6, 10: 20, 49: 98, 50: 100, 51: 100, 100: 100, 600: 100, 2_000_000_000: 100,
	} {
		if got := analyze.ScaleUpLimit(current); got != want {
			t.Errorf("ScaleUpLimit(%d) = %d, want %d", current, got, want)
		}
	}
	if analyze.ScaleMinReplicas != 1 || analyze.ScaleMaxReplicas != 100 {
		t.Errorf("scale range = %d..%d, want 1..100 (ai/ai/investigate.py mirrors it)", analyze.ScaleMinReplicas, analyze.ScaleMaxReplicas)
	}
}

func TestScaleDownLimit_IsHalfOfCurrentRoundedUpAndNeverBelowTheMin(t *testing.T) {
	for current, want := range map[int32]int32{
		0: 1, 1: 1, 2: 1, 3: 2, 4: 2, 5: 3, 50: 25, 99: 50, 100: 50, 2_000_000_000: 1_000_000_000,
	} {
		if got := analyze.ScaleDownLimit(current); got != want {
			t.Errorf("ScaleDownLimit(%d) = %d, want %d", current, got, want)
		}
	}
	// Even a negative count from a broken caller can never lower the floor.
	if got := analyze.ScaleDownLimit(-5); got != analyze.ScaleMinReplicas {
		t.Errorf("ScaleDownLimit(-5) = %d, want %d", got, analyze.ScaleMinReplicas)
	}
}

func TestIsQuietNoAction(t *testing.T) {
	cases := map[string]bool{
		"PodEvicted":       true,
		"CrashLoopBackOff": false,
		"ProbeFailure":     false,
		"ImagePullError":   false,
		"JobFailed":        false,
		"":                 false,
	}
	for mode, want := range cases {
		if got := analyze.IsQuietNoAction(mode); got != want {
			t.Errorf("IsQuietNoAction(%q) = %v, want %v", mode, got, want)
		}
	}
}

// A Job incident may only get suspend_cronjob, and suspend_cronjob only a Job
// incident; "none" and unknown names apply to nothing.
func TestAppliesToKind(t *testing.T) {
	for _, s := range analyze.Catalog() {
		forJob := s.Name == analyze.ActionSuspendCronJob
		if got := analyze.AppliesToKind(s.Name, "Job"); got != forJob {
			t.Errorf("AppliesToKind(%q, Job) = %v, want %v", s.Name, got, forJob)
		}
		// cleanup_failed_pod deletes a Pod object, so only a Pod incident.
		if s.Name == analyze.ActionCleanupFailedPod {
			if !analyze.AppliesToKind(s.Name, "Pod") || analyze.AppliesToKind(s.Name, "") {
				t.Errorf("cleanup_failed_pod must apply to Kind Pod and nothing else")
			}
			continue
		}
		for _, kind := range []string{"Pod", ""} {
			if got := analyze.AppliesToKind(s.Name, kind); got != !forJob {
				t.Errorf("AppliesToKind(%q, %q) = %v, want %v", s.Name, kind, got, !forJob)
			}
		}
	}
	for _, name := range []string{"none", "", "delete_pvc", "no_such_action"} {
		if analyze.AppliesToKind(name, "Pod") || analyze.AppliesToKind(name, "Job") {
			t.Errorf("AppliesToKind(%q) = true, want false", name)
		}
	}
}

// set_image_pull_secret is the one action that needs an image pull that
// failed on registry authentication; nothing else does.
func TestNeedsPullCauseAuth(t *testing.T) {
	for _, s := range analyze.Catalog() {
		want := s.Name == analyze.ActionSetImagePullSecret
		if got := analyze.NeedsPullCauseAuth(s.Name); got != want {
			t.Errorf("NeedsPullCauseAuth(%q) = %v, want %v", s.Name, got, want)
		}
	}
	for _, name := range []string{"none", "", "no_such_action"} {
		if analyze.NeedsPullCauseAuth(name) {
			t.Errorf("NeedsPullCauseAuth(%q) = true", name)
		}
	}
}

// cleanup_failed_pod is the one action that fits an evicted pod, and an evicted
// pod (a rule-only failure mode) fits no other action. Unknown names fit
// nothing.
func TestNeedsEvictedPodAndAppliesToFailureMode(t *testing.T) {
	for _, s := range analyze.Catalog() {
		want := s.Name == analyze.ActionCleanupFailedPod
		if got := analyze.NeedsEvictedPod(s.Name); got != want {
			t.Errorf("NeedsEvictedPod(%q) = %v, want %v", s.Name, got, want)
		}
		if got := analyze.AppliesToFailureMode(s.Name, analyze.FailureModePodEvicted); got != want {
			t.Errorf("AppliesToFailureMode(%q, PodEvicted) = %v, want %v", s.Name, got, want)
		}
		for _, mode := range []string{"CrashLoopBackOff", "ImagePullError", "JobFailed", ""} {
			if got := analyze.AppliesToFailureMode(s.Name, mode); got != !want {
				t.Errorf("AppliesToFailureMode(%q, %q) = %v, want %v", s.Name, mode, got, !want)
			}
		}
	}
	for _, name := range []string{"none", "", "no_such_action"} {
		if analyze.NeedsEvictedPod(name) || analyze.AppliesToFailureMode(name, "PodEvicted") || analyze.AppliesToFailureMode(name, "CrashLoopBackOff") {
			t.Errorf("%q must not apply to any failure mode", name)
		}
	}
}
