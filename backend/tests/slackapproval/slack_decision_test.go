// backend/tests/slackapproval/slack_decision_test.go
package slackapproval_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

// buttonRequest is a correctly signed interaction for the given button
// ("approve" or "deny"), action and Slack user.
func buttonRequest(secret, buttonID, actionID, user string) *http.Request {
	payload := url.Values{}
	payload.Set("payload", `{"actions":[{"action_id":"`+buttonID+`","value":"`+actionID+`"}],"user":{"username":"`+user+`"}}`)
	body := payload.Encode()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signSlackRequest(secret, timestamp, body))
	return req
}

// decisionCall captures what the callback saw. The context is inspected inside
// the callback because the handler cancels it as soon as the callback returns.
type decisionCall struct {
	actionID, decidedBy, outcome string
	ctxErr                       error
	hasDeadline                  bool
	untilDeadline                time.Duration
}

func newClientAndAction(t *testing.T) (*slackapproval.Client, *store.MemoryStore, string) {
	t.Helper()
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	memStore := store.NewMemoryStore()
	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")
	return c, memStore, actionID
}

func TestInteractionHandler_CallsDecisionCallbackAfterRecording(t *testing.T) {
	for _, tc := range []struct{ button, decision string }{{"approve", "approved"}, {"deny", "denied"}} {
		t.Run(tc.decision, func(t *testing.T) {
			c, memStore, actionID := newClientAndAction(t)
			calls := make(chan decisionCall, 1)
			handler := c.InteractionHandler(memStore, func(ctx context.Context, actionID, decidedBy, decision string) {
				deadline, ok := ctx.Deadline()
				calls <- decisionCall{actionID: actionID, decidedBy: decidedBy, outcome: decision, ctxErr: ctx.Err(), hasDeadline: ok, untilDeadline: time.Until(deadline)}
			})

			rec := httptest.NewRecorder()
			handler(rec, buttonRequest("signing-secret", tc.button, actionID, "alice"))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}

			select {
			case got := <-calls:
				if got.actionID != actionID || got.decidedBy != "alice" || got.outcome != tc.decision {
					t.Fatalf("callback got (%q, %q, %q), want (%q, alice, %q)", got.actionID, got.decidedBy, got.outcome, actionID, tc.decision)
				}
				// The request context dies when the handler returns, so the
				// callback must get its own, bounded context.
				if got.ctxErr != nil {
					t.Errorf("callback context must outlive the request, got %v", got.ctxErr)
				}
				if !got.hasDeadline || got.untilDeadline > 2*time.Minute+time.Second || got.untilDeadline < time.Minute {
					t.Errorf("callback context must carry a deadline of about 2 minutes, got %v (set: %v)", got.untilDeadline, got.hasDeadline)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("decision callback was never called")
			}
			if memStore.Approvals[0].Decision != tc.decision {
				t.Errorf("decision must be recorded before the callback runs, got %+v", memStore.Approvals)
			}
		})
	}
}

// Slack needs a reply within 3 seconds; the action runs for much longer, so
// the callback must not hold the response.
func TestInteractionHandler_Returns200WhileTheCallbackIsStillBlocked(t *testing.T) {
	c, memStore, actionID := newClientAndAction(t)
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	handler := c.InteractionHandler(memStore, func(context.Context, string, string, string) {
		close(started)
		<-release
		close(finished)
	})

	rec := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		handler(rec, buttonRequest("signing-secret", "approve", actionID, "alice"))
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("handler did not return while the callback was blocked")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("callback never started")
	}
	close(release)
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("callback did not finish after release")
	}
}

func TestInteractionHandler_RejectedRequestsNeverCallTheCallback(t *testing.T) {
	c, memStore, actionID := newClientAndAction(t)
	var called atomic.Int32
	handler := c.InteractionHandler(memStore, func(context.Context, string, string, string) { called.Add(1) })

	badSig := buttonRequest("signing-secret", "approve", actionID, "alice")
	badSig.Header.Set("X-Slack-Signature", "v0=deadbeef")
	wrongSecret := buttonRequest("some-other-secret", "approve", actionID, "alice")
	stale := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader("payload=x"))
	stale.Header.Set("X-Slack-Request-Timestamp", strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10))
	stale.Header.Set("X-Slack-Signature", signSlackRequest("signing-secret", stale.Header.Get("X-Slack-Request-Timestamp"), "payload=x"))
	// Valid signature but the store refuses the decision (unknown action).
	unknownAction := buttonRequest("signing-secret", "approve", "no-such-action", "alice")

	for name, req := range map[string]*http.Request{"bad signature": badSig, "wrong secret": wrongSecret, "stale timestamp": stale, "unknown action": unknownAction} {
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("%s: expected a rejection, got 200", name)
		}
	}

	time.Sleep(50 * time.Millisecond) // a callback started by mistake would be running by now
	if got := called.Load(); got != 0 {
		t.Fatalf("callback must only run for a verified, recorded decision, ran %d times", got)
	}
	if len(memStore.Approvals) != 0 {
		t.Errorf("rejected requests must not record decisions, got %+v", memStore.Approvals)
	}
}

// With no callback (or a nil one) the handler is exactly what it was: record
// the decision and answer 200.
func TestInteractionHandler_WithoutCallbackStillRecordsTheDecision(t *testing.T) {
	for name, opts := range map[string][]slackapproval.DecisionFunc{"none": nil, "nil func": {nil}} {
		t.Run(name, func(t *testing.T) {
			c, memStore, actionID := newClientAndAction(t)
			rec := httptest.NewRecorder()

			c.InteractionHandler(memStore, opts...)(rec, buttonRequest("signing-secret", "deny", actionID, "bob"))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", rec.Code)
			}
			if memStore.Actions[actionID].Status != "denied" {
				t.Errorf("expected action status denied, got %q", memStore.Actions[actionID].Status)
			}
		})
	}
}

// The callback is the reconciler running a remediation; a bug there must cost
// that one action, not the whole backend process.
func TestInteractionHandler_PanickingCallbackDoesNotCrashTheProcess(t *testing.T) {
	c, memStore, actionID := newClientAndAction(t)
	done := make(chan struct{})
	handler := c.InteractionHandler(memStore, func(context.Context, string, string, string) {
		defer close(done)
		panic("boom")
	})

	rec := httptest.NewRecorder()
	handler(rec, buttonRequest("signing-secret", "approve", actionID, "alice"))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("callback never ran")
	}
	time.Sleep(50 * time.Millisecond) // let the recovered panic unwind; an unrecovered one would have killed this process
}
