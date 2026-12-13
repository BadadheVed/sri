package store_test

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// set_image_pull_secret works from pull secret NAMES only: SAGE never gets
// access to Secrets. These tests render the three ClusterRoles with dummy
// values (skipping when helm is not installed) and check the rules the action
// needs, and that no rule anywhere in the chart names secrets.

type rbacRule struct {
	APIGroups []string `yaml:"apiGroups"`
	Resources []string `yaml:"resources"`
	Verbs     []string `yaml:"verbs"`
}

type rbacDoc struct {
	Kind  string     `yaml:"kind"`
	Rules []rbacRule `yaml:"rules"`
}

func clusterRoleRules(t *testing.T, show string) []rbacRule {
	t.Helper()
	out := mustRender(t, show)
	var rules []rbacRule
	for _, doc := range strings.Split(out, "\n---") {
		var d rbacDoc
		if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
			t.Fatalf("%s: %v", show, err)
		}
		if d.Kind == "ClusterRole" || d.Kind == "Role" {
			rules = append(rules, d.Rules...)
		}
	}
	if len(rules) == 0 {
		t.Fatalf("%s rendered no ClusterRole rules", show)
	}
	return rules
}

func hasString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// grants reports whether some rule gives every verb on resource in group.
func grants(rules []rbacRule, group, resource string, verbs ...string) bool {
	for _, r := range rules {
		if !hasString(r.APIGroups, group) || !hasString(r.Resources, resource) {
			continue
		}
		all := true
		for _, v := range verbs {
			all = all && hasString(r.Verbs, v)
		}
		if all {
			return true
		}
	}
	return false
}

func TestHelmRBAC_PullSecretCandidateRulesRender(t *testing.T) {
	for _, tc := range []struct {
		show  string
		needs [][]string // group, resource, verbs...
	}{
		{"templates/rbac-mcp-readonly.yaml", [][]string{{"", "serviceaccounts", "get", "list"}, {"", "pods", "list"}, {"apps", "deployments", "get"}}},
		{"templates/rbac-mcp-execute.yaml", [][]string{{"", "serviceaccounts", "get", "list"}, {"", "pods", "list"}, {"apps", "deployments", "get", "patch"}}},
		{"templates/rbac-backend.yaml", [][]string{{"", "serviceaccounts", "get", "list"}, {"", "pods", "get", "list"}, {"apps", "replicasets", "get"}, {"apps", "deployments", "get"}}},
	} {
		rules := clusterRoleRules(t, tc.show)
		for _, n := range tc.needs {
			if !grants(rules, n[0], n[1], n[2:]...) {
				t.Errorf("%s does not grant %v on %q/%s", tc.show, n[2:], n[0], n[1])
			}
		}
	}
}

func TestHelmRBAC_NoRuleGrantsSecrets(t *testing.T) {
	out := mustRender(t, "")
	for _, doc := range strings.Split(out, "\n---") {
		var d rbacDoc
		if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
			continue // non-RBAC documents may hold anything
		}
		if d.Kind != "ClusterRole" && d.Kind != "Role" {
			continue
		}
		for _, r := range d.Rules {
			for _, res := range r.Resources {
				if res == "secrets" || strings.HasPrefix(res, "secrets/") || res == "*" {
					t.Errorf("a %s rule grants %v on %q", d.Kind, r.Verbs, res)
				}
			}
		}
	}
}

// cleanup_failed_pod goes through the Eviction API like restart_pod, so it adds
// no RBAC at all: the execute role has exactly one pods/eviction rule (create
// only), NO delete verb on pods (or on anything), no wildcard verb, and no
// other identity can write to pods or evict them.
func TestHelmRBAC_CleanupFailedPodAddsNoVerb_EvictionOnlyNoPodDelete(t *testing.T) {
	exec := clusterRoleRules(t, "templates/rbac-mcp-execute.yaml")
	if !grants(exec, "", "pods/eviction", "create") {
		t.Fatal("mcp-execute must be able to create pods/eviction (restart_pod, cleanup_failed_pod)")
	}
	for _, r := range exec {
		for _, v := range r.Verbs {
			if v == "delete" || v == "deletecollection" || v == "*" {
				t.Errorf("mcp-execute rule %v/%v has verb %q; it must have no delete anywhere", r.APIGroups, r.Resources, v)
			}
		}
		if hasString(r.Resources, "pods") {
			for _, v := range r.Verbs {
				if v != "get" && v != "list" {
					t.Errorf("mcp-execute grants %q on pods; only get and list", v)
				}
			}
		}
	}

	// Nothing but mcp-execute may write to pods or evict them.
	for _, show := range []string{"templates/rbac-backend.yaml", "templates/rbac-mcp-readonly.yaml"} {
		for _, r := range clusterRoleRules(t, show) {
			for _, res := range r.Resources {
				if res == "pods" || res == "pods/eviction" || res == "*" {
					for _, v := range r.Verbs {
						if v != "get" && v != "list" && v != "watch" {
							t.Errorf("%s grants %q on %s", show, v, res)
						}
					}
				}
			}
		}
	}

	// Across the whole chart there is exactly one pods/eviction rule: create only.
	out := mustRender(t, "")
	evictionRules := 0
	for _, doc := range strings.Split(out, "\n---") {
		var d rbacDoc
		if err := yaml.Unmarshal([]byte(doc), &d); err != nil || (d.Kind != "ClusterRole" && d.Kind != "Role") {
			continue
		}
		for _, r := range d.Rules {
			if hasString(r.Resources, "pods/eviction") {
				evictionRules++
				if len(r.Verbs) != 1 || r.Verbs[0] != "create" {
					t.Errorf("pods/eviction verbs = %v, want only create", r.Verbs)
				}
			}
		}
	}
	if evictionRules != 1 {
		t.Errorf("pods/eviction rules in the chart = %d, want exactly 1", evictionRules)
	}
}
