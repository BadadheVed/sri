// backend/tests/slackapproval/slack_test.go
package slackapproval_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/slackapproval"
)

func TestPostApproval_SendsMessageAndReturnsTimestamp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat.postMessage" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"ts":"1700000000.000100"}`))
	}))
	defer server.Close()

	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", server.Client())
	c.APIBaseURL = server.URL

	ts, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
		IncidentID: "incident-1", ActionID: "action-1",
		FailureMode: "CrashLoopBackOff", Action: "restart_pod",
		Namespace: "default", Name: "web-1",
	})
	if err != nil {
		t.Fatalf("PostApproval: %v", err)
	}
	if ts != "1700000000.000100" {
		t.Errorf("expected ts from Slack response, got %q", ts)
	}
}

func TestPostNotification_SendsMessageAndReturnsTimestamp(t *testing.T) {
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat.postMessage" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"ts":"1700000000.000200"}`))
	}))
	defer server.Close()

	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", server.Client())
	c.APIBaseURL = server.URL

	ts, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{
		IncidentID: "incident-1", ActionID: "action-1",
		FailureMode: "CrashLoopBackOff", Action: "restart_pod",
		Namespace: "default", Name: "web-1", Outcome: "resolved",
	})
	if err != nil {
		t.Fatalf("PostNotification: %v", err)
	}
	if ts != "1700000000.000200" {
		t.Errorf("expected ts from Slack response, got %q", ts)
	}
	if !strings.Contains(gotBody, "auto-remediated") || !strings.Contains(gotBody, "resolved") {
		t.Errorf("expected notification text to mention auto-remediation and outcome, got body: %s", gotBody)
	}
}

func signSlackRequest(secret string, timestamp string, body string) string {
	base := fmt.Sprintf("v0:%s:%s", timestamp, body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(base))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestInteractionHandler_ApprovesOnValidSignature(t *testing.T) {
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	d := &fakeDecider{}

	payload := url.Values{}
	payload.Set("payload", `{"actions":[{"action_id":"approve","value":"action-1"}],"user":{"username":"alice"}}`)
	body := payload.Encode()

	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	sig := signSlackRequest("signing-secret", timestamp, body)

	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", sig)
	rec := httptest.NewRecorder()

	c.InteractionHandler(d)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	calls := d.recorded()
	if len(calls) != 1 || calls[0].actionID != "action-1" || calls[0].decidedBy != "alice" || calls[0].decision != "approved" {
		t.Errorf("expected one approved decision by alice for action-1, got %+v", calls)
	}
}

func TestInteractionHandler_RejectsInvalidSignature(t *testing.T) {
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	d := &fakeDecider{}

	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader("payload=invalid"))
	req.Header.Set("X-Slack-Request-Timestamp", "1700000000")
	req.Header.Set("X-Slack-Signature", "v0=deadbeef")
	rec := httptest.NewRecorder()

	c.InteractionHandler(d)(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for invalid signature, got %d", rec.Code)
	}
	if n := len(d.recorded()); n != 0 {
		t.Errorf("an invalid signature must not reach Decide, got %d calls", n)
	}
}

func TestInteractionHandler_RejectsStaleTimestamp(t *testing.T) {
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	d := &fakeDecider{}

	body := "payload=invalid"
	// More than 5 minutes in the past, so the timestamp-freshness check
	// should reject the request even though the signature is otherwise
	// correctly computed over that (stale) timestamp and body — this
	// simulates a captured request being replayed later.
	timestamp := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	sig := signSlackRequest("signing-secret", timestamp, body)

	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", sig)
	rec := httptest.NewRecorder()

	c.InteractionHandler(d)(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for stale timestamp, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := len(d.recorded()); n != 0 {
		t.Errorf("a stale timestamp must not reach Decide, got %d calls", n)
	}
}

// A suspended CronJob is contained, not fixed: the note says so and tells the
// human how to unsuspend it, because SAGE has no unsuspend action.
func TestPostNotification_ContainedSaysNotFixedAndHowToUnsuspend(t *testing.T) {
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"ts":"1"}`))
	}))
	defer server.Close()
	c := slackapproval.NewClient("xoxb-test", "#sre", "signing-secret", server.Client())
	c.APIBaseURL = server.URL

	if _, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{
		IncidentID: "incident-1", ActionID: "action-1", FailureMode: "JobFailed", Action: "suspend_cronjob",
		Namespace: "batch", Name: "nightly-123", Target: "nightly", Outcome: "contained", ApprovedBy: "alice",
	}); err != nil {
		t.Fatal(err)
	}
	var msg struct{ Text string }
	if err := json.Unmarshal([]byte(gotBody), &msg); err != nil {
		t.Fatalf("body %s: %v", gotBody, err)
	}
	for _, want := range []string{
		"Outcome: contained",
		"CronJob nightly was suspended",
		"contained but NOT fixed",
		`kubectl patch cronjob nightly -n batch -p '{"spec":{"suspend":false}}'`,
	} {
		if !strings.Contains(msg.Text, want) {
			t.Errorf("notification text missing %q:\n%s", want, msg.Text)
		}
	}
}

// Other outcomes carry no unsuspend note.
func TestPostNotification_ResolvedHasNoUnsuspendNote(t *testing.T) {
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"ts":"1"}`))
	}))
	defer server.Close()
	c := slackapproval.NewClient("xoxb-test", "#sre", "signing-secret", server.Client())
	c.APIBaseURL = server.URL
	if _, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{Outcome: "resolved", Namespace: "a", Name: "b"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotBody, "suspend") {
		t.Errorf("a resolved note must not mention unsuspending: %s", gotBody)
	}
}

// Any other note about a CronJob the action may have suspended (the read-back
// failed or said not suspended) still says how to unsuspend it.
func TestPostNotification_AnyNoteWithACronJobTargetCarriesTheUnsuspendCommand(t *testing.T) {
	for _, outcome := range []string{"unverified", "unresolved"} {
		var gotBody string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			gotBody = string(body)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true,"ts":"1"}`))
		}))
		c := slackapproval.NewClient("xoxb-test", "#sre", "signing-secret", server.Client())
		c.APIBaseURL = server.URL
		if _, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{
			Action: "suspend_cronjob", Namespace: "batch", Name: "nightly-1", Target: "nightly", Outcome: outcome,
		}); err != nil {
			t.Fatal(err)
		}
		server.Close()
		var msg struct{ Text string }
		if err := json.Unmarshal([]byte(gotBody), &msg); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(msg.Text, `kubectl patch cronjob nightly -n batch -p '{"spec":{"suspend":false}}'`) || !strings.Contains(msg.Text, "may") {
			t.Errorf("%s note must say the CronJob may be suspended and how to unsuspend it:\n%s", outcome, msg.Text)
		}
		if strings.Contains(msg.Text, "contained but NOT fixed") {
			t.Errorf("%s note must not claim it is contained:\n%s", outcome, msg.Text)
		}
	}
}
