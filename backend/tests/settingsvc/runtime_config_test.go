package settingsvc_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/settingsvc"
)

func mustRuntime(t *testing.T, f *fixture) settingsvc.RuntimeConfig {
	t.Helper()
	rc, err := f.svc.RuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("RuntimeConfig: %v", err)
	}
	return rc
}

// The per-pod tools plus the five cluster-state tools mcp-readonly-server
// registers: a tool missing here is a tool ai/ silently filters out.
var allReadTools = []string{
	"get_pod_logs", "get_pod_events", "describe_pod", "describe_deployment", "describe_cronjob", "list_pull_secret_candidates",
	"cluster_overview", "list_namespaces", "list_pods", "list_deployments", "list_nodes",
}

func TestRuntimeConfig_NothingStoredIsEmptyWithAllToolsEnabled(t *testing.T) {
	// Env presence must not leak into the runtime config: ai/ reads its own env.
	f := newFixture(t, func(o *opts) { o.env = settingsvc.EnvPresence{LLMKey: true, LangfuseSecret: true} })
	rc := mustRuntime(t, f)
	if rc.LLM != (settingsvc.LLMRuntime{}) || rc.Langfuse != (settingsvc.LangfuseRuntime{}) {
		t.Errorf("expected empty llm and langfuse, got %+v", rc)
	}
	if !reflect.DeepEqual(rc.EnabledReadTools, allReadTools) {
		t.Errorf("enabled tools = %v, want all ten", rc.EnabledReadTools)
	}
	if !reflect.DeepEqual(rc.EnabledActions, policy.RemediationActions()) {
		t.Errorf("enabled actions = %v, want every catalog action", rc.EnabledActions)
	}
}

// ai/ builds its allowed-actions list from this field, so it must follow what
// the operator switched on, and an explicit "none" must stay [] (not null).
func TestRuntimeConfig_EnabledActionsFollowThePermissions(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.SetPermissions(ctx, "u1", []string{"rollout_restart", "restart_pod"}, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := mustRuntime(t, f).EnabledActions, []string{"restart_pod", "rollout_restart"}; !reflect.DeepEqual(got, want) {
		t.Errorf("enabled actions = %v, want %v", got, want)
	}
	if err := f.svc.SetPermissions(ctx, "u1", nil, nil); err != nil {
		t.Fatal(err)
	}
	got := mustRuntime(t, f).EnabledActions
	if got == nil || len(got) != 0 {
		t.Errorf("enabled actions = %#v, want a non-nil empty list", got)
	}
}

func TestRuntimeConfig_ReturnsStoredValuesDecrypted(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	rc := mustRuntime(t, f)
	if rc.LLM != (settingsvc.LLMRuntime{Provider: "anthropic", Model: "claude-sonnet-4", APIKey: llmKey}) {
		t.Errorf("llm = %+v", rc.LLM)
	}
	if rc.Langfuse != (settingsvc.LangfuseRuntime{Host: "https://langfuse.example.com", PublicKey: "pk-lf-public", SecretKey: lfSecret}) {
		t.Errorf("langfuse = %+v", rc.Langfuse)
	}
}

func TestRuntimeConfig_PartialStoreLeavesOtherFieldsEmpty(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s("claude-opus-4")}})
	rc := mustRuntime(t, f)
	if rc.LLM != (settingsvc.LLMRuntime{Model: "claude-opus-4"}) {
		t.Errorf("llm = %+v", rc.LLM)
	}
}

func TestRuntimeConfig_ClearedSecretIsEmptyAgain(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: clearSecret}})
	if rc := mustRuntime(t, f); rc.LLM.APIKey != "" {
		t.Errorf("api key after clear = %q", rc.LLM.APIKey)
	}
}

func TestRuntimeConfig_EnabledReadToolsFollowPermissions(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{"describe_pod", "get_pod_logs"}); err != nil {
		t.Fatal(err)
	}
	// Canonical order, not request order.
	if got, want := mustRuntime(t, f).EnabledReadTools, []string{"get_pod_logs", "describe_pod"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %v, want %v", got, want)
	}

	if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{}); err != nil {
		t.Fatal(err)
	}
	got := mustRuntime(t, f).EnabledReadTools
	if got == nil || len(got) != 0 {
		t.Errorf("explicitly disabled tools must be a non-nil empty list, got %#v", got)
	}
	if b := mustJSON(t, mustRuntime(t, f)); !strings.Contains(b, `"enabled_read_tools":[]`) {
		t.Errorf("empty list must encode as [] not null: %s", b)
	}
}

func TestRuntimeConfig_InvalidStoredPermissionsKeepAllToolsOn(t *testing.T) {
	// Matches load(): a corrupt permissions row fails closed for remediation
	// actions but leaves read tools on.
	f := newFixture(t)
	captureLogs(t) // the fail-closed error log is expected
	f.fl.set(func() { f.fl.rawSettings["permissions"] = `{"enabled_actions":null}` })
	if got := mustRuntime(t, f).EnabledReadTools; !reflect.DeepEqual(got, allReadTools) {
		t.Errorf("tools = %v", got)
	}
}

func TestRuntimeConfig_DisabledBoxHasNoSecretsEvenWithEnv(t *testing.T) {
	f := newFixture(t, withNoBox, func(o *opts) { o.env = settingsvc.EnvPresence{LLMKey: true} })
	rc := mustRuntime(t, f)
	if rc.LLM != (settingsvc.LLMRuntime{}) || rc.Langfuse != (settingsvc.LangfuseRuntime{}) {
		t.Errorf("disabled box returned %+v", rc)
	}
	if !reflect.DeepEqual(rc.EnabledReadTools, allReadTools) {
		t.Errorf("tools = %v", rc.EnabledReadTools)
	}
}

func TestRuntimeConfig_UnreadableSecretIsEmptyAndLoggedWithoutValues(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	// Move the Langfuse ciphertext under the LLM key's name: AAD mismatch.
	lf := mustCred(t, f, "langfuse_secret_key")
	if err := f.mem.PutCredential(ctx, "llm_api_key", lf.Ciphertext, lf.Nonce, lf.KeyVersion, lf.Last4, "attacker"); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)

	rc := mustRuntime(t, f)
	if rc.LLM.APIKey != "" {
		t.Errorf("unreadable key returned %q", rc.LLM.APIKey)
	}
	if rc.Langfuse.SecretKey != lfSecret || rc.LLM.Model != "claude-sonnet-4" {
		t.Errorf("readable fields must survive one bad secret: %+v", rc)
	}
	out := logs.String()
	if !strings.Contains(out, "llm_api_key") {
		t.Errorf("expected a log line naming the credential, got %q", out)
	}
	for _, v := range []string{llmKey, lfSecret, slackToken, slackSecret} {
		if strings.Contains(out, v) {
			t.Errorf("log leaks a secret value: %q", out)
		}
	}
}

func TestRuntimeConfig_StoreFailureIsAnErrorWithoutValues(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	f.fl.set(func() { f.fl.getErr = errors.New("db down") })
	rc, err := f.svc.RuntimeConfig(ctx)
	if err == nil {
		t.Fatal("expected an error when the store is unavailable")
	}
	if rc.LLM != (settingsvc.LLMRuntime{}) || rc.Langfuse != (settingsvc.LangfuseRuntime{}) || rc.EnabledReadTools != nil || rc.EnabledActions != nil {
		t.Errorf("partial config returned with an error: %+v", rc)
	}
}

func TestRuntimeConfig_NeverPrintsSecretsByAccident(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	rc := mustRuntime(t, f)
	for name, out := range map[string]string{
		"%v": fmt.Sprintf("%v", rc), "%+v": fmt.Sprintf("%+v", rc), "%#v": fmt.Sprintf("%#v", rc),
		"llm %+v": fmt.Sprintf("%+v", rc.LLM), "langfuse %#v": fmt.Sprintf("%#v", rc.Langfuse),
		"ptr %+v": fmt.Sprintf("%+v", &rc),
	} {
		for _, v := range []string{llmKey, lfSecret} {
			if strings.Contains(out, v) {
				t.Errorf("%s prints a secret: %s", name, out)
			}
		}
	}
	// The wire form is the one place the values do appear.
	var wire struct {
		LLM struct {
			APIKey string `json:"api_key"`
		} `json:"llm"`
	}
	if err := json.Unmarshal([]byte(mustJSON(t, rc)), &wire); err != nil || wire.LLM.APIKey != llmKey {
		t.Errorf("wire form lost the key: %v %+v", err, wire)
	}
}
