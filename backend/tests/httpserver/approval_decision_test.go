// backend/tests/httpserver/approval_decision_test.go
package httpserver_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

func signedApproveRequest(t *testing.T, secret, actionID string) *http.Request {
	t.Helper()
	form := url.Values{}
	form.Set("payload", `{"actions":[{"action_id":"approve","value":"`+actionID+`"}],"user":{"username":"alice"}}`)
	body := form.Encode()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	return req
}

type decisionCall struct{ actionID, decidedBy, decision string }

type fakeDecider struct {
	mu    sync.Mutex
	calls []decisionCall
}

func (f *fakeDecider) Decide(_ context.Context, actionID, decidedBy, decision, _ string) slackapproval.DecisionOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, decisionCall{actionID, decidedBy, decision})
	return slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeDecided, Decision: decision}
}

func (f *fakeDecider) recorded() []decisionCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]decisionCall(nil), f.calls...)
}

// WithApprovalDecider hands every Slack click to the reconciler's Decide.
func TestNewRouter_WithApprovalDeciderReceivesSlackDecisions(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	d := &fakeDecider{}
	router := httpserver.NewRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{}, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, nil, "",
		httpserver.WithApprovalDecider(d))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, signedApproveRequest(t, "signing-secret", "action-9"))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := d.recorded(); len(got) != 1 || got[0] != (decisionCall{"action-9", "alice", "approved"}) {
		t.Fatalf("decider got %+v, want the approved decision by alice for action-9", got)
	}
}

// With no decider nothing could record or run a decision, so the route says so
// instead of answering 200 for a click it dropped. The old behaviour (record the
// decision in the store and run nothing) is exactly the bug durable approvals fix.
func TestNewRouter_WithoutApprovalDeciderRefusesSlackDecisions(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	memStore := store.NewMemoryStore()
	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")
	router := newTestRouter(slackClient, memStore, &fakeDiagnosisReceiver{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, signedApproveRequest(t, "signing-secret", actionID))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if memStore.Actions[actionID].Status == "approved" {
		t.Errorf("a click nobody can act on must not be recorded as a decision")
	}
}
