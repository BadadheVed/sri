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
	want := []string{"restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart", "loosen_probes"}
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

// loosen_probes is the one action a human must always approve; every other
// catalog action, unknown names and "none" are not approval-only.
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
	if !reflect.DeepEqual(got, []string{"loosen_probes"}) {
		t.Fatalf("approval-only catalog entries = %v, want only loosen_probes", got)
	}
	for _, name := range []string{"none", "", "delete_pvc", "no_such_action", "Loosen_Probes"} {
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
