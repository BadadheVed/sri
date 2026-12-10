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

// WithApprovalDecisionHandler hands every recorded Slack decision to the
// reconciler; without it the route behaves as before (see the existing
// interaction tests).
func TestNewRouter_WithApprovalDecisionHandlerReceivesSlackDecisions(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	memStore := store.NewMemoryStore()
	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")

	type call struct{ actionID, decidedBy, decision string }
	calls := make(chan call, 1)
	router := httpserver.NewRouter(slackClient, memStore, &fakeDiagnosisReceiver{}, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, nil, "",
		httpserver.WithApprovalDecisionHandler(func(_ context.Context, actionID, decidedBy, decision string) {
			calls <- call{actionID, decidedBy, decision}
		}))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, signedApproveRequest(t, "signing-secret", actionID))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	select {
	case got := <-calls:
		if got != (call{actionID, "alice", "approved"}) {
			t.Fatalf("handler got %+v, want the approved decision by alice for %s", got, actionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the approval decision handler was never called")
	}
}

func TestNewRouter_WithoutApprovalDecisionHandlerStillRecordsTheDecision(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	memStore := store.NewMemoryStore()
	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")
	router := newTestRouter(slackClient, memStore, &fakeDiagnosisReceiver{})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, signedApproveRequest(t, "signing-secret", actionID))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if memStore.Actions[actionID].Status != "approved" {
		t.Errorf("expected action status approved, got %q", memStore.Actions[actionID].Status)
	}
}
