package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var (
	summaryKeys = []string{"id", "namespace", "kind", "name", "failure_mode", "state", "first_seen", "last_seen", "action_type", "requires_approval", "outcome"}
	detailKeys  = append(append([]string(nil), summaryKeys...), "actions", "approvals", "audit_events")
	allStates   = []string{"diagnosing", "awaiting_approval", "denied", "executing", "resolved", "unresolved", "no_action"}
)

type incidentJSON struct {
	ID               string `json:"id"`
	Namespace        string `json:"namespace"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	FailureMode      string `json:"failure_mode"`
	State            string `json:"state"`
	FirstSeen        string `json:"first_seen"`
	LastSeen         string `json:"last_seen"`
	ActionType       string `json:"action_type"`
	RequiresApproval *bool  `json:"requires_approval"`
	Outcome          string `json:"outcome"`
}

type incidentList struct {
	Items []incidentJSON `json:"items"`
}

type detailJSON struct {
	incidentJSON
	Actions   []map[string]any `json:"actions"`
	Approvals []map[string]any `json:"approvals"`
	Audit     []map[string]any `json:"audit_events"`
}

// seeded incidents by derived state, newest last_seen first when sorted.
type seededIncidents map[string]string // state -> incident id

var base = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

func (e *productEnv) incident(ns, name string, ageMinutes int) string {
	e.t.Helper()
	first := base.Add(time.Duration(-ageMinutes) * time.Minute)
	id, err := e.st.CreatePendingIncident(context.Background(), ns, "Deployment", name, first, first.Add(time.Minute))
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *productEnv) diagnosed(ns, name string, ageMinutes int, mode string) string {
	e.t.Helper()
	id := e.incident(ns, name, ageMinutes)
	if err := e.st.RecordDiagnosis(context.Background(), id, mode); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *productEnv) action(id, typ string, requiresApproval bool) string {
	e.t.Helper()
	a, err := e.st.CreateRemediationAction(context.Background(), id, typ, requiresApproval, "needs a human")
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

func (e *productEnv) seedOneOfEachState() seededIncidents {
	e.t.Helper()
	ctx := context.Background()
	s := seededIncidents{}
	s["diagnosing"] = e.incident("shop", "pending", 60)
	s["no_action"] = e.diagnosed("shop", "noop", 50, "unknown")
	id := e.diagnosed("shop", "wait", 40, "crash_loop")
	e.action(id, "restart_pod", true)
	s["awaiting_approval"] = id
	id = e.diagnosed("data", "nope", 30, "oom")
	a := e.action(id, "scale_up", true)
	if err := e.st.RecordApprovalDecision(ctx, a, "U123", "denied"); err != nil {
		e.t.Fatal(err)
	}
	s["denied"] = id
	id = e.diagnosed("data", "going", 20, "oom")
	a = e.action(id, "scale_up", false)
	if err := e.st.MarkExecuted(ctx, a); err != nil {
		e.t.Fatal(err)
	}
	s["executing"] = id
	id = e.diagnosed("shop", "fixed", 10, "crash_loop")
	a = e.action(id, "rollout_restart", false)
	e.mustDo(e.st.MarkExecuted(ctx, a))
	e.mustDo(e.st.MarkVerified(ctx, a, "resolved"))
	s["resolved"] = id
	id = e.diagnosed("shop", "still", 5, "crash_loop")
	a = e.action(id, "rollout_restart", false)
	e.mustDo(e.st.MarkExecuted(ctx, a))
	e.mustDo(e.st.MarkVerified(ctx, a, "unresolved"))
	s["unresolved"] = id
	return s
}

func (e *productEnv) mustDo(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestIncidents_ListShape(t *testing.T) {
	e := newProductEnv(t)
	seeded := e.seedOneOfEachState()
	w := e.asViewer("GET", "/incidents", nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "list", w.Body.Bytes(), "items")
	for i, raw := range decode[struct {
		Items []map[string]any `json:"items"`
	}](t, w).Items {
		var keys []string
		for k := range raw {
			keys = append(keys, k)
		}
		if len(keys) != len(summaryKeys) {
			t.Errorf("item %d has %d keys: %v", i, len(keys), keys)
		}
		for _, k := range summaryKeys {
			if _, ok := raw[k]; !ok {
				t.Errorf("item %d lacks %q", i, k)
			}
		}
	}
	list := decode[incidentList](t, w)
	if len(list.Items) != len(seeded) {
		t.Fatalf("%d items, want %d", len(list.Items), len(seeded))
	}
	// Newest last_seen first.
	for i := 1; i < len(list.Items); i++ {
		if list.Items[i-1].LastSeen < list.Items[i].LastSeen {
			t.Fatalf("not sorted newest first: %s before %s", list.Items[i-1].LastSeen, list.Items[i].LastSeen)
		}
	}
	byState := map[string]incidentJSON{}
	for _, it := range list.Items {
		byState[it.State] = it
	}
	for state, id := range seeded {
		if byState[state].ID != id {
			t.Errorf("state %s: got incident %q, want %q", state, byState[state].ID, id)
		}
	}
	resolved := byState["resolved"]
	if resolved.Namespace != "shop" || resolved.Kind != "Deployment" || resolved.Name != "fixed" || resolved.FailureMode != "crash_loop" ||
		resolved.ActionType != "rollout_restart" || resolved.Outcome != "resolved" || resolved.RequiresApproval == nil || *resolved.RequiresApproval {
		t.Fatalf("resolved summary = %+v", resolved)
	}
	if ts, err := time.Parse(time.RFC3339, resolved.FirstSeen); err != nil || !strings.HasSuffix(resolved.FirstSeen, "Z") || !ts.Equal(base.Add(-10*time.Minute)) {
		t.Fatalf("first_seen %q (%v)", resolved.FirstSeen, err)
	}
	// "" for strings and null for the bool when there is no action.
	pending := byState["diagnosing"]
	if pending.ActionType != "" || pending.Outcome != "" || pending.RequiresApproval != nil || pending.FailureMode != "" {
		t.Fatalf("diagnosing summary = %+v", pending)
	}
	if awaiting := byState["awaiting_approval"]; awaiting.RequiresApproval == nil || !*awaiting.RequiresApproval {
		t.Fatalf("awaiting summary = %+v", awaiting)
	}
}

func TestIncidents_EmptyListIsAnEmptyArray(t *testing.T) {
	e := newProductEnv(t)
	w := e.asViewer("GET", "/incidents", nil)
	mustStatus(t, w, http.StatusOK)
	if got := strings.TrimSpace(w.Body.String()); got != `{"items":[]}` {
		t.Fatalf("body = %s", got)
	}
}

func TestIncidents_Filters(t *testing.T) {
	e := newProductEnv(t)
	seeded := e.seedOneOfEachState()
	ids := func(q string) []string {
		w := e.asViewer("GET", "/incidents"+q, nil)
		mustStatus(t, w, http.StatusOK)
		var out []string
		for _, it := range decode[incidentList](t, w).Items {
			out = append(out, it.ID)
		}
		return out
	}
	for state, id := range seeded {
		if got := ids("?state=" + state); len(got) != 1 || got[0] != id {
			t.Errorf("state=%s -> %v, want [%s]", state, got, id)
		}
	}
	if got := ids("?namespace=data"); len(got) != 2 {
		t.Errorf("namespace=data -> %v", got)
	}
	if got := ids("?namespace=data&state=executing"); len(got) != 1 || got[0] != seeded["executing"] {
		t.Errorf("namespace+state -> %v", got)
	}
	if got := ids("?namespace=data&state=resolved"); len(got) != 0 {
		t.Errorf("no match -> %v", got)
	}
	if got := ids("?namespace=no-such-ns"); len(got) != 0 {
		t.Errorf("unknown namespace -> %v", got)
	}
	// Empty parameters mean "no filter", as the frontend sends them.
	if got := ids("?state=&namespace=&limit="); len(got) != len(seeded) {
		t.Errorf("empty params -> %d items", len(got))
	}
	// The filter is a value, not a pattern.
	if got := ids("?namespace=%25"); len(got) != 0 {
		t.Errorf("namespace=%% matched %v", got)
	}
}

func TestIncidents_LimitBounds(t *testing.T) {
	e := newProductEnv(t)
	for i := range 60 {
		e.incident("ns", fmt.Sprintf("d%d", i), i)
	}
	count := func(q string) int {
		w := e.asViewer("GET", "/incidents"+q, nil)
		mustStatus(t, w, http.StatusOK)
		return len(decode[incidentList](t, w).Items)
	}
	if n := count(""); n != 50 {
		t.Errorf("default limit gave %d, want 50", n)
	}
	if n := count("?limit=1"); n != 1 {
		t.Errorf("limit=1 gave %d", n)
	}
	if n := count("?limit=60"); n != 60 {
		t.Errorf("limit=60 gave %d", n)
	}
	if n := count("?limit=200"); n != 60 {
		t.Errorf("limit=200 gave %d", n)
	}
	for _, q := range []string{"?limit=0", "?limit=-1", "?limit=201", "?limit=abc", "?limit=1.5", "?limit=99999999999999999999"} {
		wantError(t, e.asViewer("GET", "/incidents"+q, nil), http.StatusBadRequest, "invalid_limit")
	}
}

func TestIncidents_InvalidFiltersAre400(t *testing.T) {
	e := newProductEnv(t)
	for q, code := range map[string]string{
		"?state=bogus":                           "invalid_state",
		"?state=RESOLVED":                        "invalid_state",
		"?state=resolved%20":                     "invalid_state",
		"?state=pending_diagnosis":               "invalid_state", // a raw status, not a derived state
		"?namespace=" + strings.Repeat("a", 254): "invalid_namespace",
		"?namespace=a%00b":                       "invalid_namespace",
		"?namespace=a%0Ab":                       "invalid_namespace",
	} {
		w := e.asViewer("GET", "/incidents"+q, nil)
		wantError(t, w, http.StatusBadRequest, code)
	}
	if m := decode[errBody](t, e.asViewer("GET", "/incidents?state=bogus", nil)).Error.Message; !strings.Contains(m, "awaiting_approval") {
		t.Errorf("message %q does not list the valid states", m)
	}
}

func TestIncidents_DetailHasActionsApprovalsAndAuditEvents(t *testing.T) {
	e := newProductEnv(t)
	ctx := context.Background()
	id := e.diagnosed("shop", "web", 30, "crash_loop")
	a1 := e.action(id, "restart_pod", true)
	e.mustDo(e.st.RecordApprovalDecision(ctx, a1, "U777", "approved"))
	e.mustDo(e.st.MarkExecuted(ctx, a1))
	e.mustDo(e.st.MarkVerified(ctx, a1, "resolved"))
	e.mustDo(e.st.WriteAudit(ctx, id, "diagnosis_recorded", map[string]any{"failure_mode": "crash_loop"}))
	e.mustDo(e.st.WriteAudit(ctx, id, "action_executed", nil))
	e.mustDo(e.st.WriteAudit(ctx, "other-incident", "unrelated", map[string]any{"x": 1}))

	w := e.asViewer("GET", "/incidents/"+id, nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "detail", w.Body.Bytes(), detailKeys...)
	d := decode[detailJSON](t, w)
	if d.ID != id || d.State != "resolved" || d.Outcome != "resolved" || d.ActionType != "restart_pod" {
		t.Fatalf("detail summary = %+v", d.incidentJSON)
	}

	if len(d.Actions) != 1 {
		t.Fatalf("actions = %v", d.Actions)
	}
	actionKeys := []string{"id", "action_type", "status", "approval_reason", "outcome", "requires_approval", "executed_at", "verified_at", "created_at"}
	for _, k := range actionKeys {
		if _, ok := d.Actions[0][k]; !ok {
			t.Errorf("action lacks %q: %v", k, d.Actions[0])
		}
	}
	if len(d.Actions[0]) != len(actionKeys) {
		t.Errorf("action has extra keys: %v", d.Actions[0])
	}
	act := d.Actions[0]
	if act["id"] != a1 || act["action_type"] != "restart_pod" || act["status"] != "verified" || act["outcome"] != "resolved" ||
		act["requires_approval"] != true || act["approval_reason"] != "needs a human" {
		t.Errorf("action = %v", act)
	}
	for _, k := range []string{"executed_at", "verified_at", "created_at"} {
		if s, ok := act[k].(string); !ok || !strings.HasSuffix(s, "Z") {
			t.Errorf("action %s = %v, want an RFC 3339 UTC string", k, act[k])
		}
	}

	if len(d.Approvals) != 1 {
		t.Fatalf("approvals = %v", d.Approvals)
	}
	ap := d.Approvals[0]
	if ap["action_id"] != a1 || ap["decided_by"] != "U777" || ap["decision"] != "approved" || len(ap) != 4 {
		t.Errorf("approval = %v", ap)
	}
	if s, ok := ap["decided_at"].(string); !ok || !strings.HasSuffix(s, "Z") {
		t.Errorf("decided_at = %v", ap["decided_at"])
	}

	if len(d.Audit) != 2 {
		t.Fatalf("audit_events = %v (the other incident's events must not appear)", d.Audit)
	}
	first := d.Audit[0]
	if first["event_type"] != "diagnosis_recorded" || len(first) != 4 {
		t.Errorf("audit event = %v", first)
	}
	if det, ok := first["detail"].(map[string]any); !ok || det["failure_mode"] != "crash_loop" {
		t.Errorf("audit detail = %v", first["detail"])
	}
	for _, k := range []string{"event_type", "detail", "actor", "created_at"} {
		if _, ok := first[k]; !ok {
			t.Errorf("audit event lacks %q", k)
		}
	}
	if det, ok := d.Audit[1]["detail"].(map[string]any); !ok || len(det) != 0 {
		t.Errorf("an audit event with no detail must carry {} not null: %v", d.Audit[1]["detail"])
	}
}

func TestIncidents_DetailArraysAreEmptyNotNull(t *testing.T) {
	e := newProductEnv(t)
	id := e.incident("shop", "web", 5)
	w := e.asViewer("GET", "/incidents/"+id, nil)
	mustStatus(t, w, http.StatusOK)
	raw := rawObject(t, w.Body.Bytes())
	for _, k := range []string{"actions", "approvals", "audit_events"} {
		if got := strings.TrimSpace(string(raw[k])); got != "[]" {
			t.Errorf("%s = %s, want []", k, got)
		}
	}
	if got := strings.TrimSpace(string(raw["requires_approval"])); got != "null" {
		t.Errorf("requires_approval = %s, want null", got)
	}
}

func TestIncidents_DetailNotFound(t *testing.T) {
	e := newProductEnv(t)
	for _, id := range []string{"nope", "incident-999", strings.Repeat("9", 300)} {
		wantError(t, e.asViewer("GET", "/incidents/"+id, nil), http.StatusNotFound, "not_found")
	}
}

func TestIncidents_ReadableByAnyRoleWriteByNone(t *testing.T) {
	e := newProductEnv(t)
	id := e.incident("shop", "web", 5)
	for name, who := range map[string]func(string, string, any, ...reqOpt) *httptest.ResponseRecorder{"admin": e.asAdmin, "viewer": e.asViewer} {
		mustStatus(t, who("GET", "/incidents", nil), http.StatusOK)
		if w := who("GET", "/incidents/"+id, nil); w.Code != http.StatusOK {
			t.Errorf("%s detail: %d", name, w.Code)
		}
	}
	// No write verbs exist on incidents.
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, p := range []string{"/incidents", "/incidents/" + id} {
			w := e.asAdmin(m, p, nil)
			if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d", m, p, w.Code)
			}
		}
	}
}
