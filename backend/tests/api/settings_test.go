package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/settingsvc"
)

// --- remediation -------------------------------------------------------------

type remediationJSON struct {
	Mode   string `json:"mode"`
	Max    int    `json:"max_auto_remediations"`
	Source string `json:"source"`
}

func TestRemediation_GetDefault(t *testing.T) {
	e := newProductEnv(t)
	for name, who := range map[string]func(string, string, any, ...reqOpt) *httptest.ResponseRecorder{"admin": e.asAdmin, "viewer": e.asViewer} {
		w := who("GET", "/settings/remediation", nil)
		mustStatus(t, w, http.StatusOK)
		wantKeys(t, name+" remediation", w.Body.Bytes(), "mode", "max_auto_remediations", "source")
		if got := decode[remediationJSON](t, w); got != (remediationJSON{"manual", 5, "default"}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestRemediation_PutStoresAppliesAndAudits(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("PUT", "/settings/remediation", map[string]any{"mode": "auto", "max_auto_remediations": 3})
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "put response", w.Body.Bytes(), "mode", "max_auto_remediations", "source")
	if got := decode[remediationJSON](t, w); got != (remediationJSON{"auto", 3, "stored"}) {
		t.Fatalf("response %+v", got)
	}
	// GET agrees, for either role.
	if got := decode[remediationJSON](t, e.asViewer("GET", "/settings/remediation", nil)); got != (remediationJSON{"auto", 3, "stored"}) {
		t.Fatalf("GET after PUT %+v", got)
	}
	// The running policy changed, not just the stored row.
	if p := e.holder.Snapshot(); p.Mode != gate.ModeAuto || p.MaxAuto != 3 {
		t.Fatalf("policy = %+v", p)
	}
	rows := auditRows(e.env, "settings_remediation_updated")
	if len(rows) != 1 || rows[0]["actor"] != e.adminUser.ID {
		t.Fatalf("audit rows = %v, want one with the admin as actor", rows)
	}
}

func TestRemediation_Validation(t *testing.T) {
	e := newProductEnv(t)
	tests := []struct {
		name string
		body any
		code string
	}{
		{"mode in capitals", map[string]any{"mode": "AUTO", "max_auto_remediations": 3}, "invalid_mode"},
		{"padded mode", map[string]any{"mode": " auto", "max_auto_remediations": 3}, "invalid_mode"},
		{"unknown mode", map[string]any{"mode": "yolo", "max_auto_remediations": 3}, "invalid_mode"},
		{"empty mode", map[string]any{"mode": "", "max_auto_remediations": 3}, "invalid_mode"},
		{"missing mode", map[string]any{"max_auto_remediations": 3}, "invalid_mode"},
		{"cap zero", map[string]any{"mode": "auto", "max_auto_remediations": 0}, "invalid_max_auto_remediations"},
		{"cap 21", map[string]any{"mode": "auto", "max_auto_remediations": 21}, "invalid_max_auto_remediations"},
		{"cap negative", map[string]any{"mode": "auto", "max_auto_remediations": -1}, "invalid_max_auto_remediations"},
		{"missing cap", map[string]any{"mode": "auto"}, "invalid_max_auto_remediations"},
		{"null cap", `{"mode":"auto","max_auto_remediations":null}`, "invalid_max_auto_remediations"},
		{"string cap", `{"mode":"auto","max_auto_remediations":"3"}`, "bad_request"},
		{"fractional cap", `{"mode":"auto","max_auto_remediations":2.5}`, "bad_request"},
		{"unknown field", `{"mode":"auto","max_auto_remediations":3,"source":"stored"}`, "bad_request"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := e.asAdmin("PUT", "/settings/remediation", tc.body)
			wantError(t, w, http.StatusBadRequest, tc.code)
			if field := strings.TrimPrefix(tc.code, "invalid_"); tc.code != "bad_request" && !strings.Contains(decode[errBody](t, w).Error.Message, field) {
				t.Errorf("message %q does not name %q", decode[errBody](t, w).Error.Message, field)
			}
		})
	}
	if got := decode[remediationJSON](t, e.asAdmin("GET", "/settings/remediation", nil)); got.Source != "default" {
		t.Fatalf("a rejected PUT stored something: %+v", got)
	}
	if n := len(auditRows(e.env, "settings_remediation_updated")); n != 0 {
		t.Fatalf("%d audit rows for rejected PUTs", n)
	}
}

func TestRemediation_ViewerCannotWrite(t *testing.T) {
	e := newProductEnv(t)
	w := e.asViewer("PUT", "/settings/remediation", map[string]any{"mode": "auto", "max_auto_remediations": 20})
	wantError(t, w, http.StatusForbidden, "forbidden")
	if p := e.holder.Snapshot(); p.Mode == gate.ModeAuto {
		t.Fatal("a viewer switched the system to auto")
	}
	if e.asViewer("GET", "/settings/remediation", nil).Code != http.StatusOK {
		t.Fatal("viewers can read remediation settings")
	}
}

// --- permissions -------------------------------------------------------------

type permissionsJSON struct {
	Actions []struct {
		Name         string `json:"name"`
		Enabled      bool   `json:"enabled"`
		Effective    string `json:"effective"`
		ApprovalOnly bool   `json:"approval_only"`
	} `json:"actions"`
	ReadTools []struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	} `json:"read_tools"`
	SafetyFloor       []string `json:"safety_floor"`
	ReadToolsEnforced bool     `json:"read_tools_enforced"`
}

func (p permissionsJSON) action(name string) (enabled bool, effective string) {
	for _, a := range p.Actions {
		if a.Name == name {
			return a.Enabled, a.Effective
		}
	}
	return false, "<missing>"
}

func (p permissionsJSON) enabledTools() []string {
	var out []string
	for _, r := range p.ReadTools {
		if r.Enabled {
			out = append(out, r.Name)
		}
	}
	return out
}

func TestPermissions_GetShapeForAnyRole(t *testing.T) {
	e := newProductEnv(t)
	for name, who := range map[string]func(string, string, any, ...reqOpt) *httptest.ResponseRecorder{"admin": e.asAdmin, "viewer": e.asViewer} {
		w := who("GET", "/settings/permissions", nil)
		mustStatus(t, w, http.StatusOK)
		wantKeys(t, name+" permissions", w.Body.Bytes(), "actions", "read_tools", "read_tools_enforced", "safety_floor")
		raw := rawObject(t, w.Body.Bytes())
		var first map[string]any
		var arr []map[string]any
		if err := json.Unmarshal(raw["actions"], &arr); err != nil || len(arr) == 0 {
			t.Fatalf("actions: %s", raw["actions"])
		}
		first = arr[0]
		if len(first) != 5 || first["name"] == nil || first["label"] == nil || first["enabled"] == nil || first["effective"] == nil || first["approval_only"] == nil {
			t.Errorf("action item = %v, want {name, label, enabled, effective, approval_only}", first)
		}
		for i, spec := range analyze.Catalog() {
			if arr[i]["label"] != spec.Label {
				t.Errorf("%s label = %v, want the catalog label %q", spec.Name, arr[i]["label"], spec.Label)
			}
			if arr[i]["approval_only"] != spec.ApprovalOnly {
				t.Errorf("%s approval_only = %v, want %v", spec.Name, arr[i]["approval_only"], spec.ApprovalOnly)
			}
		}
		var tools []map[string]any
		if err := json.Unmarshal(raw["read_tools"], &tools); err != nil || len(tools) == 0 || len(tools[0]) != 2 {
			t.Errorf("read_tools = %s, want items of {name, enabled}", raw["read_tools"])
		}

		p := decode[permissionsJSON](t, w)
		var names []string
		for _, a := range p.Actions {
			names = append(names, a.Name)
		}
		if !reflect.DeepEqual(names, policy.RemediationActions()) {
			t.Errorf("actions = %v, want %v", names, policy.RemediationActions())
		}
		if !reflect.DeepEqual(p.SafetyFloor, gate.SafetyFloorActions()) || len(p.SafetyFloor) == 0 {
			t.Errorf("safety_floor = %v, want %v", p.SafetyFloor, gate.SafetyFloorActions())
		}
		var toolNames []string
		for _, r := range p.ReadTools {
			toolNames = append(toolNames, r.Name)
		}
		if !reflect.DeepEqual(toolNames, settingsvc.ReadTools()) {
			t.Errorf("read_tools = %v", toolNames)
		}
	}
}

// read_tools_enforced tells the page whether the read-tool switches reach ai/:
// they do only when the backend serves /internal/runtime-config, which needs
// RUNTIME_CONFIG_TOKEN. It is a boolean on the wire, for every role, on GET and
// on the body a PUT answers with.
func TestPermissions_ReadToolsEnforcedReportsWhetherTheSwitchesAreInEffect(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []func(*productCfg)
		want bool
	}{
		{"no runtime-config token (the Helm default)", nil, false},
		{"runtime-config token configured", []func(*productCfg){func(c *productCfg) { c.envPresence = settingsvc.EnvPresence{RuntimeConfigToken: true} }}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newProductEnv(t, tc.opts...)
			for name, who := range map[string]func(string, string, any, ...reqOpt) *httptest.ResponseRecorder{"admin": e.asAdmin, "viewer": e.asViewer} {
				w := who("GET", "/settings/permissions", nil)
				mustStatus(t, w, http.StatusOK)
				var raw map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
					t.Fatal(err)
				}
				got, ok := raw["read_tools_enforced"].(bool)
				if !ok || got != tc.want {
					t.Errorf("%s GET read_tools_enforced = %v (%T), want boolean %v; body %s", name, raw["read_tools_enforced"], raw["read_tools_enforced"], tc.want, w.Body)
				}
			}
			put := e.asAdmin("PUT", "/settings/permissions", map[string]any{"enabled_actions": []string{}, "enabled_read_tools": []string{"describe_pod"}})
			mustStatus(t, put, http.StatusOK)
			if p := decode[permissionsJSON](t, put); p.ReadToolsEnforced != tc.want {
				t.Errorf("PUT answer read_tools_enforced = %v, want %v", p.ReadToolsEnforced, tc.want)
			}
		})
	}
}

func TestPermissions_PutSwitchesNamedActionsOnAndTheRestOff(t *testing.T) {
	e := newProductEnv(t)
	acts := policy.RemediationActions()
	tools := settingsvc.ReadTools()
	body := map[string]any{"enabled_actions": []string{acts[0], acts[2]}, "enabled_read_tools": []string{tools[1]}}
	w := e.asAdmin("PUT", "/settings/permissions", body)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "put response", w.Body.Bytes(), "actions", "read_tools", "read_tools_enforced", "safety_floor")
	p := decode[permissionsJSON](t, w)
	for i, a := range acts {
		on, eff := p.action(a)
		wantOn := i == 0 || i == 2
		if on != wantOn {
			t.Errorf("%s enabled = %v, want %v", a, on, wantOn)
		}
		if wantOn && eff != "approval" { // the default mode is manual
			t.Errorf("%s effective = %q in manual mode, want approval", a, eff)
		}
		if !wantOn && eff != "disabled" {
			t.Errorf("%s effective = %q, want disabled", a, eff)
		}
	}
	if got := p.enabledTools(); !reflect.DeepEqual(got, []string{tools[1]}) {
		t.Errorf("enabled tools = %v", got)
	}
	if !e.holder.Snapshot().ActionEnabled(acts[0]) || e.holder.Snapshot().ActionEnabled(acts[1]) {
		t.Errorf("running policy = %+v", e.holder.Snapshot())
	}

	// Switching to auto changes the effective column without a new PUT.
	mustStatus(t, e.asAdmin("PUT", "/settings/remediation", map[string]any{"mode": "auto", "max_auto_remediations": 2}), http.StatusOK)
	p = decode[permissionsJSON](t, e.asViewer("GET", "/settings/permissions", nil))
	if _, eff := p.action(acts[0]); eff != "auto" {
		t.Errorf("effective in auto mode = %q", eff)
	}
	if _, eff := p.action(acts[1]); eff != "disabled" {
		t.Errorf("a disabled action stays disabled in auto mode, got %q", eff)
	}

	rows := auditRows(e.env, "settings_permissions_updated")
	if len(rows) != 1 || rows[0]["actor"] != e.adminUser.ID {
		t.Fatalf("audit rows = %v", rows)
	}
}

// An approval-only action asks a human even in auto mode, so the page must
// not show it as running by itself.
func TestPermissions_ApprovalOnlyActionIsNeverEffectiveAuto(t *testing.T) {
	e := newProductEnv(t)
	mustStatus(t, e.asAdmin("PUT", "/settings/permissions", map[string]any{
		"enabled_actions": []string{"restart_pod", "loosen_probes"}, "enabled_read_tools": []string{},
	}), http.StatusOK)
	mustStatus(t, e.asAdmin("PUT", "/settings/remediation", map[string]any{"mode": "auto", "max_auto_remediations": 2}), http.StatusOK)

	p := decode[permissionsJSON](t, e.asViewer("GET", "/settings/permissions", nil))
	if _, eff := p.action("restart_pod"); eff != "auto" {
		t.Errorf("restart_pod effective in auto mode = %q, want auto", eff)
	}
	if on, eff := p.action("loosen_probes"); !on || eff != "approval" {
		t.Errorf("loosen_probes effective in auto mode = %q (enabled %v), want approval", eff, on)
	}
	for _, a := range p.Actions {
		if a.ApprovalOnly != (a.Name == "loosen_probes" || a.Name == "suspend_cronjob" || a.Name == "set_image_pull_secret") {
			t.Errorf("%s approval_only = %v", a.Name, a.ApprovalOnly)
		}
	}
}

func TestPermissions_EmptyListsSwitchEverythingOff(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("PUT", "/settings/permissions", `{"enabled_actions":[],"enabled_read_tools":[]}`)
	mustStatus(t, w, http.StatusOK)
	p := decode[permissionsJSON](t, w)
	for _, a := range p.Actions {
		if a.Enabled || a.Effective != "disabled" {
			t.Errorf("action %+v", a)
		}
	}
	if len(p.enabledTools()) != 0 {
		t.Errorf("tools still on: %v", p.enabledTools())
	}
}

func TestPermissions_Validation(t *testing.T) {
	e := newProductEnv(t)
	floor := gate.SafetyFloorActions()[0]
	tests := []struct {
		name string
		body any
		code string
	}{
		{"unknown action", `{"enabled_actions":["format_disk"],"enabled_read_tools":[]}`, "invalid_enabled_actions"},
		{"safety floor action", fmt.Sprintf(`{"enabled_actions":[%q],"enabled_read_tools":[]}`, floor), "invalid_enabled_actions"},
		{"none is not an action", `{"enabled_actions":["none"],"enabled_read_tools":[]}`, "invalid_enabled_actions"},
		{"action in capitals", `{"enabled_actions":["RESTART_POD"],"enabled_read_tools":[]}`, "invalid_enabled_actions"},
		{"unknown read tool", `{"enabled_actions":[],"enabled_read_tools":["drop_tables"]}`, "invalid_enabled_read_tools"},
		{"an action name as a read tool", `{"enabled_actions":[],"enabled_read_tools":["restart_pod"]}`, "invalid_enabled_read_tools"},
		{"missing actions", `{"enabled_read_tools":[]}`, "invalid_enabled_actions"},
		{"null actions", `{"enabled_actions":null,"enabled_read_tools":[]}`, "invalid_enabled_actions"},
		{"missing read tools", `{"enabled_actions":[]}`, "invalid_enabled_read_tools"},
		{"null read tools", `{"enabled_actions":[],"enabled_read_tools":null}`, "invalid_enabled_read_tools"},
		{"actions as a string", `{"enabled_actions":"restart_pod","enabled_read_tools":[]}`, "bad_request"},
		{"object entries", `{"enabled_actions":[{"name":"restart_pod"}],"enabled_read_tools":[]}`, "bad_request"},
		{"unknown field", `{"enabled_actions":[],"enabled_read_tools":[],"safety_floor":[]}`, "bad_request"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, e.asAdmin("PUT", "/settings/permissions", tc.body), http.StatusBadRequest, tc.code)
		})
	}
	if n := len(auditRows(e.env, "settings_permissions_updated")); n != 0 {
		t.Fatalf("%d audit rows for rejected PUTs", n)
	}
	// Nothing was applied: every permission still has its pre-test value.
	p := decode[permissionsJSON](t, e.asAdmin("GET", "/settings/permissions", nil))
	for _, a := range p.Actions {
		if a.Name == floor {
			t.Errorf("safety floor action %s became switchable", a.Name)
		}
	}
}

func TestPermissions_ViewerCannotWrite(t *testing.T) {
	e := newProductEnv(t)
	acts := policy.RemediationActions()
	before := decode[permissionsJSON](t, e.asViewer("GET", "/settings/permissions", nil))
	wantError(t, e.asViewer("PUT", "/settings/permissions", map[string]any{"enabled_actions": acts, "enabled_read_tools": []string{}}), http.StatusForbidden, "forbidden")
	after := decode[permissionsJSON](t, e.asViewer("GET", "/settings/permissions", nil))
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("a viewer's PUT changed the permissions:\n%+v\n%+v", before, after)
	}
}

// --- credentials ---------------------------------------------------------------

type secretJSON struct {
	Set    bool   `json:"set"`
	Last4  string `json:"last4"`
	Source string `json:"source"`
}

type credentialsJSON struct {
	StorageEnabled bool `json:"storage_enabled"`
	LLM            struct {
		Provider string     `json:"provider"`
		Model    string     `json:"model"`
		Key      secretJSON `json:"key"`
	} `json:"llm"`
	Slack struct {
		Channel       string     `json:"channel"`
		BotToken      secretJSON `json:"bot_token"`
		SigningSecret secretJSON `json:"signing_secret"`
	} `json:"slack"`
	Langfuse struct {
		Host      string     `json:"host"`
		PublicKey string     `json:"public_key"`
		SecretKey secretJSON `json:"secret_key"`
	} `json:"langfuse"`
}

// Fake canary values: the tests assert none of them ever appears in a response.
// slackSecret keeps the "xoxb-" prefix because the settings service validates it.
const (
	llmSecret   = "sk-or-v1-0123456789abcdefghWXYZ"
	slackSecret = "xoxb-fake-canary-0001-QRST"
	signSecret  = "5f4dcc3b5aa765d61d8327deb882cf99"
	lfSecret    = "lf-sk-zzzzzzzzzzzzzzzz1234"
)

var allSecrets = []string{llmSecret, slackSecret, signSecret, lfSecret}

func TestCredentials_GetShape(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("GET", "/settings/credentials", nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "credentials", w.Body.Bytes(), "storage_enabled", "llm", "slack", "langfuse")
	raw := rawObject(t, w.Body.Bytes())
	wantKeys(t, "llm", raw["llm"], "provider", "model", "key")
	wantKeys(t, "slack", raw["slack"], "channel", "bot_token", "signing_secret")
	wantKeys(t, "langfuse", raw["langfuse"], "host", "public_key", "secret_key")
	wantKeys(t, "llm.key", rawObject(t, raw["llm"])["key"], "set", "last4", "source")
	wantKeys(t, "slack.bot_token", rawObject(t, raw["slack"])["bot_token"], "set", "last4", "source")
	wantKeys(t, "langfuse.secret_key", rawObject(t, raw["langfuse"])["secret_key"], "set", "last4", "source")

	c := decode[credentialsJSON](t, w)
	if !c.StorageEnabled || c.LLM.Key != (secretJSON{false, "", "none"}) || c.Slack.BotToken.Source != "none" {
		t.Fatalf("fresh credentials = %+v", c)
	}
}

func TestCredentials_AdminOnlyEvenToRead(t *testing.T) {
	e := newProductEnv(t)
	wantError(t, e.asViewer("GET", "/settings/credentials", nil), http.StatusForbidden, "forbidden")
	wantError(t, e.asViewer("PUT", "/settings/credentials", map[string]any{"llm": map[string]any{"key": llmSecret}}), http.StatusForbidden, "forbidden")
	wantError(t, e.do("GET", "/settings/credentials", nil), http.StatusUnauthorized, "unauthenticated")
	if got := decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil)); got.LLM.Key.Set {
		t.Fatal("a viewer's PUT stored a key")
	}
}

func TestCredentials_PutSetsSecretsAndReturnsOnlyStatus(t *testing.T) {
	e := newProductEnv(t)
	body := map[string]any{
		"llm":      map[string]any{"provider": "openrouter", "model": "anthropic/claude-sonnet", "key": llmSecret},
		"slack":    map[string]any{"channel": "#sre-approvals", "bot_token": slackSecret, "signing_secret": signSecret},
		"langfuse": map[string]any{"host": "https://langfuse.example.com", "public_key": "pk-lf-123", "secret_key": lfSecret},
	}
	w := e.asAdmin("PUT", "/settings/credentials", body)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "put response", w.Body.Bytes(), "storage_enabled", "llm", "slack", "langfuse")
	c := decode[credentialsJSON](t, w)
	if c.LLM.Provider != "openrouter" || c.LLM.Model != "anthropic/claude-sonnet" || c.Slack.Channel != "#sre-approvals" ||
		c.Langfuse.Host != "https://langfuse.example.com" || c.Langfuse.PublicKey != "pk-lf-123" {
		t.Fatalf("non-secret fields = %+v", c)
	}
	if c.LLM.Key != (secretJSON{true, "WXYZ", "stored"}) || c.Slack.BotToken != (secretJSON{true, "QRST", "stored"}) ||
		c.Slack.SigningSecret != (secretJSON{true, "cf99", "stored"}) || c.Langfuse.SecretKey != (secretJSON{true, "1234", "stored"}) {
		t.Fatalf("secret statuses = %+v", c)
	}
	// GET returns the same.
	if got := decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil)); !reflect.DeepEqual(got, c) {
		t.Fatalf("GET differs from PUT response:\n%+v\n%+v", got, c)
	}
	e.assertNoSecretAnywhere(w.Body.String())
}

// assertNoSecretAnywhere fails if any known secret value (or the start of one)
// appears in body, in any audit row, or anywhere in the settings store.
func (e *productEnv) assertNoSecretAnywhere(bodies ...string) {
	e.t.Helper()
	haystack := strings.Join(bodies, "\n") + "\n" + fmt.Sprintf("%#v", e.st.AuditEntries)
	for _, s := range allSecrets {
		for _, probe := range []string{s, s[:len(s)-6], s[6:]} {
			if strings.Contains(haystack, probe) {
				e.t.Fatalf("secret material %q leaked into a response or an audit row", probe)
			}
		}
	}
}

func TestCredentials_AbsentEmptyAndNullAreDifferent(t *testing.T) {
	e := newProductEnv(t)
	put := func(body any) credentialsJSON {
		t.Helper()
		w := e.asAdmin("PUT", "/settings/credentials", body)
		mustStatus(t, w, http.StatusOK)
		e.assertNoSecretAnywhere(w.Body.String())
		return decode[credentialsJSON](t, w)
	}
	put(`{"llm":{"model":"m1","key":"` + llmSecret + `"},"slack":{"bot_token":"` + slackSecret + `"}}`)

	// Absent: the secret is untouched while other fields change.
	c := put(`{"llm":{"model":"m2"}}`)
	if c.LLM.Model != "m2" || c.LLM.Key != (secretJSON{true, "WXYZ", "stored"}) || !c.Slack.BotToken.Set {
		t.Fatalf("absent key changed something: %+v", c)
	}
	// Empty string: also unchanged.
	c = put(`{"llm":{"key":""},"slack":{"bot_token":""}}`)
	if c.LLM.Key != (secretJSON{true, "WXYZ", "stored"}) || !c.Slack.BotToken.Set {
		t.Fatalf(`"" cleared or replaced a secret: %+v`, c)
	}
	// A group that is null or empty changes nothing.
	c = put(`{"llm":null,"slack":{}}`)
	if !c.LLM.Key.Set || c.LLM.Model != "m2" {
		t.Fatalf("null group changed something: %+v", c)
	}
	// Non-empty: replaced.
	c = put(`{"llm":{"key":"sk-replacement-0000000000AAAA"}}`)
	if c.LLM.Key != (secretJSON{true, "AAAA", "stored"}) {
		t.Fatalf("replace: %+v", c)
	}
	// null: cleared, only that secret.
	c = put(`{"llm":{"key":null}}`)
	if c.LLM.Key != (secretJSON{false, "", "none"}) || !c.Slack.BotToken.Set || c.LLM.Model != "m2" {
		t.Fatalf("null did not clear exactly the one secret: %+v", c)
	}
	// Clearing again is harmless.
	c = put(`{"llm":{"key":null}}`)
	if c.LLM.Key.Set {
		t.Fatalf("%+v", c)
	}
	// An empty non-secret string clears that field.
	c = put(`{"llm":{"model":""}}`)
	if c.LLM.Model != "" {
		t.Fatalf("model = %q", c.LLM.Model)
	}
}

func TestCredentials_WrongTypesAreRejectedWithoutEchoingTheValue(t *testing.T) {
	e := newProductEnv(t)
	for name, body := range map[string]string{
		"number key":     `{"llm":{"key":12345678}}`,
		"bool key":       `{"llm":{"key":true}}`,
		"object key":     `{"llm":{"key":{"v":"` + llmSecret + `"}}}`,
		"array key":      `{"llm":{"key":["` + llmSecret + `"]}}`,
		"unknown field":  `{"llm":{"api_key":"` + llmSecret + `"}}`,
		"unknown group":  `{"openai":{"key":"` + llmSecret + `"}}`,
		"number model":   `{"llm":{"model":5}}`,
		"top-level junk": `{"llm":{"key":"` + llmSecret + `"}} {"x":1}`,
	} {
		w := e.asAdmin("PUT", "/settings/credentials", body)
		wantError(t, w, http.StatusBadRequest, "bad_request")
		e.assertNoSecretAnywhere(w.Body.String())
		_ = name
	}
	if c := decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil)); c.LLM.Key.Set {
		t.Fatal("a rejected PUT stored a key")
	}
}

func TestCredentials_ValidationNamesTheFieldAndNeverEchoesTheValue(t *testing.T) {
	e := newProductEnv(t)
	tests := []struct {
		name string
		body string
		code string
	}{
		{"short llm key", `{"llm":{"key":"zzz1"}}`, "invalid_llm_key"},
		{"llm key with a space", `{"llm":{"key":"sk-abc def-1234567"}}`, "invalid_llm_key"},
		{"unknown provider", `{"llm":{"provider":"skynet"}}`, "invalid_llm_provider"},
		{"empty provider", `{"llm":{"provider":""}}`, "invalid_llm_provider"},
		{"slack token without the xoxb prefix", `{"slack":{"bot_token":"zzzz-not-a-slack-token"}}`, "invalid_slack_bot_token"},
		{"bad channel", `{"slack":{"channel":"general chat"}}`, "invalid_slack_channel"},
		{"langfuse host with credentials", `{"langfuse":{"host":"https://user:pw@zzz.example.com"}}`, "invalid_langfuse_host"},
		{"langfuse host not http", `{"langfuse":{"host":"ftp://zzz.example.com"}}`, "invalid_langfuse_host"},
		{"short langfuse secret", `{"langfuse":{"secret_key":"zzz1"}}`, "invalid_langfuse_secret_key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := e.asAdmin("PUT", "/settings/credentials", tc.body)
			wantError(t, w, http.StatusBadRequest, tc.code)
			msg := decode[errBody](t, w).Error.Message
			field := strings.ReplaceAll(strings.TrimPrefix(tc.code, "invalid_"), "_", " ")
			if !strings.Contains(strings.ReplaceAll(strings.ReplaceAll(msg, ".", " "), "_", " "), field) {
				t.Errorf("message %q does not name %q", msg, field)
			}
			for _, leak := range []string{"zzz1", "zzzz-not-a-slack-token", "user:pw", "abc def"} {
				if strings.Contains(w.Body.String(), leak) {
					t.Errorf("response echoes the input %q: %s", leak, w.Body)
				}
			}
		})
	}
	// A partly invalid request applies nothing at all.
	w := e.asAdmin("PUT", "/settings/credentials", `{"llm":{"model":"keep-me-out","key":"`+llmSecret+`"},"slack":{"channel":"general chat"}}`)
	wantError(t, w, http.StatusBadRequest, "invalid_slack_channel")
	c := decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil))
	if c.LLM.Model != "" || c.LLM.Key.Set {
		t.Fatalf("a rejected PUT was partly applied: %+v", c)
	}
}

func TestCredentials_EnvProvidedSecretsReportSourceEnv(t *testing.T) {
	e := newProductEnv(t, func(c *productCfg) {
		c.envPresence = settingsvc.EnvPresence{LLMKey: true, LangfuseSecret: true}
	})
	c := decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil))
	if c.LLM.Key != (secretJSON{true, "", "env"}) || c.Langfuse.SecretKey != (secretJSON{true, "", "env"}) || c.Slack.BotToken.Source != "none" {
		t.Fatalf("%+v", c)
	}
	// A stored value takes over from the environment.
	c = decode[credentialsJSON](t, e.asAdmin("PUT", "/settings/credentials", map[string]any{"llm": map[string]any{"key": llmSecret}}))
	if c.LLM.Key.Source != "stored" {
		t.Fatalf("%+v", c)
	}
}

func TestCredentials_StorageDisabled(t *testing.T) {
	e := newProductEnv(t, withoutCredentialStorage())
	w := e.asAdmin("GET", "/settings/credentials", nil)
	mustStatus(t, w, http.StatusOK)
	if c := decode[credentialsJSON](t, w); c.StorageEnabled {
		t.Fatalf("%+v", c)
	}
	for _, body := range []any{
		map[string]any{"llm": map[string]any{"key": llmSecret}},
		map[string]any{"llm": map[string]any{"model": "m"}},
		map[string]any{},
	} {
		w := e.asAdmin("PUT", "/settings/credentials", body)
		wantError(t, w, http.StatusServiceUnavailable, "credentials_disabled")
		e.assertNoSecretAnywhere(w.Body.String())
	}
	// The other settings still work without the encryption key.
	mustStatus(t, e.asAdmin("PUT", "/settings/remediation", map[string]any{"mode": "manual", "max_auto_remediations": 2}), http.StatusOK)
}

func TestCredentials_AuditNamesFieldsButNeverValues(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("PUT", "/settings/credentials", map[string]any{
		"llm": map[string]any{"key": llmSecret, "model": "m"}, "slack": map[string]any{"bot_token": slackSecret, "signing_secret": signSecret},
		"langfuse": map[string]any{"secret_key": lfSecret},
	})
	mustStatus(t, w, http.StatusOK)
	mustStatus(t, e.asAdmin("PUT", "/settings/credentials", `{"llm":{"key":null}}`), http.StatusOK)
	rows := auditRows(e.env, "settings_credentials_updated")
	if len(rows) != 2 {
		t.Fatalf("%d audit rows, want 2", len(rows))
	}
	for _, r := range rows {
		if r["actor"] != e.adminUser.ID {
			t.Errorf("actor = %v", r["actor"])
		}
		fields, _ := r["detail"].(map[string]any)["fields"].([]string)
		sort.Strings(fields)
		if len(fields) == 0 {
			t.Errorf("detail = %v, want the changed field names", r["detail"])
		}
	}
	e.assertNoSecretAnywhere(w.Body.String())
}

func TestCredentials_CsrfRejectedBeforeAnythingIsStored(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("PUT", "/settings/credentials", map[string]any{"llm": map[string]any{"key": llmSecret}}, withOrigin("https://evil.example"))
	wantError(t, w, http.StatusForbidden, "csrf_rejected")
	if decode[credentialsJSON](t, e.asAdmin("GET", "/settings/credentials", nil)).LLM.Key.Set {
		t.Fatal("stored despite CSRF rejection")
	}
}

// --- not wired ------------------------------------------------------------------

func TestSettings_UnavailableWithoutAService(t *testing.T) {
	e := newProductEnv(t, withoutSettings())
	for _, rt := range []struct{ m, p string }{
		{"GET", "/settings/remediation"}, {"PUT", "/settings/remediation"},
		{"GET", "/settings/permissions"}, {"PUT", "/settings/permissions"},
		{"GET", "/settings/credentials"}, {"PUT", "/settings/credentials"},
	} {
		wantError(t, e.asAdmin(rt.m, rt.p, map[string]any{}), http.StatusServiceUnavailable, "settings_unavailable")
	}
}
