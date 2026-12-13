// backend/tests/httpserver/router_test.go
package httpserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/histogramquantile"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/metricsagg"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

type fakeDiagnosisReceiver struct {
	mu          sync.Mutex
	calls       int
	incidentID  string
	diag        analyze.Diagnosis
	receivedCtx context.Context
}

func (f *fakeDiagnosisReceiver) OnDiagnosis(ctx context.Context, incidentID string, diag analyze.Diagnosis) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.incidentID = incidentID
	f.diag = diag
	f.receivedCtx = ctx
}

const testDiagnosisToken = "diagnosis-test-token"
const testMCPReadonlyToken = "mcp-readonly-test-token"

func newTestRouter(slackClient *slackapproval.Client, s store.Store, receiver httpserver.DiagnosisReceiver) http.Handler {
	return httpserver.NewRouter(slackClient, s, receiver, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, nil, "")
}

func TestNewRouter_HealthzReturnsOK(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	router := newTestRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{})

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

// WithAPI mounts the product API at /api. Without it nothing is mounted, so
// existing callers (and deployments that do not build the API) are unchanged.
func TestNewRouter_WithAPIMountsUnderApiPrefix(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	// A chi router mounted at /api sees paths relative to the mount, which
	// is how api.Server registers its routes.
	api := chi.NewRouter()
	api.Get("/auth/providers", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	router := httpserver.NewRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{}, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, nil, "", httpserver.WithAPI(api))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/providers", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("GET /api/auth/providers = %d, want the mounted handler's 418", rec.Code)
	}

	// The other route groups keep working beside it.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz = %d with WithAPI", rec.Code)
	}
}

func TestNewRouter_WithoutAPIOptionMountsNothingAtApi(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	router := newTestRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/providers", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/api without WithAPI = %d, want 404", rec.Code)
	}
}

func TestNewRouter_RoutesSlackInteractionsUnderPrefix(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	router := newTestRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{})

	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code == http.StatusNotFound {
		t.Fatal("expected /slack/interactions to be routed, got 404 — check the /slack prefix group")
	}
}

func TestNewRouter_DiagnosisCallback_ValidRequestInvokesReceiver(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if receiver.calls != 1 {
		t.Fatalf("expected OnDiagnosis called once, got %d", receiver.calls)
	}
	if receiver.incidentID != "incident-1" {
		t.Errorf("expected incident id %q, got %q", "incident-1", receiver.incidentID)
	}
	if receiver.diag.RecommendedAction != "restart_pod" {
		t.Errorf("expected recommended_action restart_pod, got %q", receiver.diag.RecommendedAction)
	}
}

func TestNewRouter_DiagnosisCallback_MissingTokenRejected(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no bearer token, got %d", rec.Code)
	}
	if receiver.calls != 0 {
		t.Fatalf("expected OnDiagnosis not called when auth fails, got %d calls", receiver.calls)
	}
}

func TestNewRouter_DiagnosisCallback_RejectsOutOfVocabularyAction(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"OOMKilled","recommended_action":"scale_up","confidence":0.7}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an out-of-vocabulary recommended_action, got %d", rec.Code)
	}
	if receiver.calls != 0 {
		t.Fatalf("expected OnDiagnosis not called when the action is rejected, got %d calls", receiver.calls)
	}
}

func TestNewRouter_DiagnosisCallback_AcceptsScaleDeploymentWithActionParams(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"OOMKilled","recommended_action":"scale_deployment","action_params":{"replicas":3},"confidence":0.8}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if receiver.calls != 1 {
		t.Fatalf("expected OnDiagnosis called once, got %d", receiver.calls)
	}
	if receiver.diag.RecommendedAction != "scale_deployment" {
		t.Errorf("expected recommended_action scale_deployment, got %q", receiver.diag.RecommendedAction)
	}
	if got := receiver.diag.ActionParams["replicas"]; got != float64(3) {
		t.Errorf("expected action_params[replicas] == float64(3), got %#v (%T)", got, got)
	}
}

func TestNewRouter_DiagnosisCallback_AcceptsPatchResourcesAndRollbackDeployment(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "patch_resources",
			body: `{"failure_mode":"OOMKilled","recommended_action":"patch_resources","action_params":{"memory_limit":"512Mi"},"confidence":0.75}`,
		},
		{
			name: "rollback_deployment",
			body: `{"failure_mode":"CrashLoopBackOff","recommended_action":"rollback_deployment","action_params":{},"confidence":0.85}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
			receiver := &fakeDiagnosisReceiver{}
			router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

			req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if receiver.calls != 1 {
				t.Fatalf("expected OnDiagnosis called once, got %d", receiver.calls)
			}
		})
	}
}

func TestNewRouter_DiagnosisCallback_AcceptsRequestWithNoActionParamsField(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if receiver.calls != 1 {
		t.Fatalf("expected OnDiagnosis called once, got %d", receiver.calls)
	}
	if receiver.diag.ActionParams != nil {
		t.Errorf("expected ActionParams to be a nil map when action_params is absent from the request body, got %#v", receiver.diag.ActionParams)
	}
}

// TestNewRouter_DiagnosisCallback_ReceiverContextSurvivesClientCancellation
// proves the C2 fix: OnDiagnosis can run for up to VERIFY_TIMEOUT_SECONDS
// inside executeAndVerify's health-check poll, which must not be aborted
// just because the HTTP client (ai/'s httpx.AsyncClient, with a much
// shorter timeout) gives up and disconnects, canceling the request's
// context. If the fix (context.WithoutCancel) were absent, the context
// OnDiagnosis received would already be canceled by the time it ran.
func TestNewRouter_DiagnosisCallback_ReceiverContextSurvivesClientCancellation(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	receiver := &fakeDiagnosisReceiver{}
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)

	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)

	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if receiver.calls != 1 {
		t.Fatalf("expected OnDiagnosis called once even with a canceled client context, got %d", receiver.calls)
	}
	if receiver.receivedCtx.Err() != nil {
		t.Fatalf("expected the context OnDiagnosis received to NOT be canceled (context.WithoutCancel should strip client cancellation), got err: %v", receiver.receivedCtx.Err())
	}
}

func TestNewRouter_MetricsWS_MissingTokenRejected(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	hub := httpserver.NewMetricsHub()
	router := httpserver.NewRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{}, testDiagnosisToken, hub, testMCPReadonlyToken, nil, "")
	server := httptest.NewServer(router)
	defer server.Close()

	_, resp, err := websocket.DefaultDialer.Dial(wsURL(server)+"/ws/metrics", nil)
	if err == nil {
		t.Fatal("expected Dial to fail without a bearer token")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 handshake response, got %+v (err=%v)", resp, err)
	}
}

func TestNewRouter_MetricsWS_ValidTokenUpgradesAndReceivesPublishedResults(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	hub := httpserver.NewMetricsHub()
	router := httpserver.NewRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{}, testDiagnosisToken, hub, testMCPReadonlyToken, nil, "")
	server := httptest.NewServer(router)
	defer server.Close()

	header := http.Header{"Authorization": {"Bearer " + testMCPReadonlyToken}}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL(server)+"/ws/metrics", header)
	if err != nil {
		t.Fatalf("Dial: %v (status %v)", err, resp)
	}
	defer conn.Close()
	waitForClientCount(t, hub, 1)

	hub.Publish(metricsagg.SeriesKey{Namespace: "prod", Service: "api", Route: "/x", Method: "GET"},
		histogramquantile.Result{Quantiles: map[float64]float64{0.5: 5}, RequestsPerSecond: 1})

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got map[string]any
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got["route"] != "/x" {
		t.Errorf("got %+v, want route=/x", got)
	}
}

// The rule's explanation travels as an optional summary: trimmed and capped at
// 500 characters, and absent means "".
func TestNewRouter_DiagnosisCallback_CarriesTheSummary(t *testing.T) {
	long := strings.Repeat("é", 700)
	for name, c := range map[string]struct{ body, want string }{
		"absent":  {`{"failure_mode":"PodEvicted","recommended_action":"none","confidence":0.9}`, ""},
		"trimmed": {`{"failure_mode":"PodEvicted","recommended_action":"none","confidence":0.9,"summary":"  evicted for memory pressure \n"}`, "evicted for memory pressure"},
		"capped":  {`{"failure_mode":"PodEvicted","recommended_action":"none","confidence":0.9,"summary":"` + long + `"}`, strings.Repeat("é", 500)},
	} {
		t.Run(name, func(t *testing.T) {
			slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
			receiver := &fakeDiagnosisReceiver{}
			router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)
			req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(c.body))
			req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if receiver.diag.Summary != c.want {
				t.Errorf("summary = %q (%d bytes), want %q", receiver.diag.Summary, len(receiver.diag.Summary), c.want)
			}
		})
	}
}
