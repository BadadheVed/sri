package api_test

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/api"
)

// heartbeat posts the way an agent does: bearer token, JSON body, no cookie
// and no Origin (an agent is not a browser).
func (e *productEnv) heartbeat(token string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	all := []reqOpt{withOrigin("")}
	if token != "" {
		all = append(all, withHeader("Authorization", "Bearer "+token))
	}
	return e.do("POST", "/agent/v1/heartbeat", body, append(all, opts...)...)
}

func beat(version string, nodes int) map[string]any {
	return map[string]any{"k8s_version": version, "node_count": nodes}
}

func TestHeartbeat_GoodTokenFlipsTheClusterToConnected(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	w := e.heartbeat(c.AgentToken, beat("v1.30.2", 4))
	mustStatus(t, w, http.StatusNoContent)
	if w.Body.Len() != 0 {
		t.Fatalf("204 with a body: %q", w.Body)
	}

	got := decode[clusterJSON](t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil))
	if got.Status != "connected" || got.K8sVersion != "v1.30.2" || got.NodeCount == nil || *got.NodeCount != 4 {
		t.Fatalf("cluster after heartbeat = %+v", got)
	}
	if got.LastSeen == nil {
		t.Fatal("last_seen not set")
	}
	seen, err := time.Parse(time.RFC3339, *got.LastSeen)
	if err != nil || seen.Sub(e.clock.Now()).Abs() > time.Second {
		t.Fatalf("last_seen %q is not the server's clock %v (%v)", *got.LastSeen, e.clock.Now(), err)
	}
	if got.DataAvailable {
		t.Fatal("a heartbeat does not make topology data available")
	}
}

func TestHeartbeat_LaterBeatsUpdateTheReport(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	mustStatus(t, e.heartbeat(c.AgentToken, beat("v1.29.0", 2)), http.StatusNoContent)
	e.clock.Advance(30 * time.Second)
	mustStatus(t, e.heartbeat(c.AgentToken, beat("v1.30.0", 0)), http.StatusNoContent)
	got := decode[clusterJSON](t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil))
	if got.K8sVersion != "v1.30.0" || got.NodeCount == nil || *got.NodeCount != 0 {
		t.Fatalf("cluster = %+v", got)
	}
}

func TestHeartbeat_RefusesMissingAndBadCredentials(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	good := "Bearer " + c.AgentToken
	cases := map[string][]reqOpt{
		"no header":            nil,
		"empty bearer":         {withHeader("Authorization", "Bearer ")},
		"bare scheme":          {withHeader("Authorization", "Bearer")},
		"wrong token":          {withHeader("Authorization", "Bearer "+strings.Repeat("A", 43))},
		"wrong scheme":         {withHeader("Authorization", "Basic "+c.AgentToken)},
		"token without scheme": {withHeader("Authorization", c.AgentToken)},
		"token in the query":   {func(r *http.Request) { r.URL.RawQuery = "token=" + c.AgentToken }},
		"token in a cookie":    {withCookie(&http.Cookie{Name: "agent_token", Value: c.AgentToken})},
		"token with a suffix":  {withHeader("Authorization", good+"x")},
		"token with a prefix":  {withHeader("Authorization", "Bearer x"+c.AgentToken)},
		"enormous token":       {withHeader("Authorization", "Bearer "+strings.Repeat("A", 100_000))},
		"a signed-in admin":    {withCookie(e.admin)},
	}
	for name, opts := range cases {
		w := e.heartbeat("", beat("v1", 1), opts...)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
			continue
		}
		if errorCode(t, w) != "invalid_agent_token" {
			t.Errorf("%s: %s", name, w.Body)
		}
		if w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate header", name)
		}
	}
	got := decode[clusterJSON](t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil))
	if got.Status != "pending" || got.LastSeen != nil {
		t.Fatalf("a refused heartbeat changed the cluster: %+v", got)
	}
}

func TestHeartbeat_AcceptsALowerCaseBearerScheme(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	w := e.heartbeat("", beat("v1", 1), withHeader("Authorization", "bearer "+c.AgentToken))
	mustStatus(t, w, http.StatusNoContent)
}

func TestHeartbeat_NeedsNoCSRFOriginAndNoSession(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	// No Origin at all, a foreign Origin, and a form content type are all fine
	// for a machine client: it holds no ambient credential a browser could be
	// tricked into sending.
	mustStatus(t, e.heartbeat(c.AgentToken, beat("v1", 1)), http.StatusNoContent)
	mustStatus(t, e.heartbeat(c.AgentToken, beat("v1", 1), withOrigin("https://evil.example")), http.StatusNoContent)
}

func TestHeartbeat_DeletedClusterTokenIs401(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	mustStatus(t, e.asAdmin("DELETE", "/clusters/"+c.Cluster.ID, nil), http.StatusNoContent)
	wantError(t, e.heartbeat(c.AgentToken, beat("v1", 1)), http.StatusUnauthorized, "invalid_agent_token")
}

func TestHeartbeat_BodyValidation(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	tests := []struct {
		name string
		body any
		code string
	}{
		{"missing node_count", `{"k8s_version":"v1.30.0"}`, "invalid_node_count"},
		{"negative node_count", beat("v1.30.0", -1), "invalid_node_count"},
		{"absurd node_count", beat("v1.30.0", 1_000_001), "invalid_node_count"},
		{"fractional node_count", `{"k8s_version":"v1.30.0","node_count":1.5}`, "bad_request"},
		{"string node_count", `{"k8s_version":"v1.30.0","node_count":"3"}`, "bad_request"},
		{"null node_count", `{"k8s_version":"v1.30.0","node_count":null}`, "invalid_node_count"},
		{"overlong version", beat(strings.Repeat("v", 65), 1), "invalid_k8s_version"},
		{"version with a newline", beat("v1.30\n.0", 1), "invalid_k8s_version"},
		{"version with NUL", beat("v1\x00", 1), "invalid_k8s_version"},
		{"version with escape", beat("v1\x1b[31m", 1), "invalid_k8s_version"},
		{"unknown field", `{"k8s_version":"v1","node_count":1,"role":"admin"}`, "bad_request"},
		{"empty body", nil, "bad_request"},
		{"not json", `v1.30.0`, "bad_request"},
		{"trailing data", `{"k8s_version":"v1","node_count":1}{}`, "bad_request"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := e.heartbeat(c.AgentToken, tc.body)
			wantError(t, w, http.StatusBadRequest, tc.code)
		})
	}
	got := decode[clusterJSON](t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil))
	if got.Status != "pending" {
		t.Fatalf("an invalid heartbeat changed the cluster: %+v", got)
	}
}

func TestHeartbeat_AcceptsBoundaryValues(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	for _, body := range []any{beat("", 0), beat(strings.Repeat("v", 64), 1_000_000), beat("v1.30.2-eks-abc+build.1", 12)} {
		mustStatus(t, e.heartbeat(c.AgentToken, body), http.StatusNoContent)
	}
}

func TestHeartbeat_RateLimitedPerToken(t *testing.T) {
	e := newProductEnv(t)
	a := e.createCluster("edge-a", "staging")
	b := e.createCluster("edge-b", "staging")
	for i := range 30 {
		if w := e.heartbeat(a.AgentToken, beat("v1", 1)); w.Code != http.StatusNoContent {
			t.Fatalf("beat %d: %d %s", i+1, w.Code, w.Body)
		}
	}
	w := e.heartbeat(a.AgentToken, beat("v1", 1))
	wantError(t, w, http.StatusTooManyRequests, "rate_limited")
	if ra := w.Header().Get("Retry-After"); ra == "" || ra == "0" {
		t.Errorf("Retry-After = %q", ra)
	}
	// Another agent behind the same address keeps its own budget.
	mustStatus(t, e.heartbeat(b.AgentToken, beat("v1", 1)), http.StatusNoContent)
	// The window slides.
	e.clock.Advance(61 * time.Second)
	mustStatus(t, e.heartbeat(a.AgentToken, beat("v1", 1)), http.StatusNoContent)
}

// Guessing tokens must hit a wall that does not depend on the guesses being
// valid, and must not eat a valid agent's per-token budget or memory.
func TestHeartbeat_BadTokensAreRateLimitedByAddress(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	limited := -1
	for i := range 400 {
		w := e.heartbeat(fmt.Sprintf("guess-%d", i), beat("v1", 1), withRemote("203.0.113.50:1"))
		if w.Code == http.StatusTooManyRequests {
			limited = i
			break
		}
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d: %d", i, w.Code)
		}
	}
	if limited < 0 || limited > 200 {
		t.Fatalf("429 after %d bad guesses from one address, want a limit of at most ~120 a minute", limited)
	}
	// Someone else's address, and the real agent from another address, are unaffected.
	mustStatus(t, e.heartbeat(c.AgentToken, beat("v1", 1), withRemote("198.51.100.77:1")), http.StatusNoContent)
}

func TestHeartbeat_OnlyPostIsRouted(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		w := e.do(m, "/agent/v1/heartbeat", nil, withHeader("Authorization", "Bearer "+c.AgentToken))
		if w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
			t.Errorf("%s = %d", m, w.Code)
		}
	}
}

func TestHeartbeat_ResponsesAreNotCacheable(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("edge", "staging")
	for _, w := range []*httptest.ResponseRecorder{e.heartbeat(c.AgentToken, beat("v1", 1)), e.heartbeat("nope", beat("v1", 1))} {
		if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Errorf("Cache-Control = %q", cc)
		}
	}
}

// A 100.64.0.0/10 ingress is neither loopback nor private, so by default every
// agent behind it shares the ingress's rate-limit key. Listing its range in
// Config.TrustedProxies makes the limiter read the real client from
// X-Forwarded-For instead.
func TestHeartbeat_TrustedProxiesKeyTheLimiterOnForwardedFor(t *testing.T) {
	exhaust := func(e *productEnv, xff string) {
		for i := range 130 {
			e.heartbeat(fmt.Sprintf("guess-%d", i), beat("v1", 1), withRemote("100.64.1.2:1"), withHeader("X-Forwarded-For", xff))
		}
	}
	probe := func(e *productEnv, xff string) int {
		return e.heartbeat("another-guess", beat("v1", 1), withRemote("100.64.1.2:1"), withHeader("X-Forwarded-For", xff)).Code
	}

	unconfigured := newProductEnv(t)
	exhaust(unconfigured, "198.51.100.1")
	if got := probe(unconfigured, "198.51.100.2"); got != http.StatusTooManyRequests {
		t.Errorf("default: second client behind the CGNAT peer = %d, want 429 (shared key)", got)
	}

	_, cidr, _ := net.ParseCIDR("100.64.0.0/10")
	configured := newProductEnv(t, withConfig(func(c *api.Config) { c.TrustedProxies = []*net.IPNet{cidr} }))
	exhaust(configured, "198.51.100.1")
	if got := probe(configured, "198.51.100.1"); got != http.StatusTooManyRequests {
		t.Errorf("configured: same client = %d, want 429", got)
	}
	if got := probe(configured, "198.51.100.2"); got != http.StatusUnauthorized {
		t.Errorf("configured: second client = %d, want 401 (own key)", got)
	}
}
