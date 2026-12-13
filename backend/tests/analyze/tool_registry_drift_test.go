package analyze_test

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/settingsvc"
)

var addToolName = regexp.MustCompile(`mcp\.AddTool\(server, &mcp\.Tool\{\s*Name:\s*"([a-z_]+)"`)

// registeredTools parses the tool names a server's main.go registers.
func registeredTools(t *testing.T, path string) []string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range addToolName.FindAllStringSubmatch(string(src), -1) {
		names = append(names, m[1])
	}
	sort.Strings(names)
	return names
}

// Every catalog action has a tool in mcp-execute-server, and the server has no
// tool outside the catalog.
func TestExecuteServerRegistersExactlyTheCatalog(t *testing.T) {
	var want []string
	for _, s := range analyze.Catalog() {
		want = append(want, s.Name)
	}
	sort.Strings(want)
	if got := registeredTools(t, "../../cmd/mcp-execute-server/main.go"); !reflect.DeepEqual(got, want) {
		t.Errorf("mcp-execute-server tools = %v, catalog = %v", got, want)
	}
}

// Every tool mcp-readonly-server registers is a switchable read tool, and the
// other way round: ai/ keeps only the tools named in the stored list.
func TestReadonlyServerRegistersExactlyTheReadTools(t *testing.T) {
	want := settingsvc.ReadTools()
	sort.Strings(want)
	if got := registeredTools(t, "../../cmd/mcp-readonly-server/main.go"); !reflect.DeepEqual(got, want) {
		t.Errorf("mcp-readonly-server tools = %v, settingsvc read tools = %v", got, want)
	}
}
