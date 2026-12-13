package gate_test

import (
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
)

func TestEvaluate_SafetyFloorAlwaysRequiresApproval(t *testing.T) {
	floorActions := []string{"delete_pvc", "scale_to_zero", "delete_node"}
	for _, action := range floorActions {
		t.Run(action, func(t *testing.T) {
			d := gate.Evaluate(action, gate.ModeAuto)
			if !d.RequiresApproval {
				t.Errorf("expected %s to require approval even in auto mode", action)
			}
			if d.Reason != "hard_safety_floor" {
				t.Errorf("expected reason hard_safety_floor, got %q", d.Reason)
			}
		})
	}
}

func TestEvaluate_ManualModeRequiresApproval(t *testing.T) {
	d := gate.Evaluate("restart_pod", gate.ModeManual)
	if !d.RequiresApproval {
		t.Error("expected restart_pod to require approval in manual mode")
	}
	if d.Reason != "manual_mode" {
		t.Errorf("expected reason manual_mode, got %q", d.Reason)
	}
}

func TestEvaluate_AutoModeAllowsNonFloorAction(t *testing.T) {
	d := gate.Evaluate("restart_pod", gate.ModeAuto)
	if d.RequiresApproval {
		t.Error("expected restart_pod in auto mode to not require approval")
	}
	if d.Reason != "auto_approved" {
		t.Errorf("expected reason auto_approved, got %q", d.Reason)
	}
}

// TestEvaluate_UnrecognizedModeRequiresApproval guards against the gate
// failing open on a typo'd or garbage mode string (e.g. "Manual",
// "manual-approve", "off", or an empty value from an unset env var). Only
// gate.ModeAuto may allow an action through unattended; anything else,
// recognized or not, must require approval.
func TestEvaluate_UnrecognizedModeRequiresApproval(t *testing.T) {
	garbageModes := []gate.Mode{"Manual", "manual-approve", "off", ""}
	for _, mode := range garbageModes {
		t.Run(string(mode), func(t *testing.T) {
			d := gate.Evaluate("restart_pod", mode)
			if !d.RequiresApproval {
				t.Errorf("expected restart_pod to require approval for unrecognized mode %q (fail closed)", mode)
			}
			if d.Reason != "unrecognized_mode" {
				t.Errorf("expected reason unrecognized_mode, got %q", d.Reason)
			}
		})
	}
}

// Every catalog action is off the hard safety floor and held for approval in
// manual mode. An ordinary one runs by itself in auto mode; an approval-only
// one (loosen_probes) is held in auto mode too.
func TestEvaluate_EveryCatalogActionIsOffTheFloorAndAutoEligibleUnlessApprovalOnly(t *testing.T) {
	for _, spec := range analyze.Catalog() {
		if gate.IsInSafetyFloor(spec.Name) {
			t.Errorf("%s must not be on the safety floor", spec.Name)
		}
		if got := gate.Evaluate(spec.Name, gate.ModeAuto).RequiresApproval; got != spec.ApprovalOnly {
			t.Errorf("%s in auto mode: RequiresApproval = %v, want %v", spec.Name, got, spec.ApprovalOnly)
		}
		if !gate.Evaluate(spec.Name, gate.ModeManual).RequiresApproval {
			t.Errorf("%s should need approval in manual mode", spec.Name)
		}
	}
}

// An approval-only action asks a human in every mode, including a garbage one,
// and says why. It is deliberately not on the safety floor: an approved one
// must still run (see reconcile's Decide).
func TestEvaluate_ApprovalOnlyActionAlwaysAsks(t *testing.T) {
	for _, action := range []string{"loosen_probes", "suspend_cronjob", "set_image_pull_secret"} {
		for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual, "Manual", ""} {
			d := gate.Evaluate(action, mode)
			if !d.RequiresApproval || d.Reason != "approval_only" {
				t.Errorf("%s in mode %q = %+v, want RequiresApproval with reason approval_only", action, mode, d)
			}
		}
		if gate.IsInSafetyFloor(action) {
			t.Errorf("%s must not be on the safety floor", action)
		}
	}
}

// The floor is checked first, so a floor action keeps its own reason in every mode.
func TestEvaluate_FloorActionsKeepTheirReasonInEveryMode(t *testing.T) {
	for _, action := range []string{"delete_pvc", "scale_to_zero", "delete_node"} {
		for _, mode := range []gate.Mode{gate.ModeAuto, gate.ModeManual} {
			if d := gate.Evaluate(action, mode); !d.RequiresApproval || d.Reason != "hard_safety_floor" {
				t.Errorf("%s in %q = %+v, want hard_safety_floor", action, mode, d)
			}
		}
	}
}
