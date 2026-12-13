package policy_test

import (
	"reflect"
	"sync"
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
)

func TestFailClosed_ManualWithNothingEnabled(t *testing.T) {
	p := policy.FailClosed()
	if p.Mode != gate.ModeManual {
		t.Errorf("Mode = %q, want manual", p.Mode)
	}
	if p.MaxAuto != policy.DefaultMaxAuto || policy.DefaultMaxAuto != 5 {
		t.Errorf("MaxAuto = %d, DefaultMaxAuto = %d, want both 5", p.MaxAuto, policy.DefaultMaxAuto)
	}
	for _, a := range policy.RemediationActions() {
		if p.ActionEnabled(a) {
			t.Errorf("fail-closed policy enables %s", a)
		}
	}
}

func TestRemediationActions_FixedOrderAndCopy(t *testing.T) {
	want := []string{"restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart", "loosen_probes", "suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"}
	got := policy.RemediationActions()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RemediationActions() = %v, want %v", got, want)
	}
	got[0] = "tampered"
	if again := policy.RemediationActions(); !reflect.DeepEqual(again, want) {
		t.Fatalf("mutating the returned slice changed the vocabulary: %v", again)
	}
}

// The policy vocabulary is the catalog, not a second list.
func TestRemediationActions_AreTheCatalog(t *testing.T) {
	var want []string
	for _, s := range analyze.Catalog() {
		want = append(want, s.Name)
	}
	if got := policy.RemediationActions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("RemediationActions() = %v, catalog = %v", got, want)
	}
}

func TestActionEnabled(t *testing.T) {
	p := policy.New(gate.ModeAuto, 3, []string{"restart_pod", "rollback_deployment", "rollout_restart"})
	cases := map[string]bool{
		"restart_pod":         true,
		"rollback_deployment": true,
		"rollout_restart":     true,
		"scale_deployment":    false,
		"patch_resources":     false,
		"none":                false,
		"":                    false,
		"delete_pvc":          false,
	}
	for name, want := range cases {
		if got := p.ActionEnabled(name); got != want {
			t.Errorf("ActionEnabled(%q) = %v, want %v", name, got, want)
		}
	}
}

// New does not filter, but a name outside the catalog (a
// safety-floor action, "none", a typo) must still never read as enabled.
func TestActionEnabled_UnknownNamesStayDisabledEvenIfListed(t *testing.T) {
	p := policy.New(gate.ModeAuto, 3, []string{"delete_pvc", "none", "restart_pod"})
	if p.ActionEnabled("delete_pvc") || p.ActionEnabled("none") {
		t.Error("names outside the remediation vocabulary must never be enabled")
	}
	if !p.ActionEnabled("restart_pod") {
		t.Error("restart_pod should be enabled")
	}
}

func TestActionEnabled_ZeroValuePolicyAndNilMap(t *testing.T) {
	var zero policy.Policy
	if zero.ActionEnabled("restart_pod") {
		t.Error("zero Policy must enable nothing")
	}
	p := policy.Policy{Mode: gate.ModeAuto, MaxAuto: 1}
	if p.ActionEnabled("restart_pod") {
		t.Error("nil EnabledActions must enable nothing")
	}
}

func TestNew_CopiesTheInputSlice(t *testing.T) {
	in := []string{"restart_pod"}
	p := policy.New(gate.ModeManual, 5, in)
	in[0] = "scale_deployment"
	if !p.ActionEnabled("restart_pod") || p.ActionEnabled("scale_deployment") {
		t.Error("mutating the input slice after New changed the policy")
	}
	if p.Mode != gate.ModeManual || p.MaxAuto != 5 {
		t.Errorf("unexpected mode/max: %q/%d", p.Mode, p.MaxAuto)
	}
}

func TestHolder_SnapshotIsFailClosedUntilSet(t *testing.T) {
	var zero policy.Holder
	if got := zero.Snapshot(); !reflect.DeepEqual(got, policy.FailClosed()) {
		t.Errorf("zero Holder Snapshot() = %+v, want fail-closed", got)
	}
}

func TestHolder_SetAndSnapshot(t *testing.T) {
	h := policy.NewHolder(policy.New(gate.ModeAuto, 7, []string{"restart_pod"}))
	got := h.Snapshot()
	if got.Mode != gate.ModeAuto || got.MaxAuto != 7 || !got.ActionEnabled("restart_pod") {
		t.Fatalf("unexpected initial snapshot: %+v", got)
	}
	h.Set(policy.New(gate.ModeManual, 2, []string{"scale_deployment"}))
	got = h.Snapshot()
	if got.Mode != gate.ModeManual || got.MaxAuto != 2 || got.ActionEnabled("restart_pod") || !got.ActionEnabled("scale_deployment") {
		t.Fatalf("Set did not take effect: %+v", got)
	}
}

func TestHolder_MutatingASnapshotDoesNotChangeTheHolder(t *testing.T) {
	h := policy.NewHolder(policy.New(gate.ModeAuto, 5, []string{"restart_pod"}))
	snap := h.Snapshot()
	snap.EnabledActions["scale_deployment"] = true
	snap.EnabledActions["restart_pod"] = false
	snap.Mode = gate.ModeManual

	again := h.Snapshot()
	if !again.ActionEnabled("restart_pod") || again.ActionEnabled("scale_deployment") || again.Mode != gate.ModeAuto {
		t.Fatalf("holder state leaked through a snapshot: %+v", again)
	}
}

func TestHolder_MutatingTheSetInputDoesNotChangeTheHolder(t *testing.T) {
	h := policy.NewHolder(policy.FailClosed())
	in := policy.New(gate.ModeAuto, 5, []string{"restart_pod"})
	h.Set(in)
	in.EnabledActions["patch_resources"] = true
	if h.Snapshot().ActionEnabled("patch_resources") {
		t.Fatal("mutating the policy passed to Set changed the holder")
	}
}

func TestHolder_ConcurrentSetAndSnapshot(t *testing.T) {
	h := policy.NewHolder(policy.FailClosed())
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				h.Set(policy.New(gate.ModeAuto, 1+i%20, []string{"restart_pod", "scale_deployment"}))
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				s := h.Snapshot()
				s.EnabledActions["rollback_deployment"] = true // must be our private copy
				_ = s.ActionEnabled("restart_pod")
			}
		}()
	}
	wg.Wait()
	if h.Snapshot().ActionEnabled("rollback_deployment") {
		t.Fatal("a reader's mutation reached the holder")
	}
}

func TestHolder_ImplementsSource(t *testing.T) {
	var src policy.Source = policy.NewHolder(policy.FailClosed())
	if src.Snapshot().Mode != gate.ModeManual {
		t.Error("Source.Snapshot should return the holder's policy")
	}
}
