package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
)

// The migrations live twice: backend/migrations (applied by hand and by the
// tests) and helm/files/migrations (packaged into the Helm migration
// ConfigMap, because Helm's .Files cannot read outside the chart). A migration
// that exists in only one place, or differs between them, ships a database
// the backend was not written against.
func TestMigrations_BackendAndHelmCopiesAreIdentical(t *testing.T) {
	root := repoRoot(t)
	backendDir := filepath.Join(root, "backend", "migrations")
	helmDir := filepath.Join(root, "helm", "files", "migrations")

	backendFiles := sqlFiles(t, backendDir)
	helmFiles := sqlFiles(t, helmDir)
	if len(backendFiles) == 0 {
		t.Fatalf("no .sql files found in %s", backendDir)
	}

	for _, name := range backendFiles {
		if !contains(helmFiles, name) {
			t.Errorf("%s exists in backend/migrations but not in helm/files/migrations: copy it so the Helm Job applies it", name)
		}
	}
	for _, name := range helmFiles {
		if !contains(backendFiles, name) {
			t.Errorf("%s exists in helm/files/migrations but not in backend/migrations", name)
		}
	}

	for _, name := range backendFiles {
		if !contains(helmFiles, name) {
			continue
		}
		want, err := os.ReadFile(filepath.Join(backendDir, name))
		if err != nil {
			t.Fatalf("read backend %s: %v", name, err)
		}
		got, err := os.ReadFile(filepath.Join(helmDir, name))
		if err != nil {
			t.Fatalf("read helm %s: %v", name, err)
		}
		if !bytes.Equal(want, got) {
			t.Errorf("%s differs between backend/migrations and helm/files/migrations: copy the backend file over the helm one", name)
		}
	}
}

// repoRoot finds the repository root from this file's location, so the tests
// do not depend on the working directory `go test` happens to use.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate this test file to find the repo root")
	}
	// <root>/backend/tests/store/migrations_parity_test.go
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "..")
}

func sqlFiles(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil {
		t.Fatalf("glob %s: %v", dir, err)
	}
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		names = append(names, filepath.Base(m))
	}
	sort.Strings(names)
	return names
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
