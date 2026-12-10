package store_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The migration Job is a pre-upgrade hook. Helm runs pre-upgrade hooks BEFORE
// it applies the upgraded regular resources, so a migrations ConfigMap that is
// an ordinary release resource is still the OLD one when the Job mounts it:
// the first upgrade to a release with a new migration would succeed without
// applying it. The ConfigMap therefore has to be a hook too, with the same
// events and an earlier weight. There is no Helm template-test harness in the
// repo, so this reads the two template files and checks their annotations.
func TestHelmMigrationHooks_ConfigMapIsRenderedBeforeTheJob(t *testing.T) {
	templates := filepath.Join(repoRoot(t), "helm", "templates")
	cm := hookAnnotations(t, filepath.Join(templates, "configmap-migrations.yaml"))
	job := hookAnnotations(t, filepath.Join(templates, "migration-job.yaml"))

	if job.events == "" {
		t.Fatal("migration-job.yaml has no helm.sh/hook annotation; this test assumes the Job is a hook")
	}
	if cm.events != job.events {
		t.Errorf("ConfigMap hook events = %q, want the Job's %q: otherwise the Job can run against a ConfigMap from the previous release", cm.events, job.events)
	}
	if !cm.hasWeight || !job.hasWeight {
		t.Fatalf("both templates need helm.sh/hook-weight (configmap has=%v, job has=%v)", cm.hasWeight, job.hasWeight)
	}
	if cm.weight >= job.weight {
		t.Errorf("ConfigMap hook-weight %d must be lower than the Job's %d: lower weights run first", cm.weight, job.weight)
	}
	if !strings.Contains(cm.deletePolicy, "before-hook-creation") {
		t.Errorf("ConfigMap hook-delete-policy = %q, want it to include before-hook-creation so the next upgrade can recreate it", cm.deletePolicy)
	}
	if strings.Contains(cm.deletePolicy, "hook-succeeded") {
		t.Errorf("ConfigMap hook-delete-policy = %q must not include hook-succeeded: it would be removed while the Job pod still mounts it", cm.deletePolicy)
	}
}

type hookInfo struct {
	events, deletePolicy string
	weight               int
	hasWeight            bool
}

var (
	hookRE       = regexp.MustCompile(`(?m)^\s*helm\.sh/hook:\s*"?([^"\n]+?)"?\s*$`)
	hookWeightRE = regexp.MustCompile(`(?m)^\s*helm\.sh/hook-weight:\s*"?(-?\d+)"?\s*$`)
	hookDeleteRE = regexp.MustCompile(`(?m)^\s*helm\.sh/hook-delete-policy:\s*"?([^"\n]+?)"?\s*$`)
)

func hookAnnotations(t *testing.T, path string) hookInfo {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	text := string(raw)
	var h hookInfo
	if m := hookRE.FindStringSubmatch(text); m != nil {
		h.events = m[1]
	}
	if m := hookDeleteRE.FindStringSubmatch(text); m != nil {
		h.deletePolicy = m[1]
	}
	if m := hookWeightRE.FindStringSubmatch(text); m != nil {
		h.weight, err = strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("%s: bad hook-weight %q: %v", path, m[1], err)
		}
		h.hasWeight = true
	}
	return h
}
