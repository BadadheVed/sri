// backend/tests/slackapproval/slack_buttons_test.go
package slackapproval_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sre-platform/backend/internal/slackapproval"
)

// capture runs fn against a fake Slack and returns the decoded chat.postMessage body.
func capture(t *testing.T, fn func(c *slackapproval.Client)) map[string]any {
	t.Helper()
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("body is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true,"ts":"1700000000.000400"}`))
	}))
	defer server.Close()
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", server.Client())
	c.APIBaseURL = server.URL
	fn(c)
	return got
}

// Slack only sends an interaction callback when the message carries
// interactive buttons. Without them the approve path (InteractionHandler)
// can never be reached by a person.
func TestPostApproval_CarriesApproveAndDenyButtonsBoundToTheActionID(t *testing.T) {
	got := capture(t, func(c *slackapproval.Client) {
		if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
			IncidentID: "incident-1", ActionID: "action-42",
			FailureMode: "ProbeFailure", Action: "rollout_restart",
			Namespace: "default", Name: "web-1",
		}); err != nil {
			t.Fatalf("PostApproval: %v", err)
		}
	})

	if text, _ := got["text"].(string); !strings.Contains(text, "action-42") {
		t.Errorf("plain-text fallback must still carry the action id, got %q", text)
	}
	blocks, ok := got["blocks"].([]any)
	if !ok || len(blocks) == 0 {
		t.Fatalf("expected Block Kit blocks, got %v", got["blocks"])
	}
	buttons := map[string]string{} // action_id -> value
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		if block["type"] != "actions" {
			continue
		}
		elements, _ := block["elements"].([]any)
		for _, e := range elements {
			el, _ := e.(map[string]any)
			if el["type"] != "button" {
				continue
			}
			id, _ := el["action_id"].(string)
			val, _ := el["value"].(string)
			buttons[id] = val
		}
	}
	if buttons["approve"] != "action-42" || buttons["deny"] != "action-42" {
		t.Errorf("want approve and deny buttons whose value is the action id, got %v", buttons)
	}
}

func TestPostNotification_ForAnApprovedRunSaysWhoApprovedAndNotThatNoApprovalWasNeeded(t *testing.T) {
	got := capture(t, func(c *slackapproval.Client) {
		if _, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{
			IncidentID: "incident-1", ActionID: "action-42",
			FailureMode: "ProbeFailure", Action: "rollout_restart",
			Namespace: "default", Name: "web-1", Outcome: "resolved", ApprovedBy: "alice",
		}); err != nil {
			t.Fatalf("PostNotification: %v", err)
		}
	})
	text, _ := got["text"].(string)
	if strings.Contains(text, "no approval required") {
		t.Errorf("an approved run must not claim no approval was required: %q", text)
	}
	if !strings.Contains(text, "alice") || !strings.Contains(text, "approved") {
		t.Errorf("expected the approver's name and the word approved, got %q", text)
	}
}
