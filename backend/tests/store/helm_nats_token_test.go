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
	return renderRelease(t, "sage", show, extra...)
}

// renderRelease is renderChart for a release with another name, which changes
// the name of the chart's Secret (<release>-sage-secrets).
func renderRelease(t *testing.T, release, show string, extra ...string) (string, error) {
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
	args := []string{"template", release, chart, "-f", values}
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
	// The overlay names the Secret of a release called "sage", so with an
	// existing Secret it must be pointed at that Secret too (see the guard test).
	set := []string{"-f", natsOverlay(t), "--set", "secrets.existingSecret=mine", "--set", natsSecretNameSetting + "=mine"}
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

// natsSecretNameSetting is the one value that says which Secret the bundled NATS
// pod reads NATS_TOKEN from. The overlay fixes it to the Secret of a release
// called "sage"; a values file cannot compute the name, so the chart compares it.
const natsSecretNameSetting = "nats.container.env.NATS_TOKEN.valueFrom.secretKeyRef.name"

// The NATS pod reads the token from the Secret the overlay names. With another
// release name, or with secrets.existingSecret, the Secret is called something
// else, the pod cannot start (CreateContainerConfigError), and incidents and
// chat go down together. The chart knows the right name, so it checks it.
func TestHelmNATSToken_OverlaySecretNameMustMatchTheReleasesSecret(t *testing.T) {
	overlay := []string{"-f", natsOverlay(t), "--set", "natsToken=abc"}

	// The default release name "sage" matches what the overlay says.
	mustRender(t, natsStatefulSt, overlay...)

	// Another release name: the chart's Secret is not "sage-secrets" any more.
	secret := mustRender(t, "templates/secret.yaml", "--set", "natsToken=")
	if !strings.Contains(secret, "name: sage-secrets") {
		t.Fatalf("test assumption: release sage owns Secret sage-secrets:\n%s", secret)
	}
	prodSecret, err := renderRelease(t, "prod", "templates/secret.yaml")
	if err != nil || !strings.Contains(prodSecret, "name: prod-sage-secrets") {
		t.Fatalf("test assumption: release prod owns Secret prod-sage-secrets: %v\n%s", err, prodSecret)
	}
	out, err := renderRelease(t, "prod", "", overlay...)
	if err == nil {
		t.Fatalf("release prod with the overlay must fail to render:\n%s", out)
	}
	for _, want := range []string{natsSecretNameSetting, "prod-sage-secrets", "sage-secrets"} {
		if !strings.Contains(out, want) {
			t.Errorf("the error must name %q so the fix is obvious:\n%s", want, out)
		}
	}

	// Setting the value to the expected name renders, and the NATS pod reads it.
	fixed := append(append([]string{}, overlay...), "--set", natsSecretNameSetting+"=prod-sage-secrets")
	ss, err := renderRelease(t, "prod", natsStatefulSt, fixed...)
	if err != nil {
		t.Fatalf("release prod with the Secret name set must render: %v\n%s", err, ss)
	}
	if !strings.Contains(ss, "name: prod-sage-secrets") || !strings.Contains(ss, "key: NATS_TOKEN") {
		t.Errorf("the NATS StatefulSet must read NATS_TOKEN from prod-sage-secrets:\n%s", ss)
	}
	if out, err := renderRelease(t, "prod", "", fixed...); err != nil {
		t.Errorf("the whole chart must render with the Secret name set: %v\n%s", err, out)
	}
}

func TestHelmNATSToken_OverlaySecretNameMustMatchTheExistingSecret(t *testing.T) {
	// With secrets.existingSecret the token is read from the admin's Secret.
	existing := []string{"-f", natsOverlay(t), "--set", "secrets.existingSecret=mine"}
	out, err := renderChart(t, "", existing...)
	if err == nil {
		t.Fatalf("the overlay naming sage-secrets while the Secret is %q must fail:\n%s", "mine", out)
	}
	for _, want := range []string{natsSecretNameSetting, "mine"} {
		if !strings.Contains(out, want) {
			t.Errorf("the error must name %q:\n%s", want, out)
		}
	}
	fixed := append(append([]string{}, existing...), "--set", natsSecretNameSetting+"=mine")
	if out, err := renderChart(t, "", fixed...); err != nil {
		t.Errorf("the existing Secret's name set on the overlay must render: %v\n%s", err, out)
	}
}

// Without the overlay nothing reads the NATS_TOKEN setting, so a release name
// other than "sage" renders as before.
func TestHelmNATSToken_NoOverlayNeedsNoSecretNameFor(t *testing.T) {
	if out, err := renderRelease(t, "prod", ""); err != nil {
		t.Errorf("release prod without the overlay must render: %v\n%s", err, out)
	}
	// An external NATS has no bundled server to point at a Secret.
	if out, err := renderRelease(t, "prod", "", "--set", "natsToken=abc", "--set", "nats.enabled=false"); err != nil {
		t.Errorf("release prod with an external NATS must render: %v\n%s", err, out)
	}
}
