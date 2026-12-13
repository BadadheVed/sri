// backend/tests/slackapproval/slack_decision_test.go
package slackapproval_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/slackapproval"
)

// interactionBody is a Slack block_actions payload: the clicked button, the
// action id it carries, the user, and (when not empty) the response_url Slack
// offers for replacing the message.
func interactionBody(buttonID, actionID, user, responseURL string) string {
	p := map[string]any{
		"actions": []map[string]string{{"action_id": buttonID, "value": actionID}},
		"user":    map[string]string{"username": user},
	}
	if responseURL != "" {
		p["response_url"] = responseURL
	}
	raw, _ := json.Marshal(p)
	form := url.Values{}
	form.Set("payload", string(raw))
	return form.Encode()
}

func signedRequest(secret, body string) *http.Request {
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signSlackRequest(secret, timestamp, body))
	return req
}

// buttonRequest is a correctly signed interaction for the given button
// ("approve" or "deny"), action and Slack user, with no response_url.
func buttonRequest(secret, buttonID, actionID, user string) *http.Request {
	return signedRequest(secret, interactionBody(buttonID, actionID, user, ""))
}

type decideCall struct {
	ctx                                   context.Context
	actionID, decidedBy, decision, chosen string
}

// fakeDecider records every Decide call and answers with a fixed outcome. With
// no outcome set it answers "decided" for whatever the click asked.
type fakeDecider struct {
	mu      sync.Mutex
	calls   []decideCall
	outcome *slackapproval.DecisionOutcome
}

func (f *fakeDecider) Decide(ctx context.Context, actionID, decidedBy, decision, chosen string) slackapproval.DecisionOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, decideCall{ctx, actionID, decidedBy, decision, chosen})
	if f.outcome != nil {
		return *f.outcome
	}
	return slackapproval.DecisionOutcome{Kind: "decided", Decision: decision}
}

func (f *fakeDecider) recorded() []decideCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]decideCall(nil), f.calls...)
}

func newClient() *slackapproval.Client {
	return slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
}

type ctxKey struct{}

// Approve and Deny become "approved" and "denied" and reach the Decider with
// the request's own context and the Slack user. Any other element is not a
// decision at all (slack_choice_test.go).
func TestInteractionHandler_MapsButtonsToDecisionsAndUsesTheRequestContext(t *testing.T) {
	for _, tc := range []struct{ button, decision string }{{"approve", "approved"}, {"deny", "denied"}} {
		t.Run(tc.button, func(t *testing.T) {
			d := &fakeDecider{}
			req := buttonRequest("signing-secret", tc.button, "action-7", "alice")
			req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, "request-scoped"))
			rec := httptest.NewRecorder()

			newClient().InteractionHandler(d)(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			calls := d.recorded()
			if len(calls) != 1 {
				t.Fatalf("Decide must be called exactly once, got %d", len(calls))
			}
			got := calls[0]
			if got.actionID != "action-7" || got.decidedBy != "alice" || got.decision != tc.decision {
				t.Fatalf("Decide got (%q, %q, %q), want (action-7, alice, %q)", got.actionID, got.decidedBy, got.decision, tc.decision)
			}
			if got.ctx.Value(ctxKey{}) != "request-scoped" {
				t.Errorf("Decide must be handed the request's context")
			}
		})
	}
}

// The signature is verified before anything is parsed, and a rejected request
// never reaches the Decider.
func TestInteractionHandler_RejectedRequestsNeverDecide(t *testing.T) {
	d := &fakeDecider{}
	handler := newClient().InteractionHandler(d)

	badSig := buttonRequest("signing-secret", "approve", "action-1", "alice")
	badSig.Header.Set("X-Slack-Signature", "v0=deadbeef")
	wrongSecret := buttonRequest("some-other-secret", "approve", "action-1", "alice")
	stale := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader("payload=x"))
	stale.Header.Set("X-Slack-Request-Timestamp", strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10))
	stale.Header.Set("X-Slack-Signature", signSlackRequest("signing-secret", stale.Header.Get("X-Slack-Request-Timestamp"), "payload=x"))
	// A correctly signed body that is not a Slack payload is refused after the signature check.
	garbage := signedRequest("signing-secret", "payload="+url.QueryEscape("not json"))
	noActions := signedRequest("signing-secret", "payload="+url.QueryEscape(`{"actions":[],"user":{"username":"alice"}}`))
	unsignedGarbage := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader("payload=not json"))

	for name, tc := range map[string]struct {
		req  *http.Request
		code int
	}{
		"bad signature":    {badSig, http.StatusUnauthorized},
		"wrong secret":     {wrongSecret, http.StatusUnauthorized},
		"stale timestamp":  {stale, http.StatusUnauthorized},
		"no signature":     {unsignedGarbage, http.StatusUnauthorized},
		"signed garbage":   {garbage, http.StatusBadRequest},
		"signed no action": {noActions, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		handler(rec, tc.req)
		if rec.Code != tc.code {
			t.Errorf("%s: got %d, want %d", name, rec.Code, tc.code)
		}
	}
	if n := len(d.recorded()); n != 0 {
		t.Fatalf("a rejected request must not reach Decide, got %d calls", n)
	}
}

// A handler wired to no Decider (nothing could record or run the decision)
// refuses after the signature check instead of pretending to have decided.
func TestInteractionHandler_WithoutADeciderAnswersUnavailable(t *testing.T) {
	handler := newClient().InteractionHandler(nil)

	rec := httptest.NewRecorder()
	handler(rec, buttonRequest("signing-secret", "approve", "action-1", "alice"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler(rec, buttonRequest("wrong-secret", "approve", "action-1", "alice"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unsigned request must still be 401, got %d", rec.Code)
	}
}

// A store failure is the only 500, and nothing is replaced in Slack: the
// buttons stay so the person can click again.
func TestInteractionHandler_ErrorOutcomeIs500AndLeavesTheMessageAlone(t *testing.T) {
	srv := newResponseServer(t)
	c := clientFor(srv)
	d := &fakeDecider{outcome: &slackapproval.DecisionOutcome{Kind: "error", Decision: "approved"}}

	rec := httptest.NewRecorder()
	c.InteractionHandler(d)(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", srv.URL+"/actions/T1/2/x")))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
	srv.expectNone(t)
}

// responseServer stands in for hooks.slack.com: TLS, because response URLs must
// be https, and it records every body POSTed to it.
type responseServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
	hits   int
	paths  []string
	block  chan struct{} // when non-nil, handlers wait on it before answering
}

func newResponseServer(t *testing.T) *responseServer {
	t.Helper()
	rs := &responseServer{}
	rs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		rs.mu.Lock()
		rs.hits++
		rs.paths = append(rs.paths, r.URL.Path)
		rs.bodies = append(rs.bodies, parsed)
		block := rs.block
		rs.mu.Unlock()
		if block != nil {
			<-block
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("replacement Content-Type = %q, want application/json", r.Header.Get("Content-Type"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(rs.Close)
	return rs
}

// clientFor builds a client whose http client trusts srv and which accepts
// srv's host as a response_url host, the way production accepts hooks.slack.com.
func clientFor(srv *responseServer) *slackapproval.Client {
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", srv.Client())
	c.SetResponseHost(srv.Listener.Addr().String())
	return c
}

func (rs *responseServer) waitFor(t *testing.T, n int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rs.mu.Lock()
		got := append([]map[string]any(nil), rs.bodies...)
		rs.mu.Unlock()
		if len(got) >= n {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d replacement(s), got %d", n, len(got))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (rs *responseServer) expectNone(t *testing.T) {
	t.Helper()
	time.Sleep(150 * time.Millisecond) // a replacement started by mistake would have arrived by now
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.hits != 0 {
		t.Fatalf("response_url must not have been called, got %d call(s) to %v", rs.hits, rs.paths)
	}
}

// replacement checks the body is a button-free replacement carrying text.
func replacement(t *testing.T, body map[string]any, wantText string) {
	t.Helper()
	if body["replace_original"] != true {
		t.Errorf("replace_original = %v, want true", body["replace_original"])
	}
	if body["text"] != wantText {
		t.Errorf("text = %q, want %q", body["text"], wantText)
	}
	blocks, _ := body["blocks"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("want exactly one block, got %v", body["blocks"])
	}
	block, _ := blocks[0].(map[string]any)
	if block["type"] != "section" {
		t.Errorf("block type = %v, want section", block["type"])
	}
	text, _ := block["text"].(map[string]any)
	if text["text"] != wantText {
		t.Errorf("section text = %q, want %q", text["text"], wantText)
	}
	raw, _ := json.Marshal(body)
	for _, forbidden := range []string{`"actions"`, `"button"`, `"value"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("the replacement must carry no buttons, found %s in %s", forbidden, raw)
		}
	}
}

func TestInteractionHandler_ReplacesTheMessageWithWhatHappened(t *testing.T) {
	for _, tc := range []struct {
		name    string
		button  string
		outcome slackapproval.DecisionOutcome
		want    string
	}{
		{"approved", "approve", slackapproval.DecisionOutcome{Kind: "decided", Decision: "approved"}, "Approved by alice. SAGE is running it."},
		{"denied", "deny", slackapproval.DecisionOutcome{Kind: "decided", Decision: "denied"}, "Denied by alice."},
		{"duplicate of an approval", "deny", slackapproval.DecisionOutcome{Kind: "already_decided", Decision: "denied", By: "bob", First: "approved"}, "Already approved by bob (your click was ignored)."},
		{"duplicate of a denial", "approve", slackapproval.DecisionOutcome{Kind: "already_decided", Decision: "approved", By: "bob", First: "denied"}, "Already denied by bob (your click was ignored)."},
		{"expired", "approve", slackapproval.DecisionOutcome{Kind: "expired", Decision: "approved"}, "This approval expired. Nothing was run."},
		{"not found", "approve", slackapproval.DecisionOutcome{Kind: "not_found", Decision: "approved"}, "SAGE no longer has this approval. Nothing was run."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newResponseServer(t)
			d := &fakeDecider{outcome: &tc.outcome}
			rec := httptest.NewRecorder()

			clientFor(srv).InteractionHandler(d)(rec, signedRequest("signing-secret", interactionBody(tc.button, "action-1", "alice", srv.URL+"/actions/T1/2/secret")))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			bodies := srv.waitFor(t, 1)
			replacement(t, bodies[0], tc.want)
			if srv.paths[0] != "/actions/T1/2/secret" {
				t.Errorf("replacement went to %q, want the response_url path", srv.paths[0])
			}
		})
	}
}

// Slack gives three seconds; a slow or stuck response_url must not hold the answer.
func TestInteractionHandler_AnswersWhileTheReplacementIsStillInFlight(t *testing.T) {
	srv := newResponseServer(t)
	srv.block = make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-srv.block:
		default:
			close(srv.block)
		}
	})
	c := clientFor(srv)

	rec := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		c.InteractionHandler(&fakeDecider{})(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", srv.URL+"/x")))
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("the handler did not return while the response_url server was blocked")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	srv.waitFor(t, 1) // the replacement did start, in the background
	close(srv.block)
}

// Only https://hooks.slack.com is ever called. Anything else (including a
// server that would answer) is ignored, and the click is still decided.
func TestInteractionHandler_NeverCallsAResponseURLThatIsNotSlack(t *testing.T) {
	srv := newResponseServer(t) // https and reachable, but not hooks.slack.com

	d := &fakeDecider{}
	// The production client: no host override.
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", srv.Client())
	urls := map[string]string{
		"foreign host over https":   srv.URL + "/actions/T1/2/secret",
		"userinfo that names slack": strings.Replace(srv.URL, "https://", "https://hooks.slack.com@", 1) + "/x",
		"not a url":                 "://nope",
		"relative":                  "/actions/T1/2/secret",
		"scheme-relative":           "//hooks.slack.com/x",
	}
	for name, responseURL := range urls {
		rec := httptest.NewRecorder()
		c.InteractionHandler(d)(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", responseURL)))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: the click must still be decided, got %d", name, rec.Code)
		}
	}
	if n := len(d.recorded()); n != len(urls) {
		t.Fatalf("every click must be decided, got %d Decide calls for %d requests", n, len(urls))
	}
	srv.expectNone(t)
}

// A plain-http URL is refused even when its host is the allowed one.
func TestInteractionHandler_NeverCallsAPlainHTTPResponseURL(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	t.Cleanup(plain.Close)
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", plain.Client())
	c.SetResponseHost(plain.Listener.Addr().String()) // right host, wrong scheme

	rec := httptest.NewRecorder()
	d := &fakeDecider{}
	c.InteractionHandler(d)(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", plain.URL+"/actions/T1/2/secret")))

	if rec.Code != http.StatusOK || len(d.recorded()) != 1 {
		t.Fatalf("the click must still be decided: code %d, %d Decide calls", rec.Code, len(d.recorded()))
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("a plain-http response_url must never be called, got %d hit(s)", hits)
	}
}

func TestInteractionHandler_MissingResponseURLIsFine(t *testing.T) {
	srv := newResponseServer(t)
	d := &fakeDecider{}
	rec := httptest.NewRecorder()

	clientFor(srv).InteractionHandler(d)(rec, buttonRequest("signing-secret", "approve", "action-1", "alice"))

	if rec.Code != http.StatusOK || len(d.recorded()) != 1 {
		t.Fatalf("a click without response_url is still decided: code %d, %d calls", rec.Code, len(d.recorded()))
	}
	srv.expectNone(t)
}

// An allowed host must not be able to bounce the POST somewhere else.
func TestInteractionHandler_DoesNotFollowRedirectsFromTheResponseURL(t *testing.T) {
	elsewhere := newResponseServer(t)
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", redirector.Client())
	c.SetResponseHost(redirector.Listener.Addr().String())

	rec := httptest.NewRecorder()
	c.InteractionHandler(&fakeDecider{})(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", redirector.URL+"/x")))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	elsewhere.expectNone(t)
}

// The allow-list itself: https and exactly hooks.slack.com, nothing nearby.
func TestResponseURLAllowed(t *testing.T) {
	c := newClient()
	for raw, want := range map[string]bool{
		"https://hooks.slack.com/actions/T1/2/secret":     true,
		"https://hooks.slack.com/actions/T1/2/secret?x=1": true,
		"https://HOOKS.slack.com/actions/T1/2/secret":     true,
		"http://hooks.slack.com/actions/T1/2/secret":      false,
		"https://hooks.slack.com.evil.example/x":          false,
		"https://evilhooks.slack.com/x":                   false,
		"https://x.hooks.slack.com/x":                     false,
		"https://slack.com/x":                             false,
		"https://evil.example/hooks.slack.com":            false,
		"https://hooks.slack.com:8443/x":                  false,
		"https://hooks.slack.com@evil.example/x":          false,
		"https://evil.example@hooks.slack.com/x":          false,
		"ftp://hooks.slack.com/x":                         false,
		"//hooks.slack.com/x":                             false,
		"hooks.slack.com/x":                               false,
		"":                                                false,
		"://":                                             false,
	} {
		if got := c.ResponseURLAllowed(raw); got != want {
			t.Errorf("ResponseURLAllowed(%q) = %v, want %v", raw, got, want)
		}
	}
}
