package store_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The ai container reads untrusted incident text, and the chart's Secret is
// shared with the backend and holds far more than ai needs. The ai Deployment
// must therefore list the few secret keys it reads one by one rather than load
// the whole Secret with envFrom.
var (
	aiSecretKeys = []string{"DIAGNOSIS_CALLBACK_TOKEN", "MCP_READONLY_TOKEN", "LLM_API_KEY", "RUNTIME_CONFIG_TOKEN", "LANGFUSE_SECRET_KEY", "NATS_TOKEN"}
	// Keys only the backend (or migration) may see.
	backendOnlyKeys = []string{
		"SETTINGS_ENCRYPTION_KEY", "SETUP_TOKEN", "DATABASE_URL", "OAUTH_GITHUB_CLIENT_SECRET", "OAUTH_GOOGLE_CLIENT_SECRET",
		"SLACK_BOT_TOKEN", "SLACK_SIGNING_SECRET", "MCP_EXECUTE_TOKEN", "TOPOLOGY_WS_TOKEN",
	}
)

func checkAIDeployment(t *testing.T, name, text string) {
	t.Helper()
	if strings.Contains(text, "secretRef") {
		t.Errorf("%s: the ai Deployment must not use secretRef (envFrom of the whole Secret)", name)
	}
	for _, k := range backendOnlyKeys {
		if strings.Contains(text, k) {
			t.Errorf("%s: the ai Deployment references backend-only key %s", name, k)
		}
	}
	for _, k := range aiSecretKeys[:3] {
		if !strings.Contains(text, "key: "+k) {
			t.Errorf("%s: the ai Deployment does not wire required key %s", name, k)
		}
	}
}

func TestHelmAIDeployment_DoesNotMountTheWholeSecret_Template(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "helm", "templates", "deployment-ai.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	checkAIDeployment(t, "deployment-ai.yaml", string(raw))
}

// Same check on the rendered manifest when helm is installed. Dummy values
// only.
func TestHelmAIDeployment_DoesNotMountTheWholeSecret_Rendered(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	dummy := `slack: {botToken: dummy, signingSecret: dummy}
mcpExecuteToken: dummy
mcpReadonlyToken: dummy
diagnosisCallbackToken: dummy
llm: {provider: anthropic, model: m, apiKey: dummy}
langfuse: {enabled: true, host: "http://lf"}
langfusePublicKey: pk
langfuseSecretKey: dummy
settingsEncryptionKey: dummy
auth: {setupToken: "0123456789abcdef"}
oauth: {github: {clientSecret: dummy}}
`
	if err := os.WriteFile(values, []byte(dummy), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", "r", filepath.Join(repoRoot(t), "helm"), "-f", values, "--show-only", "templates/deployment-ai.yaml").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	text := string(out)
	checkAIDeployment(t, "rendered", text)
	if !strings.Contains(text, "key: LANGFUSE_SECRET_KEY") {
		t.Error("rendered ai Deployment with langfuse.enabled lacks LANGFUSE_SECRET_KEY")
	}
}
