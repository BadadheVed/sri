package gate_test

import (
	"reflect"
	"testing"

	"sre-platform/backend/internal/gate"
)

func TestSafetyFloorActions_ReturnsSortedFloorNames(t *testing.T) {
	want := []string{"delete_node", "delete_pvc", "scale_to_zero"}
	if got := gate.SafetyFloorActions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SafetyFloorActions() = %v, want %v", got, want)
	}
}

// The floor map is unexported so nothing can weaken it; the accessor must not
// hand out a slice that aliases anything the floor reads from.
func TestSafetyFloorActions_ReturnsACopy(t *testing.T) {
	first := gate.SafetyFloorActions()
	for i := range first {
		first[i] = "tampered"
	}
	first = append(first[:0], "restart_pod")
	_ = first

	second := gate.SafetyFloorActions()
	want := []string{"delete_node", "delete_pvc", "scale_to_zero"}
	if !reflect.DeepEqual(second, want) {
		t.Fatalf("mutating a returned slice changed the floor: got %v, want %v", second, want)
	}
	for _, a := range want {
		if !gate.IsInSafetyFloor(a) {
			t.Errorf("%s dropped out of the floor after mutation", a)
		}
	}
	if gate.IsInSafetyFloor("restart_pod") || gate.IsInSafetyFloor("tampered") {
		t.Error("mutating a returned slice added a name to the floor")
	}
}
