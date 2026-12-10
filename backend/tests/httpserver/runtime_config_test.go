package httpserver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

const testRuntimeConfigToken = "runtime-config-test-token"

type fakeRuntimeSource struct {
	cfg   settingsvc.RuntimeConfig
	err   error
	calls int
}

func (f *fakeRuntimeSource) RuntimeConfig(context.Context) (settingsvc.RuntimeConfig, error) {
	f.calls++
	return f.cfg, f.err
}

func runtimeRouter(src httpserver.RuntimeConfigSource, receiver httpserver.DiagnosisReceiver, token string) http.Handler {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	return httpserver.NewRouter(slackClient, store.NewMemoryStore(), receiver, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, nil, "",
		httpserver.WithRuntimeConfig(httpserver.NewRuntimeConfigHandler(src), token))
}

func getRuntime(router http.Handler, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/internal/runtime-config", nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestRuntimeConfig_AuthorizedResponseShapeAndHeaders(t *testing.T) {
	src := &fakeRuntimeSource{cfg: settingsvc.RuntimeConfig{
		LLM:              settingsvc.LLMRuntime{Provider: "anthropic", Model: "claude-x", APIKey: "sk-secret-value-1234"},
		Langfuse:         settingsvc.LangfuseRuntime{Host: "https://lf.example", PublicKey: "pk-1", SecretKey: "sk-lf-secret-5678"},
		EnabledReadTools: []string{"get_pod_logs", "describe_pod"},
		EnabledActions:   []string{"restart_pod", "rollout_restart"},
	}}
	rec := getRuntime(runtimeRouter(src, &fakeDiagnosisReceiver{}, testRuntimeConfigToken), testRuntimeConfigToken)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("Content-Type = %q", got)
	}
	want := `{"llm":{"provider":"anthropic","model":"claude-x","api_key":"sk-secret-value-1234"},` +
		`"langfuse":{"host":"https://lf.example","public_key":"pk-1","secret_key":"sk-lf-secret-5678"},` +
		`"enabled_read_tools":["get_pod_logs","describe_pod"],"enabled_actions":["restart_pod","rollout_restart"]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
}

func TestRuntimeConfig_EmptyToolsEncodeAsEmptyArray(t *testing.T) {
	src := &fakeRuntimeSource{cfg: settingsvc.RuntimeConfig{EnabledReadTools: []string{}, EnabledActions: []string{}}}
	rec := getRuntime(runtimeRouter(src, &fakeDiagnosisReceiver{}, testRuntimeConfigToken), testRuntimeConfigToken)
	if !strings.Contains(rec.Body.String(), `"enabled_read_tools":[]`) || !strings.Contains(rec.Body.String(), `"enabled_actions":[]`) {
		t.Errorf("body = %s", rec.Body.String())
	}
}

func TestRuntimeConfig_WithoutRightBearerIs401AndNeverReadsTheSource(t *testing.T) {
	src := &fakeRuntimeSource{cfg: settingsvc.RuntimeConfig{LLM: settingsvc.LLMRuntime{APIKey: "sk-secret-value-1234"}}}
	router := runtimeRouter(src, &fakeDiagnosisReceiver{}, testRuntimeConfigToken)
	for name, bearer := range map[string]string{"none": "", "wrong": "nope", "diagnosis token": testDiagnosisToken, "mcp readonly token": testMCPReadonlyToken} {
		rec := getRuntime(router, bearer)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "sk-secret-value-1234") {
			t.Errorf("%s: 401 body leaks the key", name)
		}
	}
	if src.calls != 0 {
		t.Errorf("source read %d times for unauthorized requests", src.calls)
	}
}

// The two /internal tokens must not open each other's routes.
func TestRuntimeConfig_TokenSeparationBothWays(t *testing.T) {
	receiver := &fakeDiagnosisReceiver{}
	router := runtimeRouter(&fakeRuntimeSource{}, receiver, testRuntimeConfigToken)

	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testRuntimeConfigToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || receiver.calls != 0 {
		t.Errorf("runtime-config token opened the diagnosis callback: status=%d calls=%d", rec.Code, receiver.calls)
	}

	if rec := getRuntime(router, testDiagnosisToken); rec.Code != http.StatusUnauthorized {
		t.Errorf("diagnosis token opened runtime-config: status=%d", rec.Code)
	}

	// And the diagnosis callback still works with its own token.
	req = httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || receiver.calls != 1 {
		t.Errorf("diagnosis callback with its own token: status=%d calls=%d", rec.Code, receiver.calls)
	}
}

func TestRuntimeConfig_EmptyTokenDoesNotRegisterTheRoute(t *testing.T) {
	src := &fakeRuntimeSource{}
	router := runtimeRouter(src, &fakeDiagnosisReceiver{}, "")
	// An empty configured token must not mean "an empty bearer is accepted".
	for _, bearer := range []string{"", testRuntimeConfigToken, testDiagnosisToken} {
		if rec := getRuntime(router, bearer); rec.Code != http.StatusNotFound {
			t.Errorf("bearer %q: status = %d, want 404", bearer, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/internal/runtime-config", nil)
	req.Header.Set("Authorization", "Bearer ")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || src.calls != 0 {
		t.Errorf("empty bearer: status=%d calls=%d", rec.Code, src.calls)
	}
}

func TestRuntimeConfig_NotRegisteredWithoutTheOption(t *testing.T) {
	if rec := getRuntime(newTestRouter(slackapproval.NewClient("x", "#c", "s", http.DefaultClient), store.NewMemoryStore(), &fakeDiagnosisReceiver{}), testRuntimeConfigToken); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestRuntimeConfig_OnlyGET(t *testing.T) {
	router := runtimeRouter(&fakeRuntimeSource{}, &fakeDiagnosisReceiver{}, testRuntimeConfigToken)
	req := httptest.NewRequest(http.MethodPost, "/internal/runtime-config", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+testRuntimeConfigToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}
}

func TestRuntimeConfig_SourceFailureIs500WithoutDetailOrValues(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	src := &fakeRuntimeSource{err: errors.New("settingsvc: read llm_api_key: connection refused")}
	rec := getRuntime(runtimeRouter(src, &fakeDiagnosisReceiver{}, testRuntimeConfigToken), testRuntimeConfigToken)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("error response must be no-store too")
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Errorf("internal error text reached the client: %s", rec.Body.String())
	}
	if !strings.Contains(logs.String(), "connection refused") {
		t.Errorf("the failure should be logged for operators: %q", logs.String())
	}
}

// End to end with the real service: a stored key reaches the authorized
// response, and nowhere else (not in a 401 body, not in any log line).
func TestRuntimeConfig_StoredSecretAppearsOnlyInTheAuthorizedResponse(t *testing.T) {
	const key = "sk-test-LLMKEY-e2e-9999"
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	box, err := secretbox.New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	mem := store.NewMemoryStore()
	svc := settingsvc.New(mem, box, policy.NewHolder(policy.FailClosed()), settingsvc.Defaults{Mode: gate.ModeManual, MaxAuto: 5}, settingsvc.EnvPresence{})
	model := "claude-sonnet-4"
	if err := svc.UpdateCredentials(context.Background(), "admin-1", settingsvc.CredentialsUpdate{
		LLM: settingsvc.LLMUpdate{Model: &model, Key: settingsvc.SecretUpdate{Set: true, Value: key}},
	}); err != nil {
		t.Fatal(err)
	}
	router := runtimeRouter(svc, &fakeDiagnosisReceiver{}, testRuntimeConfigToken)

	for _, bearer := range []string{"", "wrong", testDiagnosisToken} {
		if body := getRuntime(router, bearer).Body.String(); strings.Contains(body, key) {
			t.Errorf("unauthorized response (bearer %q) leaks the key", bearer)
		}
	}
	rec := getRuntime(router, testRuntimeConfigToken)
	var got struct {
		LLM struct {
			Model  string `json:"model"`
			APIKey string `json:"api_key"`
		} `json:"llm"`
		Tools []string `json:"enabled_read_tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body.String())
	}
	if got.LLM.APIKey != key || got.LLM.Model != model || len(got.Tools) != len(settingsvc.ReadTools()) {
		t.Errorf("response = %+v", got)
	}
	if strings.Contains(logs.String(), key) {
		t.Errorf("logs leak the key: %s", logs.String())
	}
}
