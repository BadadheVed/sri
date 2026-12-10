package store_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// natsToken makes every NATS client present a shared token and makes the
// bundled NATS require it. A chart value cannot switch another chart's values,
// so the NATS side lives in helm/values-nats-auth.yaml, and the chart refuses
// to render when the two halves disagree. These tests render with dummy values
// only; they skip when helm is not installed.

const natsDummyValues = `slack: {botToken: dummy, signingSecret: dummy}
mcpExecuteToken: dummy
mcpReadonlyToken: dummy
diagnosisCallbackToken: dummy
llm: {provider: anthropic, model: m, apiKey: dummy}
`

// renderChart runs helm template with the dummy values plus extra args and
// returns the combined output and any error. show restricts the output to one
// template (empty = everything).
func renderChart(t *testing.T, show string, extra ...string) (string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte(natsDummyValues), 0o600); err != nil {
		t.Fatal(err)
	}
	chart := filepath.Join(repoRoot(t), "helm")
	args := []string{"template", "sage", chart, "-f", values}
	args = append(args, extra...)
	if show != "" {
		args = append(args, "--show-only", show)
	}
	out, err := exec.Command(helm, args...).CombinedOutput()
	return string(out), err
}

func natsOverlay(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "helm", "values-nats-auth.yaml")
}

const (
	natsConfigMap  = "charts/nats/templates/config-map.yaml"
	natsStatefulSt = "charts/nats/templates/stateful-set.yaml"
)

func mustRender(t *testing.T, show string, extra ...string) string {
	t.Helper()
	out, err := renderChart(t, show, extra...)
	if err != nil {
		t.Fatalf("helm template %s: %v\n%s", show, err, out)
	}
	return out
}

func TestHelmNATSToken_UnsetChangesNothing(t *testing.T) {
	for _, show := range []string{natsConfigMap, natsStatefulSt, "templates/secret.yaml", "templates/deployment-backend.yaml", "templates/deployment-ai.yaml"} {
		out := mustRender(t, show)
		if strings.Contains(out, "NATS_TOKEN") || strings.Contains(out, "authorization") {
			t.Errorf("%s mentions NATS auth although natsToken is unset:\n%s", show, out)
		}
	}
}

func TestHelmNATSToken_SetWiresServerAndBothClients(t *testing.T) {
	const tok = "dummy-nats-token-value"
	set := []string{"-f", natsOverlay(t), "--set", "natsToken=" + tok}

	// The bundled NATS requires the token, read from the same Secret.
	cm := mustRender(t, natsConfigMap, set...)
	if !strings.Contains(cm, `"authorization"`) || !strings.Contains(cm, `"token": $NATS_TOKEN`) {
		t.Errorf("the NATS config lacks the authorization block with an unquoted $NATS_TOKEN:\n%s", cm)
	}
	if strings.Contains(cm, tok) {
		t.Error("the token value is in the NATS ConfigMap; it must come from the Secret through the environment")
	}
	ss := mustRender(t, natsStatefulSt, set...)
	for _, want := range []string{"name: NATS_TOKEN", "key: NATS_TOKEN", "secretKeyRef", "name: sage-secrets"} {
		if !strings.Contains(ss, want) {
			t.Errorf("the NATS StatefulSet lacks %q:\n%s", want, ss)
		}
	}
	if strings.Contains(ss, tok) {
		t.Error("the token value is in the NATS StatefulSet")
	}

	// The Secret holds it; the clients read just that key.
	secret := mustRender(t, "templates/secret.yaml", set...)
	if !strings.Contains(secret, "NATS_TOKEN: \""+tok+"\"") {
		t.Errorf("the Secret lacks NATS_TOKEN:\n%s", secret)
	}
	for _, show := range []string{"templates/deployment-backend.yaml", "templates/deployment-ai.yaml"} {
		out := mustRender(t, show, set...)
		if !strings.Contains(out, "key: NATS_TOKEN") || !strings.Contains(out, "name: NATS_TOKEN") {
			t.Errorf("%s does not read NATS_TOKEN from the Secret:\n%s", show, out)
		}
		if strings.Contains(out, tok) {
			t.Errorf("%s embeds the token value instead of a secretKeyRef", show)
		}
	}
	// The ai pod still takes only named keys, never the whole Secret.
	checkAIDeployment(t, "rendered with natsToken", mustRender(t, "templates/deployment-ai.yaml", set...))
	// The mcp servers never talk to NATS and must not receive the token.
	for _, show := range []string{"templates/deployment-mcp-readonly.yaml", "templates/deployment-mcp-execute.yaml"} {
		if out := mustRender(t, show, set...); strings.Contains(out, "NATS_TOKEN") {
			t.Errorf("%s references NATS_TOKEN", show)
		}
	}
}

func TestHelmNATSToken_ExistingSecretIsNotRenderedAndClientsReadItOptionally(t *testing.T) {
	// With secrets.existingSecret the token lives in the admin's Secret: the
	// chart renders no Secret, and each client lists the key as optional.
	set := []string{"-f", natsOverlay(t), "--set", "secrets.existingSecret=mine"}
	for _, show := range []string{"templates/deployment-backend.yaml", "templates/deployment-ai.yaml"} {
		out := mustRender(t, show, set...)
		if !strings.Contains(out, "key: NATS_TOKEN") || !strings.Contains(out, "name: mine") {
			t.Errorf("%s does not read NATS_TOKEN from the existing Secret:\n%s", show, out)
		}
	}
	checkAIDeployment(t, "rendered with existingSecret", mustRender(t, "templates/deployment-ai.yaml", set...))
}

func TestHelmNATSToken_TheTwoHalvesMustAgree(t *testing.T) {
	// A token the server does not require would be sent for nothing.
	out, err := renderChart(t, "", "--set", "natsToken=abc")
	if err == nil || !strings.Contains(out, "values-nats-auth.yaml") {
		t.Errorf("natsToken without the NATS overlay must fail and name the overlay; err=%v\n%s", err, out)
	}
	// A server that requires a token nobody was given would refuse every client.
	out, err = renderChart(t, "", "-f", natsOverlay(t))
	if err == nil || !strings.Contains(out, "natsToken") {
		t.Errorf("the NATS overlay without natsToken must fail and name natsToken; err=%v\n%s", err, out)
	}
	// An external NATS (nats.enabled=false) has no bundled server to configure.
	if out, err := renderChart(t, "", "--set", "natsToken=abc", "--set", "nats.enabled=false"); err != nil {
		t.Errorf("natsToken with an external NATS must render: %v\n%s", err, out)
	}
}
