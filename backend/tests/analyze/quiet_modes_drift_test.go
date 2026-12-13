package analyze_test

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"testing"

	"sre-platform/backend/internal/analyze"
)

var (
	ruleOnlyModesLine = regexp.MustCompile(`(?m)^RULE_ONLY_MODES\b[^=\n]*=\s*frozenset\(\{([^}]*)\}\)`)
	quotedString      = regexp.MustCompile(`"([^"]+)"|'([^']+)'`)
)

// analyze.IsQuietNoAction mirrors ai/ai/diagnose.py RULE_ONLY_MODES: a mode ai/
// answers by rule alone is the mode the backend treats as an expected "none".
// A missing file or an unparsable line fails the test, it never skips it.
func TestQuietNoActionModesMatchPythonRuleOnlyModes(t *testing.T) {
	src, err := os.ReadFile("../../../ai/ai/diagnose.py")
	if err != nil {
		t.Fatalf("cannot read ai/ai/diagnose.py: %v", err)
	}
	m := ruleOnlyModesLine.FindSubmatch(src)
	if m == nil {
		t.Fatal("RULE_ONLY_MODES = frozenset({...}) not found in ai/ai/diagnose.py; update this test with the new shape")
	}
	var py []string
	for _, q := range quotedString.FindAllStringSubmatch(string(m[1]), -1) {
		py = append(py, q[1]+q[2])
	}
	if len(py) == 0 {
		t.Fatal("RULE_ONLY_MODES has no entries")
	}
	sort.Strings(py)
	got := append([]string(nil), analyze.QuietNoActionModes()...)
	sort.Strings(got)
	if !reflect.DeepEqual(got, py) {
		t.Errorf("analyze.QuietNoActionModes() = %v, ai RULE_ONLY_MODES = %v: keep them in step", got, py)
	}
	for _, mode := range py {
		if !analyze.IsQuietNoAction(mode) {
			t.Errorf("IsQuietNoAction(%q) = false for a rule-only mode", mode)
		}
	}
	if analyze.IsQuietNoAction("CrashLoopBackOff") || analyze.IsQuietNoAction("") {
		t.Error("IsQuietNoAction accepts a mode that is not rule-only")
	}
}
