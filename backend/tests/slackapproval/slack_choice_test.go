// backend/tests/slackapproval/slack_choice_test.go
package slackapproval_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"sre-platform/backend/internal/slackapproval"
)

func actionsBlocks(t *testing.T, got map[string]any) []map[string]any {
	t.Helper()
	blocks, _ := got["blocks"].([]any)
	var out []map[string]any
	for _, b := range blocks {
		block, _ := b.(map[string]any)
		if block["type"] == "actions" {
			out = append(out, block)
		}
	}
	return out
}

// With Choices the actions block carries a static_select of the names BEFORE
// the Approve and Deny buttons, in the same block.
func TestPostApproval_WithChoicesCarriesADropdownBeforeTheButtons(t *testing.T) {
	got := capture(t, func(c *slackapproval.Client) {
		if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
			IncidentID: "incident-1", ActionID: "action-42",
			FailureMode: "ImagePullError", Action: "set_image_pull_secret",
			Namespace: "shop", Name: "web-1",
			Choices:      []string{"ghcr", "regcred"},
			ChoicePrompt: "Pick the pull secret to add, then Approve.",
		}); err != nil {
			t.Fatalf("PostApproval: %v", err)
		}
	})
	if text, _ := got["text"].(string); !strings.Contains(text, "Pick the pull secret to add, then Approve.") {
		t.Errorf("text = %q, want the choice prompt", text)
	}
	acts := actionsBlocks(t, got)
	if len(acts) != 1 || acts[0]["block_id"] != "approval_action-42" {
		t.Fatalf("actions blocks = %v, want one with block_id approval_action-42", acts)
	}
	elements, _ := acts[0]["elements"].([]any)
	if len(elements) != 3 {
		t.Fatalf("elements = %v, want select + approve + deny", elements)
	}
	sel, _ := elements[0].(map[string]any)
	if sel["type"] != "static_select" || sel["action_id"] != "choose_pull_secret" {
		t.Fatalf("first element = %v, want the choose_pull_secret static_select", sel)
	}
	placeholder, _ := sel["placeholder"].(map[string]any)
	if placeholder["type"] != "plain_text" || placeholder["text"] != "Pick the pull secret" {
		t.Errorf("placeholder = %v", placeholder)
	}
	options, _ := sel["options"].([]any)
	var values []string
	for _, o := range options {
		opt, _ := o.(map[string]any)
		text, _ := opt["text"].(map[string]any)
		if text["type"] != "plain_text" || text["text"] != opt["value"] {
			t.Errorf("option = %v, want plain_text text equal to its value", opt)
		}
		v, _ := opt["value"].(string)
		values = append(values, v)
	}
	if strings.Join(values, ",") != "ghcr,regcred" {
		t.Errorf("option values = %v, want ghcr,regcred", values)
	}
	for i, want := range []string{"approve", "deny"} {
		btn, _ := elements[i+1].(map[string]any)
		if btn["type"] != "button" || btn["action_id"] != want || btn["value"] != "action-42" {
			t.Errorf("element %d = %v, want the %s button", i+1, btn, want)
		}
	}
}

// NoChoice: a choice is needed and there is nothing to choose from, so no
// button at all is posted; the text explains why.
func TestPostApproval_NoChoicePostsNoButtons(t *testing.T) {
	got := capture(t, func(c *slackapproval.Client) {
		if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
			IncidentID: "incident-1", ActionID: "action-42",
			FailureMode: "ImagePullError", Action: "set_image_pull_secret",
			Namespace: "shop", Name: "web-1",
			NoChoice: true, ChoicePrompt: "No pull secret was found in shop.",
		}); err != nil {
			t.Fatalf("PostApproval: %v", err)
		}
	})
	if acts := actionsBlocks(t, got); len(acts) != 0 {
		t.Fatalf("want no actions block, got %v", acts)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), `"button"`) || strings.Contains(string(raw), "static_select") {
		t.Fatalf("no interactive element may be posted: %s", raw)
	}
	if text, _ := got["text"].(string); !strings.Contains(text, "No pull secret was found in shop.") || !strings.Contains(text, "Nothing will run") {
		t.Errorf("text = %q", text)
	}
}

// blockActionsBody is a block_actions payload: the element that fired (its
// action_id and block_id), plus the selected dropdown value in state.values.
func blockActionsBody(actionID, elementID, selected, responseURL string) string {
	action := map[string]any{"action_id": elementID, "block_id": "approval_" + actionID, "value": actionID}
	if elementID == "choose_pull_secret" {
		action = map[string]any{"action_id": elementID, "block_id": "approval_" + actionID, "type": "static_select",
			"selected_option": map[string]any{"value": selected}}
	}
	p := map[string]any{
		"actions": []any{action},
		"user":    map[string]string{"username": "alice"},
	}
	if selected != "" {
		p["state"] = map[string]any{"values": map[string]any{
			"approval_" + actionID: map[string]any{
				"choose_pull_secret": map[string]any{"type": "static_select", "selected_option": map[string]any{
					"text": map[string]any{"type": "plain_text", "text": selected}, "value": selected,
				}},
			},
		}}
	}
	if responseURL != "" {
		p["response_url"] = responseURL
	}
	raw, _ := json.Marshal(p)
	form := url.Values{}
	form.Set("payload", string(raw))
	return form.Encode()
}

// Changing the dropdown (or any element that is not Approve or Deny) is
// acknowledged and does nothing else: no decision, no reply.
func TestInteractionHandler_ADropdownChangeOrUnknownElementDecidesNothing(t *testing.T) {
	srv := newResponseServer(t)
	c := clientFor(srv)
	d := &fakeDecider{}
	for name, body := range map[string]string{
		"dropdown change": blockActionsBody("action-1", "choose_pull_secret", "regcred", srv.URL+"/x"),
		"unknown element": blockActionsBody("action-1", "something-else", "", srv.URL+"/x"),
	} {
		rec := httptest.NewRecorder()
		c.InteractionHandler(d)(rec, signedRequest("signing-secret", body))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200", name, rec.Code)
		}
	}
	if n := len(d.recorded()); n != 0 {
		t.Fatalf("a non-button element must not reach Decide, got %d calls", n)
	}
	srv.expectNone(t)
}

// Even with no Decider wired, a dropdown change is just acknowledged.
func TestInteractionHandler_ADropdownChangeIsAcknowledgedWithoutADecider(t *testing.T) {
	rec := httptest.NewRecorder()
	newClient().InteractionHandler(nil)(rec, signedRequest("signing-secret", blockActionsBody("action-1", "choose_pull_secret", "regcred", "")))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
}

// Approve passes the dropdown's current value on; Deny never passes one.
func TestInteractionHandler_ApprovePassesTheSelectedChoice(t *testing.T) {
	for _, tc := range []struct{ button, selected, wantDecision, wantChosen string }{
		{"approve", "regcred", "approved", "regcred"},
		{"approve", "", "approved", ""},
		{"deny", "regcred", "denied", ""},
	} {
		d := &fakeDecider{}
		rec := httptest.NewRecorder()
		newClient().InteractionHandler(d)(rec, signedRequest("signing-secret", blockActionsBody("action-9", tc.button, tc.selected, "")))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s/%q: got %d", tc.button, tc.selected, rec.Code)
		}
		calls := d.recorded()
		if len(calls) != 1 || calls[0].actionID != "action-9" || calls[0].decision != tc.wantDecision || calls[0].chosen != tc.wantChosen {
			t.Errorf("%s with %q selected: calls = %+v, want decision %s chosen %q", tc.button, tc.selected, calls, tc.wantDecision, tc.wantChosen)
		}
	}
}

// An approval that needs a choice and got none (or one it never offered) is
// not decided: the clicker gets a reply only they see, and the message with
// its buttons is left in place.
func TestInteractionHandler_ChoiceProblemsGetAnEphemeralReplyAndKeepTheButtons(t *testing.T) {
	for _, kind := range []string{slackapproval.OutcomeChoiceRequired, slackapproval.OutcomeChoiceInvalid} {
		t.Run(kind, func(t *testing.T) {
			srv := newResponseServer(t)
			d := &fakeDecider{outcome: &slackapproval.DecisionOutcome{Kind: kind, Decision: "approved"}}
			rec := httptest.NewRecorder()
			clientFor(srv).InteractionHandler(d)(rec, signedRequest("signing-secret", blockActionsBody("action-1", "approve", "", srv.URL+"/actions/T1/2/x")))
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200", rec.Code)
			}
			body := srv.waitFor(t, 1)[0]
			if body["replace_original"] != false || body["response_type"] != "ephemeral" {
				t.Errorf("reply = %v, want replace_original false and response_type ephemeral", body)
			}
			text, _ := body["text"].(string)
			if !strings.Contains(text, "Pick a pull secret from the list first") || !strings.Contains(text, "Nothing was run") {
				t.Errorf("reply text = %q", text)
			}
		})
	}
}

// Slack mrkdwn control characters become entities, & first so nothing is
// escaped twice.
func TestEscapeMrkdwn(t *testing.T) {
	for in, want := range map[string]string{
		"plain text":          "plain text",
		"<@U123> & <!here>":   "&lt;@U123&gt; &amp; &lt;!here&gt;",
		"a &lt; b":            "a &amp;lt; b",
		"<https://x.test|go>": "&lt;https://x.test|go&gt;",
	} {
		if got := slackapproval.EscapeMrkdwn(in); got != want {
			t.Errorf("EscapeMrkdwn(%q) = %q, want %q", in, got, want)
		}
	}
}
