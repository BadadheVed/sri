package wiring_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settings"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/wiring"
)

const (
	origin       = "http://localhost:3000"
	runtimeToken = "runtime-config-dummy-token"
)

func testSettings() settings.Settings {
	return settings.Settings{
		Mode:                   gate.ModeManual,
		SlackBotToken:          "xoxb-env",
		SlackSigningSecret:     "env-signing-secret",
		SlackApprovalChannel:   "#env-channel",
		MCPReadonlyToken:       "ro-token",
		DiagnosisCallbackToken: "diag-token",
		AllowedOrigins:         []string{origin},
		CookieSecure:           false,
		ClusterName:            "in-cluster",
	}
}

func box(t *testing.T, fill byte) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// router builds the real HTTP surface the way cmd/backend does.
func router(t *testing.T, cfg settings.Settings, st store.Full, b *secretbox.Box) (http.Handler, *wiring.Product) {
	t.Helper()
	p, err := wiring.NewProduct(context.Background(), cfg, st, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	slack := slackapproval.NewClient(cfg.SlackBotToken, cfg.SlackApprovalChannel, cfg.SlackSigningSecret, http.DefaultClient)
	return httpserver.NewRouter(slack, st, nil, cfg.DiagnosisCallbackToken, httpserver.NewMetricsHub(), cfg.MCPReadonlyToken, nil, cfg.TopologyWSToken, p.RouterOptions(cfg)...), p
}

func call(h http.Handler, method, path string, body any, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "198.51.100.10:4000"
	r.Header.Set("Origin", origin)
	if rd != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, m := range mutate {
		m(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestNewProduct_GeneratesASetupTokenOnlyOnAFreshDatabase(t *testing.T) {
	st := store.NewMemoryStore()
	p, err := wiring.NewProduct(context.Background(), testSettings(), st, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.GeneratedSetupToken) != 32 {
		t.Fatalf("generated token %q, want 24 random bytes as 32 base64url characters", p.GeneratedSetupToken)
	}
	p2, _ := wiring.NewProduct(context.Background(), testSettings(), st, nil, nil)
	if p2.GeneratedSetupToken == p.GeneratedSetupToken {
		t.Error("two boots generated the same token")
	}

	// An operator-supplied token is used as is and never reported as generated.
	cfg := testSettings()
	cfg.SetupToken = "operator-supplied-token"
	if p3, _ := wiring.NewProduct(context.Background(), cfg, st, nil, nil); p3.GeneratedSetupToken != "" {
		t.Errorf("generated %q although SETUP_TOKEN is set", p3.GeneratedSetupToken)
	}

	// Once an admin exists nothing is generated.
	if _, err := st.CreateUser(context.Background(), "a@example.com", "hash", "A", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if p4, _ := wiring.NewProduct(context.Background(), testSettings(), st, nil, nil); p4.GeneratedSetupToken != "" {
		t.Errorf("generated %q although users exist", p4.GeneratedSetupToken)
	}
}

// The whole product surface, mounted exactly as main does it: first-run
// sign-up with the generated token, session, live-view ticket, runtime config.
func TestFullRouter_FirstRunFlow(t *testing.T) {
	cfg := testSettings()
	cfg.RuntimeConfigToken = runtimeToken
	h, p := router(t, cfg, store.NewMemoryStore(), box(t, 1))

	w := call(h, "GET", "/api/auth/providers", nil)
	var prov map[string]bool
	_ = json.Unmarshal(w.Body.Bytes(), &prov)
	if w.Code != 200 || !prov["needs_setup"] || prov["signup_open"] || prov["github"] {
		t.Fatalf("providers = %d %s", w.Code, w.Body)
	}

	signup := map[string]string{"email": "admin@example.com", "password": "correct horse battery", "name": "Admin", "setup_token": p.GeneratedSetupToken}
	w = call(h, "POST", "/api/auth/signup", signup)
	if w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"role":"admin"`) {
		t.Fatalf("first signup = %d %s", w.Code, w.Body)
	}
	cookie := w.Result().Cookies()[0]
	if w2 := call(h, "POST", "/api/auth/signup", signup); w2.Code == http.StatusCreated {
		t.Fatalf("second signup was accepted: %s", w2.Body)
	}

	withCookie := func(r *http.Request) { r.AddCookie(cookie) }
	if w := call(h, "POST", "/api/topology/ticket", nil, withCookie); w.Code != 200 || !strings.Contains(w.Body.String(), `"ticket"`) {
		t.Fatalf("ticket = %d %s", w.Code, w.Body)
	}
	if w := call(h, "GET", "/api/settings/remediation", nil, withCookie); w.Code != 200 {
		t.Fatalf("settings = %d %s (settings service not wired)", w.Code, w.Body)
	}
	put := map[string]any{"llm": map[string]any{"key": "sk-dummy-llm-key-9876"}}
	if w := call(h, "PUT", "/api/settings/credentials", put, withCookie); w.Code != 200 || strings.Contains(w.Body.String(), "sk-dummy-llm-key") {
		t.Fatalf("credentials = %d %s", w.Code, w.Body)
	}

	bearer := func(tok string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
	}
	if w := call(h, "GET", "/internal/runtime-config", nil, bearer("wrong")); w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong bearer = %d", w.Code)
	}
	w = call(h, "GET", "/internal/runtime-config", nil, bearer(runtimeToken))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "sk-dummy-llm-key-9876") {
		t.Fatalf("runtime config = %d %s", w.Code, w.Body)
	}
}

type fakeChat struct{ asked []chat.Request }

func (f *fakeChat) Ask(_ context.Context, req chat.Request) (chat.Reply, error) {
	f.asked = append(f.asked, req)
	return chat.Reply{Reply: "3 nodes ready", ToolCalls: []chat.ToolCall{{Name: "cluster_overview"}}}, nil
}

// The chat client main builds from the NATS connection is the one POST
// /api/chat asks; without one the route answers 503 chat_disabled.
func TestFullRouter_ChatAsksTheClientItWasGiven(t *testing.T) {
	f := &fakeChat{}
	cfg := testSettings()
	st := store.NewMemoryStore()
	p, err := wiring.NewProduct(context.Background(), cfg, st, nil, f)
	if err != nil {
		t.Fatal(err)
	}
	slack := slackapproval.NewClient(cfg.SlackBotToken, cfg.SlackApprovalChannel, cfg.SlackSigningSecret, http.DefaultClient)
	h := httpserver.NewRouter(slack, st, nil, cfg.DiagnosisCallbackToken, httpserver.NewMetricsHub(), cfg.MCPReadonlyToken, nil, cfg.TopologyWSToken, p.RouterOptions(cfg)...)
	signup := map[string]string{"email": "admin@example.com", "password": "correct horse battery", "name": "Admin", "setup_token": p.GeneratedSetupToken}
	cookie := call(h, "POST", "/api/auth/signup", signup).Result().Cookies()[0]
	ask := map[string]any{"messages": []map[string]string{{"role": "user", "content": "What is the state of my cluster?"}}}

	w := call(h, "POST", "/api/chat", ask, func(r *http.Request) { r.AddCookie(cookie) })

	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "3 nodes ready") || len(f.asked) != 1 {
		t.Fatalf("chat = %d %s (asked %d)", w.Code, w.Body, len(f.asked))
	}

	off, offProduct := router(t, testSettings(), store.NewMemoryStore(), nil)
	offCookie := call(off, "POST", "/api/auth/signup", map[string]string{"email": "a@example.com", "password": "correct horse battery", "name": "A", "setup_token": offProduct.GeneratedSetupToken}).Result().Cookies()[0]
	w = call(off, "POST", "/api/chat", ask, func(r *http.Request) { r.AddCookie(offCookie) })
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "chat_disabled") {
		t.Fatalf("chat without a client = %d %s", w.Code, w.Body)
	}
}

func TestFullRouter_RuntimeConfigIsOffWithoutItsToken(t *testing.T) {
	h, _ := router(t, testSettings(), store.NewMemoryStore(), nil)
	r := httptest.NewRequest("GET", "/internal/runtime-config", nil)
	r.Header.Set("Authorization", "Bearer ")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("runtime-config without a configured token = %d, want 404", w.Code)
	}
}

// The read-tool switches take effect only when ai/ can fetch
// /internal/runtime-config, so the permissions answer says whether the backend
// serves it: it follows RUNTIME_CONFIG_TOKEN from the process settings.
func TestFullRouter_PermissionsSayWhetherTheReadToolSwitchesAreEnforced(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token string
		want  string
	}{
		{"no runtime-config token", "", `"read_tools_enforced":false`},
		{"runtime-config token set", runtimeToken, `"read_tools_enforced":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testSettings()
			cfg.RuntimeConfigToken = tc.token
			h, p := router(t, cfg, store.NewMemoryStore(), nil)
			signup := map[string]string{"email": "admin@example.com", "password": "correct horse battery", "name": "Admin", "setup_token": p.GeneratedSetupToken}
			cookie := call(h, "POST", "/api/auth/signup", signup).Result().Cookies()[0]
			w := call(h, "GET", "/api/settings/permissions", nil, func(r *http.Request) { r.AddCookie(cookie) })
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("permissions = %d %s, want it to contain %s", w.Code, w.Body, tc.want)
			}
		})
	}
}

func TestFullRouter_CredentialStorageOffAnswers503(t *testing.T) {
	h, p := router(t, testSettings(), store.NewMemoryStore(), nil)
	signup := map[string]string{"email": "admin@example.com", "password": "correct horse battery", "name": "Admin", "setup_token": p.GeneratedSetupToken}
	cookie := call(h, "POST", "/api/auth/signup", signup).Result().Cookies()[0]
	w := call(h, "PUT", "/api/settings/credentials", map[string]any{"llm": map[string]any{"key": "k"}}, func(r *http.Request) { r.AddCookie(cookie) })
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "credentials_disabled") {
		t.Fatalf("credentials without a key = %d %s", w.Code, w.Body)
	}
}

type recordingSlack struct {
	mu       sync.Mutex
	auth, ch string
}

func (r *recordingSlack) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(req.Body).Decode(&body)
	r.mu.Lock()
	r.auth, r.ch = req.Header.Get("Authorization"), body["channel"]
	r.mu.Unlock()
	_, _ = w.Write([]byte(`{"ok":true,"ts":"1.1"}`))
}

func (r *recordingSlack) post(t *testing.T, c *slackapproval.Client) (auth, channel string) {
	t.Helper()
	if _, err := c.PostApproval(context.Background(), slackapproval.ApprovalRequest{ActionID: "a"}); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.auth, r.ch
}

func slackFixture(t *testing.T, cfg settings.Settings) (*slackapproval.Client, *recordingSlack) {
	t.Helper()
	rec := &recordingSlack{}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	c := slackapproval.NewClient(cfg.SlackBotToken, cfg.SlackApprovalChannel, cfg.SlackSigningSecret, srv.Client())
	c.APIBaseURL = srv.URL
	return c, rec
}

// Stored Slack values win over the environment at boot, and a later change
// reaches the client without a restart. The listener and the client name their
// parameters in different orders (token, signing, channel vs token, channel,
// signing), so the adapter must not swap them.
func TestWireSlack_AppliesStoredValuesAtBootAndOnChange(t *testing.T) {
	cfg := testSettings()
	st := store.NewMemoryStore()
	b := box(t, 2)

	seed, err := wiring.NewProduct(context.Background(), cfg, st, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch := "#stored"
	err = seed.Service.UpdateCredentials(context.Background(), "u1", settingsvc.CredentialsUpdate{
		Slack: settingsvc.SlackUpdate{Channel: &ch, BotToken: settingsvc.SecretUpdate{Set: true, Value: "xoxb-stored"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	client, rec := slackFixture(t, cfg)
	p, err := wiring.NewProduct(context.Background(), cfg, st, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.WireSlack(context.Background(), client)
	if auth, channel := rec.post(t, client); auth != "Bearer xoxb-stored" || channel != "#stored" {
		t.Fatalf("after boot: auth=%q channel=%q, want the stored values", auth, channel)
	}

	ch2 := "#changed"
	if err := p.Service.UpdateCredentials(context.Background(), "u1", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: &ch2}}); err != nil {
		t.Fatal(err)
	}
	if auth, channel := rec.post(t, client); auth != "Bearer xoxb-stored" || channel != "#changed" {
		t.Fatalf("after change: auth=%q channel=%q", auth, channel)
	}
}

// A stored credential that cannot be decrypted (wrong key) must not blank the
// Slack client: it keeps the environment values.
func TestWireSlack_FallsBackToEnvWhenAStoredValueIsUnreadable(t *testing.T) {
	cfg := testSettings()
	st := store.NewMemoryStore()
	seed, _ := wiring.NewProduct(context.Background(), cfg, st, box(t, 3), nil)
	if err := seed.Service.UpdateCredentials(context.Background(), "u1", settingsvc.CredentialsUpdate{
		Slack: settingsvc.SlackUpdate{BotToken: settingsvc.SecretUpdate{Set: true, Value: "xoxb-stored"}},
	}); err != nil {
		t.Fatal(err)
	}

	client, rec := slackFixture(t, cfg)
	p, err := wiring.NewProduct(context.Background(), cfg, st, box(t, 4), nil) // a different key
	if err != nil {
		t.Fatal(err)
	}
	p.WireSlack(context.Background(), client)
	if auth, channel := rec.post(t, client); auth != "Bearer xoxb-env" || channel != "#env-channel" {
		t.Fatalf("auth=%q channel=%q, want the environment values", auth, channel)
	}
}

func TestCredentialBox(t *testing.T) {
	cfg := testSettings()
	if b, err := wiring.CredentialBox(cfg); b != nil || err != nil {
		t.Fatalf("no key: box %v err %v, want nil, nil", b, err)
	}
	cfg.SettingsEncryptionKey = "not-a-valid-key"
	b, err := wiring.CredentialBox(cfg)
	if b != nil || err == nil || strings.Contains(err.Error(), "not-a-valid-key") {
		t.Fatalf("bad key: box %v err %v, want an error that does not echo the key", b, err)
	}
	cfg.SettingsEncryptionKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	if b, err := wiring.CredentialBox(cfg); b == nil || err != nil {
		t.Fatalf("good key: box %v err %v", b, err)
	}
}
