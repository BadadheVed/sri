package store_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Least-privilege Secret scoping for the backend, mcp-readonly and
// mcp-execute Deployments (the ai Deployment is covered in
// helm_ai_secrets_test.go). None of them may load the whole chart Secret with
// envFrom; each lists, with secretKeyRef, only the keys its process reads.
//
// settings.Load() is shared by all three binaries and fails fast unless
// DATABASE_URL, SLACK_BOT_TOKEN, SLACK_SIGNING_SECRET, MCP_EXECUTE_TOKEN,
// MCP_READONLY_TOKEN and DIAGNOSIS_CALLBACK_TOKEN are non-empty, although the
// two MCP servers use only their own token. Those pods therefore get an inert
// literal for the rest ("placeholder"), never a secretKeyRef to the real value.

const placeholderValue = "unused-by-this-component"

type podSpec struct {
	file string
	// secretKeys are the keys expected as secretKeyRef, with whether each must
	// be optional. Keys listed in gated only appear in the modes noted there.
	required []string
	optional []string // always present, optional: true
	// gated maps a key to the mode names (see helmModes) in which it appears
	// as an optional secretKeyRef.
	gated map[string][]string
	// placeholders are env entries that must be inert literals.
	placeholders []string
}

var scopedPods = []podSpec{
	{
		file: "deployment-backend.yaml",
		required: []string{
			"DATABASE_URL", "SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET",
			"MCP_EXECUTE_TOKEN", "MCP_READONLY_TOKEN", "DIAGNOSIS_CALLBACK_TOKEN",
		},
		// Presence-only: the settings page reports a credential's source as "env".
		optional: []string{"LLM_API_KEY"},
		gated: map[string][]string{
			"TOPOLOGY_WS_TOKEN":          {"full", "existing"},
			"SETTINGS_ENCRYPTION_KEY":    {"full", "existing"},
			"SETUP_TOKEN":                {"full", "existing"},
			"RUNTIME_CONFIG_TOKEN":       {"full", "existing"},
			"OAUTH_GITHUB_CLIENT_SECRET": {"full", "existing"},
			"OAUTH_GOOGLE_CLIENT_SECRET": {"full", "existing"},
			"LANGFUSE_SECRET_KEY":        {"full"},
			"NATS_TOKEN":                 {"existing"}, // with natsToken: helm_nats_token_test.go
		},
	},
	{
		file:     "deployment-mcp-readonly.yaml",
		required: []string{"MCP_READONLY_TOKEN"},
		placeholders: []string{
			"DATABASE_URL", "SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET",
			"MCP_EXECUTE_TOKEN", "DIAGNOSIS_CALLBACK_TOKEN",
		},
	},
	{
		file:     "deployment-mcp-execute.yaml",
		required: []string{"MCP_EXECUTE_TOKEN"},
		placeholders: []string{
			"DATABASE_URL", "SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET",
			"MCP_READONLY_TOKEN", "DIAGNOSIS_CALLBACK_TOKEN",
		},
	},
}

const requiredDummy = `slack: {botToken: dummy, signingSecret: dummy}
mcpExecuteToken: dummy
mcpReadonlyToken: dummy
diagnosisCallbackToken: dummy
llm: {provider: anthropic, model: m, apiKey: dummy}
`

var helmModes = map[string]string{
	// Only the always-required values: every optional key is unset.
	"minimal": requiredDummy,
	// Every optional secret value set and langfuse enabled.
	"full": requiredDummy + `langfuse: {enabled: true, host: "http://lf"}
langfusePublicKey: pk
langfuseSecretKey: dummy
topologyWsToken: dummy
settingsEncryptionKey: dummy
runtimeConfigToken: dummy
auth: {setupToken: "0123456789abcdef"}
oauth: {github: {clientSecret: dummy}, google: {clientSecret: dummy}}
`,
	// A pre-existing Secret owns the keys, so the chart cannot know which
	// optional ones it holds.
	"existing": `llm: {provider: anthropic, model: m}
secrets: {existingSecret: my-own-secret}
postgresql: {enabled: false}
database: {url: "postgres://u:p@h/d"}
`,
}

type envVar struct {
	Name      string `yaml:"name"`
	Value     string `yaml:"value"`
	ValueFrom *struct {
		SecretKeyRef *struct {
			Name     string `yaml:"name"`
			Key      string `yaml:"key"`
			Optional bool   `yaml:"optional"`
		} `yaml:"secretKeyRef"`
	} `yaml:"valueFrom"`
}

type deploymentDoc struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Env     []envVar `yaml:"env"`
					EnvFrom []struct {
						SecretRef    *struct{ Name string } `yaml:"secretRef"`
						ConfigMapRef *struct{ Name string } `yaml:"configMapRef"`
					} `yaml:"envFrom"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestHelmScopedDeployments_NoWholeSecretInTemplates(t *testing.T) {
	for _, p := range scopedPods {
		raw, err := os.ReadFile(filepath.Join(repoRoot(t), "helm", "templates", p.file))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if strings.Contains(text, "secretRef") {
			t.Errorf("%s: must not envFrom the whole Secret (secretRef)", p.file)
		}
		if !strings.Contains(text, "configMapRef") {
			t.Errorf("%s: must keep envFrom of the ConfigMap", p.file)
		}
		// Keys are wired through the sage.secretEnv helper (a secretKeyRef),
		// each named as a quoted string; the rendered test checks the exact set.
		if !strings.Contains(text, "sage.secretEnv") {
			t.Errorf("%s: must list its secret keys with sage.secretEnv (secretKeyRef)", p.file)
		}
		keys := append(append([]string{}, p.required...), p.optional...)
		for k := range p.gated {
			keys = append(keys, k)
		}
		for _, k := range keys {
			if !strings.Contains(text, `"`+k+`"`) {
				t.Errorf("%s: does not wire key %s", p.file, k)
			}
		}
	}
}

func TestHelmScopedDeployments_RenderedKeySets(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	for mode, values := range helmModes {
		valuesFile := filepath.Join(t.TempDir(), "values.yaml")
		if err := os.WriteFile(valuesFile, []byte(values), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, p := range scopedPods {
			p, mode := p, mode
			t.Run(mode+"/"+p.file, func(t *testing.T) {
				out, err := exec.Command(helm, "template", "r", filepath.Join(repoRoot(t), "helm"),
					"-f", valuesFile, "--show-only", "templates/"+p.file).CombinedOutput()
				if err != nil {
					t.Fatalf("helm template: %v\n%s", err, out)
				}
				checkScopedPod(t, mode, p, out)
			})
		}
	}
}

func checkScopedPod(t *testing.T, mode string, p podSpec, rendered []byte) {
	t.Helper()
	var d deploymentDoc
	// --show-only output starts with a "# Source:" comment, which yaml skips.
	if err := yaml.Unmarshal(rendered, &d); err != nil {
		t.Fatalf("parse: %v\n%s", err, rendered)
	}
	if len(d.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("want 1 container, got %d", len(d.Spec.Template.Spec.Containers))
	}
	c := d.Spec.Template.Spec.Containers[0]

	sawConfigMap := false
	for _, ef := range c.EnvFrom {
		if ef.SecretRef != nil {
			t.Errorf("envFrom has a secretRef (%s): the whole Secret is loaded", ef.SecretRef.Name)
		}
		if ef.ConfigMapRef != nil {
			sawConfigMap = true
		}
	}
	if !sawConfigMap {
		t.Error("envFrom lost the ConfigMap")
	}

	wantSecretName := "my-own-secret"
	got := map[string]*struct {
		name     string
		optional bool
	}{}
	literals := map[string]string{}
	for _, e := range c.Env {
		switch {
		case e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil:
			ref := e.ValueFrom.SecretKeyRef
			if e.Name != ref.Key {
				t.Errorf("env %s maps to a different Secret key %s; key names must stay unchanged", e.Name, ref.Key)
			}
			if _, dup := got[e.Name]; dup {
				t.Errorf("env %s is listed twice", e.Name)
			}
			got[e.Name] = &struct {
				name     string
				optional bool
			}{ref.Name, ref.Optional}
		default:
			literals[e.Name] = e.Value
		}
	}

	want := map[string]bool{} // key -> must be optional
	for _, k := range p.required {
		want[k] = false
	}
	for _, k := range p.optional {
		want[k] = true
	}
	for k, modes := range p.gated {
		for _, m := range modes {
			if m == mode {
				want[k] = true
			}
		}
	}

	gotKeys := map[string]bool{}
	for k, ref := range got {
		gotKeys[k] = true
		if mode == "existing" && ref.name != wantSecretName {
			t.Errorf("%s references Secret %q, want the existing Secret %q", k, ref.name, wantSecretName)
		}
		if mode != "existing" && ref.name != "r-sage-secrets" {
			t.Errorf("%s references Secret %q, want the chart-managed r-sage-secrets", k, ref.name)
		}
		if opt, ok := want[k]; ok && ref.optional != opt {
			t.Errorf("%s: optional=%v, want %v", k, ref.optional, opt)
		}
	}
	wantKeys := map[string]bool{}
	for k := range want {
		wantKeys[k] = true
	}
	if g, w := strings.Join(sortedKeys(gotKeys), ","), strings.Join(sortedKeys(wantKeys), ","); g != w {
		t.Errorf("secretKeyRef set mismatch\n got: %s\nwant: %s", g, w)
	}

	// Keys the process does not read must never be a secretKeyRef; where
	// settings.Load() demands them they are an inert literal.
	for _, k := range p.placeholders {
		if _, isRef := got[k]; isRef {
			t.Errorf("%s must not be a secretKeyRef on this pod", k)
		}
		if v, ok := literals[k]; !ok || v != placeholderValue {
			t.Errorf("%s: want inert literal %q (settings.Load needs it non-empty), got %q (present=%v)", k, placeholderValue, v, ok)
		}
	}
	for k, v := range literals {
		if k == "POD_NAMESPACE" {
			continue
		}
		isPlaceholder := false
		for _, ph := range p.placeholders {
			if ph == k {
				isPlaceholder = true
			}
		}
		if !isPlaceholder {
			t.Errorf("unexpected literal env %s=%q", k, v)
		}
	}
}
