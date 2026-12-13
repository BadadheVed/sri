package settingsvc_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/settingsvc"
)

var allActions = []string{"restart_pod", "scale_deployment", "patch_resources", "rollback_deployment", "rollout_restart", "loosen_probes", "suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"}

func enabledNames(p policy.Policy) []string {
	var out []string
	for _, a := range allActions {
		if p.ActionEnabled(a) {
			out = append(out, a)
		}
	}
	return out
}

// --- LoadPolicy -----------------------------------------------------------

func TestLoadPolicy_DefaultsWhenNothingStored(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 7))
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	p := f.holder.Snapshot()
	if p.Mode != gate.ModeAuto || p.MaxAuto != 7 {
		t.Errorf("mode/max = %q/%d, want auto/7", p.Mode, p.MaxAuto)
	}
	if got := enabledNames(p); !reflect.DeepEqual(got, allActions) {
		t.Errorf("default enabled actions = %v, want every catalog action", got)
	}
}

func TestLoadPolicy_StoredValuesOverrideDefaults(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 7))
	if err := f.mem.PutSetting(ctx, "remediation", json.RawMessage(`{"mode":"manual","max_auto_remediations":9}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.mem.PutSetting(ctx, "permissions", json.RawMessage(`{"enabled_actions":["restart_pod","patch_resources"],"enabled_read_tools":["get_pod_logs"]}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	p := f.holder.Snapshot()
	if p.Mode != gate.ModeManual || p.MaxAuto != 9 {
		t.Errorf("mode/max = %q/%d, want manual/9", p.Mode, p.MaxAuto)
	}
	if got := enabledNames(p); !reflect.DeepEqual(got, []string{"restart_pod", "patch_resources"}) {
		t.Errorf("enabled = %v", got)
	}
}

// R14: a stored value that exists but is corrupt or invalid (hand-edited row,
// an older shape) must fail CLOSED, not fall back to the env defaults, because
// the defaults may be looser than what an admin had stored: remediation falls
// to manual (default cap), permissions to no actions enabled. It is logged and
// never panics. Only an ABSENT row uses the defaults.
func TestLoadPolicy_CorruptOrInvalidStoredValuesFailClosed(t *testing.T) {
	bad := map[string]map[string]string{
		"remediation": {
			"not json":        `{not json`,
			"wrong type":      `"auto"`,
			"array":           `[]`,
			"unknown mode":    `{"mode":"yolo","max_auto_remediations":5}`,
			"capitalised":     `{"mode":"Auto","max_auto_remediations":5}`,
			"max too high":    `{"mode":"auto","max_auto_remediations":99}`,
			"max zero":        `{"mode":"auto","max_auto_remediations":0}`,
			"max wrong type":  `{"mode":"auto","max_auto_remediations":"5"}`,
			"missing fields":  `{}`,
			"empty object":    `{"mode":""}`,
			"fractional max":  `{"mode":"auto","max_auto_remediations":2.5}`,
			"truncated array": `{"mode":"auto","max_auto_remediations":[`,
		},
		"permissions": {
			"not json":         `{nope`,
			"wrong type":       `5`,
			"floor action":     `{"enabled_actions":["delete_pvc"],"enabled_read_tools":[]}`,
			"none":             `{"enabled_actions":["none"],"enabled_read_tools":[]}`,
			"unknown tool":     `{"enabled_actions":[],"enabled_read_tools":["kubectl_exec"]}`,
			"missing actions":  `{"enabled_read_tools":[]}`,
			"missing tools":    `{"enabled_actions":[]}`,
			"actions are null": `{"enabled_actions":null,"enabled_read_tools":[]}`,
			"valid and floor":  `{"enabled_actions":["restart_pod","delete_node"],"enabled_read_tools":["get_pod_logs"]}`,
		},
	}
	for key, cases := range bad {
		for name, raw := range cases {
			t.Run(key+"/"+name, func(t *testing.T) {
				logs := captureLogs(t)
				// Defaults are deliberately the loosest: auto, every action on.
				f := newFixture(t, withDefaults(gate.ModeAuto, 4))
				f.fl.set(func() { f.fl.rawSettings[key] = raw })
				// Start from something else so "unchanged" is distinguishable.
				f.holder.Set(policy.New(gate.ModeAuto, 20, []string{"restart_pod"}))

				if err := f.svc.LoadPolicy(ctx); err != nil {
					t.Fatalf("LoadPolicy should absorb a bad stored value, got %v", err)
				}
				if out := logs.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "key="+key) {
					t.Errorf("a bad stored %s value must be logged at error level, got %q", key, out)
				}
				p := f.holder.Snapshot()
				r, err := f.svc.Remediation(ctx)
				if err != nil {
					t.Fatal(err)
				}
				perms, err := f.svc.Permissions(ctx)
				if err != nil {
					t.Fatal(err)
				}

				switch key {
				case "remediation":
					if p.Mode != gate.ModeManual || p.MaxAuto != 4 {
						t.Errorf("mode/max = %q/%d, want fail-closed manual with the default cap 4", p.Mode, p.MaxAuto)
					}
					if got := enabledNames(p); !reflect.DeepEqual(got, allActions) {
						t.Errorf("a bad remediation row must not touch permissions, enabled = %v", got)
					}
					if r != (settingsvc.RemediationSettings{Mode: "manual", MaxAutoRemediations: 4, Source: "stored"}) {
						t.Errorf("Remediation() = %+v, want what is enforced: manual/4 from the stored row", r)
					}
					for _, a := range perms.Actions {
						want := "approval"
						if a.Name == "cleanup_failed_pod" {
							want = "disabled" // never asks, so manual mode means it does nothing
						}
						if a.Effective != want {
							t.Errorf("%s effective = %s, want %s", a.Name, a.Effective, want)
						}
					}
				case "permissions":
					if p.Mode != gate.ModeAuto || p.MaxAuto != 4 {
						t.Errorf("a bad permissions row must not touch remediation, got %q/%d", p.Mode, p.MaxAuto)
					}
					if got := enabledNames(p); len(got) != 0 {
						t.Errorf("enabled = %v, want no actions enabled", got)
					}
					if r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 4, Source: "default"}) {
						t.Errorf("Remediation() = %+v", r)
					}
					for _, a := range perms.Actions {
						if a.Enabled || a.Effective != "disabled" {
							t.Errorf("%+v, want disabled", a)
						}
					}
					for _, rt := range perms.ReadTools {
						if !rt.Enabled {
							t.Errorf("read tool %s should stay enabled when permissions are unreadable", rt.Name)
						}
					}
				}
			})
		}
	}
}

// An admin repairs a bad row by writing a new one; the audit "from" reports
// the fail-closed values that were actually in force.
func TestSetRemediation_RepairsAnInvalidStoredRow(t *testing.T) {
	captureLogs(t)
	f := newFixture(t, withDefaults(gate.ModeAuto, 4))
	if err := f.mem.PutSetting(ctx, "remediation", json.RawMessage(`{"mode":"yolo","max_auto_remediations":5}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if p := f.holder.Snapshot(); p.Mode != gate.ModeManual {
		t.Fatalf("mode = %q, want fail-closed manual", p.Mode)
	}

	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 6}); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 6, Source: "stored"}) {
		t.Errorf("Remediation() = %+v", r)
	}
	if p := f.holder.Snapshot(); p.Mode != gate.ModeAuto || p.MaxAuto != 6 {
		t.Errorf("holder = %q/%d, want auto/6", p.Mode, p.MaxAuto)
	}
	want := `{"from":{"max_auto_remediations":4,"mode":"manual"},"to":{"max_auto_remediations":6,"mode":"auto"}}`
	if got := mustJSON(t, f.mem.AuditEntries[0].Detail); got != want {
		t.Errorf("audit detail\n got %s\nwant %s", got, want)
	}
}

// A repaired permissions row leaves the fail-closed state too, and the audit
// diff starts from "nothing enabled".
func TestSetPermissions_RepairsAnInvalidStoredRow(t *testing.T) {
	captureLogs(t)
	f := newFixture(t)
	if err := f.mem.PutSetting(ctx, "permissions", json.RawMessage(`{"enabled_actions":["delete_pvc"],"enabled_read_tools":[]}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if got := enabledNames(f.holder.Snapshot()); len(got) != 0 {
		t.Fatalf("enabled = %v, want none", got)
	}
	if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{"describe_pod"}); err != nil {
		t.Fatal(err)
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, []string{"restart_pod"}) {
		t.Errorf("enabled = %v", got)
	}
	want := `{"actions_added":["restart_pod"],"actions_removed":[],"read_tools_added":[],"read_tools_removed":["cluster_overview","describe_cronjob","describe_deployment","get_pod_events","get_pod_logs","list_deployments","list_namespaces","list_nodes","list_pods","list_pull_secret_candidates"]}`
	// Read tools were all enabled while the row was unreadable, so narrowing
	// them to describe_pod removes the other nine.
	if got := mustJSON(t, f.mem.AuditEntries[0].Detail); got != want {
		t.Errorf("audit detail\n got %s\nwant %s", got, want)
	}
}

// JSON null is how a rollback un-sets a key the store cannot delete, so it
// reads as "not stored" and is not an error worth logging.
func TestLoadPolicy_StoredNullMeansNotSet(t *testing.T) {
	logs := captureLogs(t)
	f := newFixture(t, withDefaults(gate.ModeAuto, 6))
	f.fl.set(func() { f.fl.rawSettings["remediation"] = "null"; f.fl.rawSettings["permissions"] = "null" })
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 6, Source: "default"}) {
		t.Errorf("Remediation() = %+v", r)
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, allActions) {
		t.Errorf("enabled = %v", got)
	}
	if logs.String() != "" {
		t.Errorf("a null placeholder should not log: %q", logs.String())
	}
}

func TestLoadPolicy_InvalidDefaultsAreSanitisedFailClosed(t *testing.T) {
	cases := []settingsvc.Defaults{
		{Mode: "", MaxAuto: 0},
		{Mode: "yolo", MaxAuto: 500},
		{Mode: "AUTO", MaxAuto: -3},
	}
	for _, d := range cases {
		f := newFixture(t, withDefaults(d.Mode, d.MaxAuto))
		if err := f.svc.LoadPolicy(ctx); err != nil {
			t.Fatal(err)
		}
		p := f.holder.Snapshot()
		if p.Mode != gate.ModeManual || p.MaxAuto != 5 {
			t.Errorf("defaults %+v produced %q/%d, want manual/5", d, p.Mode, p.MaxAuto)
		}
	}
}

func TestLoadPolicy_StoreErrorLeavesHolderFailClosed(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 5))
	f.fl.set(func() { f.fl.getErr = errors.New("db down") })
	if err := f.svc.LoadPolicy(ctx); err == nil {
		t.Fatal("expected the store error to be returned")
	}
	p := f.holder.Snapshot()
	if p.Mode != gate.ModeManual || len(enabledNames(p)) != 0 {
		t.Errorf("holder should stay fail-closed after a failed load, got %+v", p)
	}
}

// --- Remediation ----------------------------------------------------------

func TestRemediation_ReportsDefaultsThenStored(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 6))
	r, err := f.svc.Remediation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 6, Source: "default"}
	if r != want {
		t.Errorf("Remediation() = %+v, want %+v", r, want)
	}
	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 3}); err != nil {
		t.Fatal(err)
	}
	r, _ = f.svc.Remediation(ctx)
	want = settingsvc.RemediationSettings{Mode: "manual", MaxAutoRemediations: 3, Source: "stored"}
	if r != want {
		t.Errorf("Remediation() = %+v, want %+v", r, want)
	}
	if got := mustJSON(t, r); got != `{"mode":"manual","max_auto_remediations":3,"source":"stored"}` {
		t.Errorf("wire shape = %s", got)
	}
}

func TestSetRemediation_Validation(t *testing.T) {
	cases := []struct {
		name    string
		in      settingsvc.RemediationInput
		field   string
		wantErr bool
	}{
		{"auto min", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 1}, "", false},
		{"manual max", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 20}, "", false},
		{"empty mode", settingsvc.RemediationInput{Mode: "", MaxAutoRemediations: 5}, "mode", true},
		{"capitalised", settingsvc.RemediationInput{Mode: "Auto", MaxAutoRemediations: 5}, "mode", true},
		{"upper", settingsvc.RemediationInput{Mode: "MANUAL", MaxAutoRemediations: 5}, "mode", true},
		{"padded", settingsvc.RemediationInput{Mode: " auto", MaxAutoRemediations: 5}, "mode", true},
		{"unknown", settingsvc.RemediationInput{Mode: "yolo", MaxAutoRemediations: 5}, "mode", true},
		{"zero max", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 0}, "max_auto_remediations", true},
		{"negative max", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: -1}, "max_auto_remediations", true},
		{"21", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 21}, "max_auto_remediations", true},
		{"huge", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 1 << 30}, "max_auto_remediations", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, withDefaults(gate.ModeManual, 5))
			if err := f.svc.LoadPolicy(ctx); err != nil {
				t.Fatal(err)
			}
			before := f.holder.Snapshot()

			err := f.svc.SetRemediation(ctx, "u1", c.in)
			if !c.wantErr {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, settingsvc.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			var ve *settingsvc.ValidationError
			if !errors.As(err, &ve) || ve.Field != c.field || ve.Message == "" {
				t.Fatalf("want *ValidationError for %q, got %#v", c.field, ve)
			}
			// A rejected write changes nothing.
			if len(f.mem.AuditEntries) != 0 {
				t.Error("rejected write produced an audit entry")
			}
			if r, _ := f.svc.Remediation(ctx); r.Source != "default" {
				t.Errorf("rejected write was persisted: %+v", r)
			}
			if !reflect.DeepEqual(f.holder.Snapshot(), before) {
				t.Error("rejected write changed the holder")
			}
		})
	}
}

func TestSetRemediation_PersistsAuditsAndSwapsHolder(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeManual, 5))
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetRemediation(ctx, "user-42", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 8}); err != nil {
		t.Fatal(err)
	}

	raw, found, err := f.mem.GetSetting(ctx, "remediation")
	if err != nil || !found {
		t.Fatalf("remediation not stored: found=%v err=%v", found, err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil || stored["mode"] != "auto" || stored["max_auto_remediations"] != float64(8) {
		t.Errorf("stored value = %s", raw)
	}

	if len(f.mem.AuditEntries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(f.mem.AuditEntries))
	}
	e := f.mem.AuditEntries[0]
	if e.EventType != "settings_remediation_updated" || e.Actor != "user-42" || e.IncidentID != "" {
		t.Errorf("audit entry = %+v", e)
	}
	detail := mustJSON(t, e.Detail)
	if detail != `{"from":{"max_auto_remediations":5,"mode":"manual"},"to":{"max_auto_remediations":8,"mode":"auto"}}` {
		t.Errorf("audit detail = %s", detail)
	}

	p := f.holder.Snapshot()
	if p.Mode != gate.ModeAuto || p.MaxAuto != 8 {
		t.Errorf("holder = %q/%d, want auto/8", p.Mode, p.MaxAuto)
	}
}

func TestSetRemediation_KeepsStoredPermissionsInTheHolder(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{"get_pod_logs"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 2}); err != nil {
		t.Fatal(err)
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, []string{"restart_pod"}) {
		t.Errorf("enabled after remediation change = %v, want [restart_pod]", got)
	}
}

// Documented choice: persist then audit; if the audit write fails the setting
// is rolled back to what it was and the holder is never swapped, so the
// database, the holder and the audit log all agree.
func TestSetRemediation_AuditFailureRollsBackAndDoesNotSwap(t *testing.T) {
	t.Run("nothing stored before", func(t *testing.T) {
		f := newFixture(t, withDefaults(gate.ModeManual, 5))
		_ = f.svc.LoadPolicy(ctx)
		f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })

		err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 9})
		if err == nil || errors.Is(err, settingsvc.ErrInvalid) {
			t.Fatalf("err = %v, want a non-validation error", err)
		}
		if !strings.Contains(err.Error(), "audit down") {
			t.Errorf("audit error should be surfaced, got %v", err)
		}
		if p := f.holder.Snapshot(); p.Mode != gate.ModeManual || p.MaxAuto != 5 {
			t.Errorf("holder swapped despite audit failure: %q/%d", p.Mode, p.MaxAuto)
		}
		if r, _ := f.svc.Remediation(ctx); r.Source != "default" || r.Mode != "manual" {
			t.Errorf("setting not rolled back: %+v", r)
		}
	})
	t.Run("previous value restored", func(t *testing.T) {
		f := newFixture(t, withDefaults(gate.ModeManual, 5))
		if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 3}); err != nil {
			t.Fatal(err)
		}
		f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })

		if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 12}); err == nil {
			t.Fatal("expected an error")
		}
		if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 3, Source: "stored"}) {
			t.Errorf("setting not restored: %+v", r)
		}
		if p := f.holder.Snapshot(); p.Mode != gate.ModeAuto || p.MaxAuto != 3 {
			t.Errorf("holder = %q/%d, want auto/3", p.Mode, p.MaxAuto)
		}
	})
	t.Run("rollback also fails", func(t *testing.T) {
		logs := captureLogs(t)
		f := newFixture(t, withDefaults(gate.ModeManual, 5))
		_ = f.svc.LoadPolicy(ctx)
		f.fl.set(func() {
			f.fl.auditErr = errors.New("audit down")
			n := 0
			f.fl.failPutSetting = func(string, json.RawMessage) bool { n++; return n >= 2 } // first put ok, rollback put fails
		})
		err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 9})
		if err == nil || !strings.Contains(err.Error(), "audit down") {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), "could not be rolled back") {
			t.Errorf("the caller must be told the rollback failed: %v", err)
		}
		if !strings.Contains(logs.String(), "rollback failed") {
			t.Errorf("a failed rollback must be logged, got %q", logs.String())
		}
		if p := f.holder.Snapshot(); p.Mode != gate.ModeManual {
			t.Errorf("holder swapped although the change is unaudited: %q", p.Mode)
		}
	})
}

func TestSetRemediation_PersistFailureAuditsNothingAndKeepsHolder(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeManual, 5))
	_ = f.svc.LoadPolicy(ctx)
	f.fl.set(func() { f.fl.putSettingErr = errors.New("disk full") })
	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 9}); err == nil {
		t.Fatal("expected an error")
	}
	if len(f.mem.AuditEntries) != 0 {
		t.Error("audited a write that never happened")
	}
	if f.holder.Snapshot().Mode != gate.ModeManual {
		t.Error("holder swapped although persisting failed")
	}
}

// --- Permissions ----------------------------------------------------------

func TestPermissions_Defaults(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 5))
	p, err := f.svc.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range p.Actions {
		names = append(names, a.Name)
		// An approval-only action still asks in auto mode.
		wantEffective := "auto"
		approvalOnly := a.Name == "loosen_probes" || a.Name == "suspend_cronjob" || a.Name == "set_image_pull_secret"
		if approvalOnly {
			wantEffective = "approval"
		}
		if !a.Enabled || a.Effective != wantEffective || a.ApprovalOnly != approvalOnly {
			t.Errorf("default action %+v, want enabled, %s in auto mode, approval_only only for loosen_probes and suspend_cronjob", a, wantEffective)
		}
	}
	if !reflect.DeepEqual(names, allActions) {
		t.Errorf("action order = %v", names)
	}
	var tools []string
	for _, rt := range p.ReadTools {
		tools = append(tools, rt.Name)
		if !rt.Enabled {
			t.Errorf("read tool %s should default to enabled", rt.Name)
		}
	}
	if want := []string{"get_pod_logs", "get_pod_events", "describe_pod", "describe_deployment", "describe_cronjob", "list_pull_secret_candidates", "cluster_overview", "list_namespaces", "list_pods", "list_deployments", "list_nodes"}; !reflect.DeepEqual(tools, want) {
		t.Errorf("read tools = %v, want %v", tools, want)
	}
	if !reflect.DeepEqual(p.SafetyFloor, gate.SafetyFloorActions()) {
		t.Errorf("safety floor = %v", p.SafetyFloor)
	}
}

func TestPermissions_WireShape(t *testing.T) {
	f := newFixture(t)
	p, _ := f.svc.Permissions(ctx)
	got := mustJSON(t, p)
	want := `{"actions":[{"name":"restart_pod","label":"Restart one crash-looping pod so its controller recreates it","enabled":true,"effective":"approval","approval_only":false},` +
		`{"name":"scale_deployment","label":"Change a deployment's replica count","enabled":true,"effective":"approval","approval_only":false},` +
		`{"name":"patch_resources","label":"Raise CPU or memory limits","enabled":true,"effective":"approval","approval_only":false},` +
		`{"name":"rollback_deployment","label":"Return a deployment to its previous revision","enabled":true,"effective":"approval","approval_only":false},` +
		`{"name":"rollout_restart","label":"Restart all pods of a deployment, one batch at a time","enabled":true,"effective":"approval","approval_only":false},` +
		`{"name":"loosen_probes","label":"Relax a deployment's health-check timing (always asks first)","enabled":true,"effective":"approval","approval_only":true},` +
		`{"name":"suspend_cronjob","label":"Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)","enabled":true,"effective":"approval","approval_only":true},` +
		`{"name":"set_image_pull_secret","label":"Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)","enabled":true,"effective":"approval","approval_only":true},` +
		`{"name":"cleanup_failed_pod","label":"Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)","enabled":true,"effective":"disabled","approval_only":false}],` +
		`"read_tools":[{"name":"get_pod_logs","enabled":true},{"name":"get_pod_events","enabled":true},` +
		`{"name":"describe_pod","enabled":true},{"name":"describe_deployment","enabled":true},{"name":"describe_cronjob","enabled":true},{"name":"list_pull_secret_candidates","enabled":true},` +
		`{"name":"cluster_overview","enabled":true},{"name":"list_namespaces","enabled":true},` +
		`{"name":"list_pods","enabled":true},{"name":"list_deployments","enabled":true},{"name":"list_nodes","enabled":true}],` +
		`"safety_floor":["delete_node","delete_pvc","scale_to_zero"],"read_tools_enforced":false}`
	if got != want {
		t.Errorf("wire shape\n got %s\nwant %s", got, want)
	}
}

// The read-tool switches only reach ai/ through /internal/runtime-config, which
// needs RUNTIME_CONFIG_TOKEN. Without it they are advisory, and the settings
// service says so rather than letting the page imply they are enforced.
func TestPermissions_ReadToolsEnforcedOnlyWithARuntimeConfigToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  settingsvc.EnvPresence
		want bool
	}{
		{"no runtime-config token", settingsvc.EnvPresence{}, false},
		{"a runtime-config token", settingsvc.EnvPresence{RuntimeConfigToken: true}, true},
		{"other env alone does not count", settingsvc.EnvPresence{LLMKey: true, SlackChannel: "#x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(o *opts) { o.env = tc.env })
			p, err := f.svc.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if p.ReadToolsEnforced != tc.want {
				t.Fatalf("ReadToolsEnforced = %v, want %v", p.ReadToolsEnforced, tc.want)
			}
			if !strings.Contains(mustJSON(t, p), `"read_tools_enforced":`+map[bool]string{true: "true", false: "false"}[tc.want]) {
				t.Fatalf("wire JSON lacks read_tools_enforced=%v: %s", tc.want, mustJSON(t, p))
			}
			// Saving permissions does not change it.
			if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{"describe_pod"}); err != nil {
				t.Fatal(err)
			}
			if p, _ = f.svc.Permissions(ctx); p.ReadToolsEnforced != tc.want {
				t.Fatalf("after SetPermissions ReadToolsEnforced = %v, want %v", p.ReadToolsEnforced, tc.want)
			}
		})
	}
}

func TestPermissions_SafetyFloorIsACopy(t *testing.T) {
	f := newFixture(t)
	p, _ := f.svc.Permissions(ctx)
	p.SafetyFloor[0] = "tampered"
	p2, _ := f.svc.Permissions(ctx)
	if p2.SafetyFloor[0] == "tampered" || !gate.IsInSafetyFloor("delete_node") {
		t.Error("mutating the returned floor changed state")
	}
}

func TestPermissions_EffectiveForEveryModeAndEnabledCombination(t *testing.T) {
	for _, mode := range []string{"auto", "manual"} {
		for _, enabled := range [][]string{{}, {"restart_pod"}, {"scale_deployment", "rollback_deployment"}, allActions} {
			f := newFixture(t)
			if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: mode, MaxAutoRemediations: 5}); err != nil {
				t.Fatal(err)
			}
			if err := f.svc.SetPermissions(ctx, "u1", enabled, nil); err != nil {
				t.Fatal(err)
			}
			p, err := f.svc.Permissions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			on := map[string]bool{}
			for _, n := range enabled {
				on[n] = true
			}
			for _, a := range p.Actions {
				want := "disabled"
				if on[a.Name] {
					want = "approval"
					// loosen_probes and suspend_cronjob ask a human even in auto mode.
					if mode == "auto" && a.Name != "loosen_probes" && a.Name != "suspend_cronjob" && a.Name != "set_image_pull_secret" {
						want = "auto"
					}
					// cleanup_failed_pod never asks: in manual mode it neither runs
					// nor waits for a human, so "approval" would be a lie.
					if a.Name == "cleanup_failed_pod" && mode != "auto" {
						want = "disabled"
					}
				}
				if a.Enabled != on[a.Name] || a.Effective != want {
					t.Errorf("mode=%s enabled=%v: %s = %+v, want enabled=%v effective=%s", mode, enabled, a.Name, a, on[a.Name], want)
				}
			}
			for _, rt := range p.ReadTools {
				if rt.Enabled {
					t.Errorf("read tool %s should be off after passing no read tools", rt.Name)
				}
			}
		}
	}
}

func TestSetPermissions_PersistsAuditsAndSwapsHolder(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 5))
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	// Input order and duplicates must not matter.
	err := f.svc.SetPermissions(ctx, "user-7",
		[]string{"rollback_deployment", "restart_pod", "restart_pod"},
		[]string{"describe_pod", "get_pod_logs"})
	if err != nil {
		t.Fatal(err)
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, []string{"restart_pod", "rollback_deployment"}) {
		t.Errorf("holder enabled = %v", got)
	}
	p, _ := f.svc.Permissions(ctx)
	var onActions, onTools []string
	for _, a := range p.Actions {
		if a.Enabled {
			onActions = append(onActions, a.Name)
		}
	}
	for _, rt := range p.ReadTools {
		if rt.Enabled {
			onTools = append(onTools, rt.Name)
		}
	}
	if !reflect.DeepEqual(onActions, []string{"restart_pod", "rollback_deployment"}) || !reflect.DeepEqual(onTools, []string{"get_pod_logs", "describe_pod"}) {
		t.Errorf("stored permissions: actions=%v tools=%v", onActions, onTools)
	}

	if len(f.mem.AuditEntries) != 1 {
		t.Fatalf("audit entries = %d", len(f.mem.AuditEntries))
	}
	e := f.mem.AuditEntries[0]
	if e.EventType != "settings_permissions_updated" || e.Actor != "user-7" {
		t.Errorf("audit entry = %+v", e)
	}
	want := `{"actions_added":[],"actions_removed":["cleanup_failed_pod","loosen_probes","patch_resources","rollout_restart","scale_deployment","set_image_pull_secret","suspend_cronjob"],` +
		`"read_tools_added":[],"read_tools_removed":["cluster_overview","describe_cronjob","describe_deployment","get_pod_events",` +
		`"list_deployments","list_namespaces","list_nodes","list_pods","list_pull_secret_candidates"]}`
	if got := mustJSON(t, e.Detail); got != want {
		t.Errorf("audit detail\n got %s\nwant %s", got, want)
	}
}

func TestSetPermissions_AcceptsEachClusterStateTool(t *testing.T) {
	f := newFixture(t)
	tools := []string{"cluster_overview", "list_namespaces", "list_pods", "list_deployments", "list_nodes"}
	for _, name := range tools {
		if err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{name}); err != nil {
			t.Errorf("read tool %s rejected: %v", name, err)
		}
	}
	rc, err := f.svc.RuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"list_nodes"}; !reflect.DeepEqual(rc.EnabledReadTools, want) {
		t.Errorf("ai/ would be given %v, want %v", rc.EnabledReadTools, want)
	}
}

func TestSetPermissions_AuditListsAdditions(t *testing.T) {
	f := newFixture(t)
	if err := f.svc.SetPermissions(ctx, "u1", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetPermissions(ctx, "u1", []string{"scale_deployment"}, []string{"describe_pod"}); err != nil {
		t.Fatal(err)
	}
	got := mustJSON(t, f.mem.AuditEntries[1].Detail)
	want := `{"actions_added":["scale_deployment"],"actions_removed":[],"read_tools_added":["describe_pod"],"read_tools_removed":[]}`
	if got != want {
		t.Errorf("audit detail\n got %s\nwant %s", got, want)
	}
}

func TestSetPermissions_RejectsUnknownNames(t *testing.T) {
	cases := []struct {
		name    string
		actions []string
		tools   []string
		field   string
		offend  string
	}{
		{"safety floor delete_pvc", []string{"delete_pvc"}, nil, "enabled_actions", "delete_pvc"},
		{"safety floor scale_to_zero", []string{"restart_pod", "scale_to_zero"}, nil, "enabled_actions", "scale_to_zero"},
		{"safety floor delete_node", []string{"delete_node"}, nil, "enabled_actions", "delete_node"},
		{"none", []string{"none"}, nil, "enabled_actions", "none"},
		{"typo", []string{"restart_pods"}, nil, "enabled_actions", "restart_pods"},
		{"wrong case", []string{"Restart_Pod"}, nil, "enabled_actions", "Restart_Pod"},
		{"empty name", []string{""}, nil, "enabled_actions", ""},
		{"read tool as action", []string{"get_pod_logs"}, nil, "enabled_actions", "get_pod_logs"},
		{"unknown tool", nil, []string{"kubectl_exec"}, "enabled_read_tools", "kubectl_exec"},
		{"action as read tool", nil, []string{"restart_pod"}, "enabled_read_tools", "restart_pod"},
		{"none as tool", nil, []string{"none"}, "enabled_read_tools", "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			_ = f.svc.LoadPolicy(ctx)
			before := f.holder.Snapshot()

			err := f.svc.SetPermissions(ctx, "u1", c.actions, c.tools)
			if !errors.Is(err, settingsvc.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			var ve *settingsvc.ValidationError
			if !errors.As(err, &ve) || ve.Field != c.field {
				t.Fatalf("validation error = %#v, want field %q", ve, c.field)
			}
			if c.offend != "" && !strings.Contains(ve.Message, c.offend) {
				t.Errorf("message %q should name the offender %q", ve.Message, c.offend)
			}
			if len(f.mem.AuditEntries) != 0 {
				t.Error("rejected write produced an audit entry")
			}
			if !reflect.DeepEqual(f.holder.Snapshot(), before) {
				t.Error("rejected write changed the holder")
			}
			p, _ := f.svc.Permissions(ctx)
			for _, a := range p.Actions {
				if !a.Enabled {
					t.Errorf("rejected write changed stored permissions: %+v", a)
				}
			}
		})
	}
}

func TestSetPermissions_OffenderNameIsBoundedInTheMessage(t *testing.T) {
	f := newFixture(t)
	huge := strings.Repeat("x", 10_000)
	err := f.svc.SetPermissions(ctx, "u1", []string{huge}, nil)
	var ve *settingsvc.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v", err)
	}
	if len(ve.Message) > 300 {
		t.Errorf("message is %d bytes; user input must be truncated", len(ve.Message))
	}
}

func TestSetPermissions_AuditFailureRollsBackAndDoesNotSwap(t *testing.T) {
	f := newFixture(t)
	_ = f.svc.LoadPolicy(ctx)
	f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })

	err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, []string{"get_pod_logs"})
	if err == nil || !strings.Contains(err.Error(), "audit down") {
		t.Fatalf("err = %v", err)
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, allActions) {
		t.Errorf("holder swapped despite audit failure: %v", got)
	}
	p, _ := f.svc.Permissions(ctx)
	for _, a := range p.Actions {
		if !a.Enabled {
			t.Errorf("permissions not rolled back: %+v", a)
		}
	}
	for _, rt := range p.ReadTools {
		if !rt.Enabled {
			t.Errorf("read tools not rolled back: %+v", rt)
		}
	}
}

func TestSetPermissions_PersistFailureKeepsHolder(t *testing.T) {
	f := newFixture(t)
	_ = f.svc.LoadPolicy(ctx)
	f.fl.set(func() { f.fl.putSettingErr = errors.New("disk full") })
	if err := f.svc.SetPermissions(ctx, "u1", nil, nil); err == nil {
		t.Fatal("expected an error")
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, allActions) {
		t.Errorf("holder = %v", got)
	}
	if len(f.mem.AuditEntries) != 0 {
		t.Error("audited a write that never happened")
	}
}

func TestPermissions_ChangingModeChangesEffective(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 5))
	p, _ := f.svc.Permissions(ctx)
	if p.Actions[0].Effective != "auto" {
		t.Fatalf("effective = %s", p.Actions[0].Effective)
	}
	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 5}); err != nil {
		t.Fatal(err)
	}
	p, _ = f.svc.Permissions(ctx)
	if p.Actions[0].Effective != "approval" {
		t.Errorf("effective after switching to manual = %s", p.Actions[0].Effective)
	}
}

func TestConcurrentWritersAndReaders(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeManual, 5))
	_ = f.svc.LoadPolicy(ctx)
	done := make(chan struct{})
	for w := 0; w < 4; w++ {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := 0; i < 40; i++ {
				mode := "auto"
				if i%2 == 0 {
					mode = "manual"
				}
				_ = f.svc.SetRemediation(ctx, "u", settingsvc.RemediationInput{Mode: mode, MaxAutoRemediations: 1 + i%20})
				_ = f.svc.SetPermissions(ctx, "u", allActions[:1+i%4], nil)
				_ = f.svc.LoadPolicy(ctx)
				_, _ = f.svc.Permissions(ctx)
				_, _ = f.svc.Remediation(ctx)
				_ = f.holder.Snapshot()
			}
		}()
	}
	for w := 0; w < 4; w++ {
		<-done
	}

	// Writers swap the holder under the same lock that orders their writes, so
	// whatever they left in the store is exactly what the holder enforces.
	rebuilt := policy.NewHolder(policy.FailClosed())
	other := settingsvc.New(f.mem, newBox(t), rebuilt, settingsvc.Defaults{Mode: gate.ModeManual, MaxAuto: 5}, settingsvc.EnvPresence{})
	if err := other.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := f.holder.Snapshot(), rebuilt.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("holder diverged from the store after concurrent writers\n holder %+v\n store  %+v", got, want)
	}
}

// --- writes that fail ambiguously, and cancelled requests ----------------------

// A timeout can fire after the row landed. The restore is registered before
// the write is issued, so even then the old value comes back, and the error
// only claims a rollback that really happened.
func TestSetRemediation_WriteThatCommitsThenErrorsIsRolledBack(t *testing.T) {
	t.Run("first ever write", func(t *testing.T) {
		f := newFixture(t, withDefaults(gate.ModeManual, 5))
		_ = f.svc.LoadPolicy(ctx)
		f.fl.set(func() { f.fl.commitThenErrSetting = errors.New("deadline exceeded after commit") })

		err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 9})
		if err == nil || !strings.Contains(err.Error(), "deadline exceeded after commit") || !strings.Contains(err.Error(), "was rolled back") {
			t.Fatalf("err = %v", err)
		}
		if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "manual", MaxAutoRemediations: 5, Source: "default"}) {
			t.Errorf("the committed row survived: %+v", r)
		}
		if p := f.holder.Snapshot(); p.Mode != gate.ModeManual {
			t.Errorf("holder = %q", p.Mode)
		}
		if len(f.mem.AuditEntries) != 0 {
			t.Error("audited a write that was rolled back")
		}
	})
	t.Run("replacing a stored value", func(t *testing.T) {
		f := newFixture(t, withDefaults(gate.ModeManual, 5))
		if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 3}); err != nil {
			t.Fatal(err)
		}
		f.fl.set(func() { f.fl.commitThenErrSetting = errors.New("deadline exceeded after commit") })
		if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 12}); err == nil {
			t.Fatal("expected an error")
		}
		if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 3, Source: "stored"}) {
			t.Errorf("not restored: %+v", r)
		}
		if p := f.holder.Snapshot(); p.Mode != gate.ModeAuto || p.MaxAuto != 3 {
			t.Errorf("holder = %q/%d", p.Mode, p.MaxAuto)
		}
	})
}

func TestSetPermissions_WriteThatCommitsThenErrorsIsRolledBack(t *testing.T) {
	f := newFixture(t)
	_ = f.svc.LoadPolicy(ctx)
	f.fl.set(func() { f.fl.commitThenErrSetting = errors.New("deadline exceeded after commit") })
	err := f.svc.SetPermissions(ctx, "u1", []string{"restart_pod"}, nil)
	if err == nil || !strings.Contains(err.Error(), "was rolled back") {
		t.Fatalf("err = %v", err)
	}
	p, _ := f.svc.Permissions(ctx)
	for _, a := range p.Actions {
		if !a.Enabled {
			t.Errorf("committed row survived the failed write: %+v", a)
		}
	}
	if got := enabledNames(f.holder.Snapshot()); !reflect.DeepEqual(got, allActions) {
		t.Errorf("holder = %v", got)
	}
}

// When nothing was attempted (the read that precedes the write fails) the
// error must not claim a rollback.
func TestSetRemediation_ReadFailureBeforeAnyWriteClaimsNoRollback(t *testing.T) {
	f := newFixture(t)
	// SetRemediation loads remediation and permissions (calls 1 and 2), then
	// putSetting reads the previous value (call 3): fail that one.
	f.fl.set(func() { f.fl.getErrAtCall, f.fl.getErrAt = 3, errors.New("db down") })
	err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 3})
	if err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "rolled back") {
		t.Errorf("claims a rollback although nothing was written: %v", err)
	}
	if len(f.mem.AuditEntries) != 0 {
		t.Error("audited a write that never happened")
	}
}

// Compensating writes use a context detached from the request: a client that
// hangs up mid-write must not strand a half-applied change.
func TestSetRemediation_RollbackSurvivesACancelledRequestContext(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeManual, 5))
	if err := f.svc.SetRemediation(ctx, "u1", settingsvc.RemediationInput{Mode: "auto", MaxAutoRemediations: 3}); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.fl.set(func() {
		f.fl.onAudit = func(context.Context) error {
			cancel() // the client goes away while the audit write is in flight
			return errors.New("audit write interrupted")
		}
	})

	err := f.svc.SetRemediation(rctx, "u1", settingsvc.RemediationInput{Mode: "manual", MaxAutoRemediations: 12})
	if err == nil || !strings.Contains(err.Error(), "was rolled back") {
		t.Fatalf("err = %v, want a confirmed rollback", err)
	}
	if r, _ := f.svc.Remediation(ctx); r != (settingsvc.RemediationSettings{Mode: "auto", MaxAutoRemediations: 3, Source: "stored"}) {
		t.Errorf("setting stranded after cancellation: %+v", r)
	}
	if p := f.holder.Snapshot(); p.Mode != gate.ModeAuto || p.MaxAuto != 3 {
		t.Errorf("holder = %q/%d", p.Mode, p.MaxAuto)
	}
}

func TestSetPermissions_RollbackSurvivesACancelledRequestContext(t *testing.T) {
	f := newFixture(t)
	_ = f.svc.LoadPolicy(ctx)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.fl.set(func() {
		f.fl.onAudit = func(context.Context) error { cancel(); return errors.New("audit write interrupted") }
	})
	err := f.svc.SetPermissions(rctx, "u1", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "was rolled back") {
		t.Fatalf("err = %v", err)
	}
	p, _ := f.svc.Permissions(ctx)
	for _, a := range p.Actions {
		if !a.Enabled {
			t.Errorf("permissions stranded after cancellation: %+v", a)
		}
	}
}

// An install that saved its permissions before suspend_cronjob,
// set_image_pull_secret, cleanup_failed_pod, describe_cronjob and list_pull_secret_candidates existed keeps exactly what it stored: the new action and the
// new read tool stay off until an admin ticks them. A fresh install (nothing
// stored) gets both, like every other catalog entry.
func TestLoadPolicy_ASavedRowDoesNotSilentlyEnableNewEntries(t *testing.T) {
	f := newFixture(t, withDefaults(gate.ModeAuto, 5))
	saved := `{"enabled_actions":["restart_pod","scale_deployment","patch_resources","rollback_deployment","rollout_restart","loosen_probes"],` +
		`"enabled_read_tools":["get_pod_logs","get_pod_events","describe_pod","describe_deployment","cluster_overview","list_namespaces","list_pods","list_deployments","list_nodes"]}`
	if err := f.mem.PutSetting(ctx, "permissions", json.RawMessage(saved), ""); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	for _, newer := range []string{"suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"} {
		if f.holder.Snapshot().ActionEnabled(newer) {
			t.Errorf("%s must stay off for an install whose saved row predates it", newer)
		}
	}
	if !f.holder.Snapshot().ActionEnabled("loosen_probes") {
		t.Error("the stored actions must still apply")
	}
	p, err := f.svc.Permissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range p.Actions {
		if (a.Name == "suspend_cronjob" || a.Name == "set_image_pull_secret" || a.Name == "cleanup_failed_pod") && (a.Enabled || a.Effective != "disabled") {
			t.Errorf("%s = %+v, want shown as disabled", a.Name, a)
		}
	}
	for _, rt := range p.ReadTools {
		if (rt.Name == "describe_cronjob" || rt.Name == "list_pull_secret_candidates") && rt.Enabled {
			t.Errorf("%s must stay off for an install whose saved row predates it", rt.Name)
		}
	}

	fresh := newFixture(t, withDefaults(gate.ModeAuto, 5))
	if err := fresh.svc.LoadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	for _, newer := range []string{"suspend_cronjob", "set_image_pull_secret", "cleanup_failed_pod"} {
		if !fresh.holder.Snapshot().ActionEnabled(newer) {
			t.Errorf("a fresh install enables every catalog action, %s included", newer)
		}
	}
}
