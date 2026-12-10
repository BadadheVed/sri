package api_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/wsticket"
)

// productEnv is an API server with every product service wired and an admin
// and a viewer already signed in.
type productEnv struct {
	*env
	svc     *settingsvc.Service
	holder  *policy.Holder
	tickets *wsticket.Store

	admin, viewer         *http.Cookie
	adminUser, viewerUser store.User
}

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := secretbox.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type productCfg struct {
	noBox, noSettings, noTickets bool
	slackEnv                     settingsvc.SlackEnv
	envPresence                  settingsvc.EnvPresence
	mutateCfg                    func(*api.Config)
	chat                         chat.Client
}

// withChat wires a chat client; without it POST /chat answers 503.
func withChat(c chat.Client) func(*productCfg) { return func(pc *productCfg) { pc.chat = c } }

func withConfig(f func(*api.Config)) func(*productCfg) {
	return func(c *productCfg) { c.mutateCfg = f }
}

func withoutCredentialStorage() func(*productCfg) { return func(c *productCfg) { c.noBox = true } }
func withoutSettings() func(*productCfg)          { return func(c *productCfg) { c.noSettings = true } }
func withoutTickets() func(*productCfg)           { return func(c *productCfg) { c.noTickets = true } }

// productOpt options are plain funcs so a test can set several fields inline.
func newProductEnv(t *testing.T, opts ...func(*productCfg)) *productEnv {
	t.Helper()
	var pc productCfg
	for _, o := range opts {
		o(&pc)
	}
	pe := &productEnv{holder: policy.NewHolder(policy.FailClosed())}
	st := store.NewMemoryStore()
	if !pc.noSettings {
		var box *secretbox.Box
		if !pc.noBox {
			box = newBox(t)
		}
		pe.svc = settingsvc.New(st, box, pe.holder, settingsvc.Defaults{Mode: gate.ModeManual, MaxAuto: 5}, pc.envPresence, pc.slackEnv)
	}
	if !pc.noTickets {
		pe.tickets = wsticket.New(time.Minute, nil)
	}
	pe.env = newEnvWith(t, st, pc.mutateCfg, func(d *api.Deps) {
		d.Settings = pe.svc
		d.Tickets = pe.tickets
		d.Chat = pc.chat
	}, nil)
	pe.adminUser = pe.seedUser("admin@example.com", store.RoleAdmin)
	pe.viewerUser = pe.seedUser("viewer@example.com", store.RoleViewer)
	pe.admin = pe.loginAs("admin@example.com")
	pe.viewer = pe.loginAs("viewer@example.com")
	return pe
}

// asAdmin and asViewer send a request with that session.
func (e *productEnv) asAdmin(method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(method, path, body, append([]reqOpt{withCookie(e.admin)}, opts...)...)
}

func (e *productEnv) asViewer(method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(method, path, body, append([]reqOpt{withCookie(e.viewer)}, opts...)...)
}

func mustStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body)
	}
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
	}
	if got := errorCode(t, w); got != code {
		t.Fatalf("error code %q, want %q: %s", got, code, w.Body)
	}
}

func keyList(t *testing.T, raw []byte) string { t.Helper(); return strings.Join(keysOf(t, raw), ",") }

// wantKeys fails unless the JSON object has exactly these top-level keys, so a
// DTO that gains or loses a field is caught.
func wantKeys(t *testing.T, what string, raw []byte, want ...string) {
	t.Helper()
	sorted := append([]string(nil), want...)
	for i := range sorted { // tiny insertion sort keeps this helper dependency-free
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	if got, w := keyList(t, raw), strings.Join(sorted, ","); got != w {
		t.Fatalf("%s keys = %s\nwant       %s\nbody %s", what, got, w, raw)
	}
}

func rawObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not an object: %q", raw)
	}
	return m
}

// auditRows returns the system audit entries (no incident) of a type.
func auditRows(e *env, eventType string) []map[string]any {
	var out []map[string]any
	for _, a := range e.st.AuditEntries {
		if a.EventType == eventType && a.IncidentID == "" {
			out = append(out, map[string]any{"actor": a.Actor, "detail": a.Detail})
		}
	}
	return out
}
