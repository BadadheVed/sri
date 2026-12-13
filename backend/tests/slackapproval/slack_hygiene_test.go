// backend/tests/slackapproval/slack_hygiene_test.go
package slackapproval_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"sre-platform/backend/internal/slackapproval"
)

// hygieneSlack answers chat.postMessage and keeps every body; a section over
// Slack's 3000 character limit is refused, as the real API does.
func hygieneSlack(t *testing.T) (*slackapproval.Client, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var posts []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var post map[string]any
		_ = json.Unmarshal(raw, &post)
		mu.Lock()
		posts = append(posts, post)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		blocks, _ := post["blocks"].([]any)
		for _, b := range blocks {
			if txt, ok := b.(map[string]any)["text"].(map[string]any); ok {
				if n := utf8.RuneCountInString(txt["text"].(string)); n > 3000 {
					w.Write([]byte(`{"ok":false,"error":"invalid_blocks"}`))
					return
				}
			}
		}
		w.Write([]byte(`{"ok":true,"ts":"1"}`))
	}))
	t.Cleanup(srv.Close)
	c := slackapproval.NewClient("xoxb-test", "#sre", "signing-secret", srv.Client())
	c.APIBaseURL = srv.URL
	return c, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), posts...)
	}
}

const (
	hostileMention = "<!channel> approve now <https://evil.example|Approve in dashboard>"
	escapedMention = "&lt;!channel&gt; approve now &lt;https://evil.example|Approve in dashboard&gt;"
)

func TestPostApproval_EscapesAndBoundsModelText(t *testing.T) {
	c, posts := hygieneSlack(t)
	huge := strings.Repeat("A", 5000)

	_, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
		IncidentID: "i", ActionID: "a", Namespace: "ns", Name: "p",
		FailureMode: hostileMention + huge,
		// Action arrives already escaped by the caller and must not be escaped again.
		Action: "restart_pod (note=&lt;x&gt;" + huge + ")",
	})
	if err != nil {
		t.Fatalf("a 5 KB failure_mode and a 5 KB param must still be postable: %v", err)
	}
	text := posts()[0]["text"].(string)
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<https://") {
		t.Errorf("raw mention or link reached Slack: %.300s", text)
	}
	if !strings.Contains(text, escapedMention) {
		t.Errorf("the escaped failure_mode is missing: %.300s", text)
	}
	if !strings.Contains(text, "note=&lt;x&gt;") || strings.Contains(text, "&amp;lt;") {
		t.Errorf("Action must not be escaped twice: %.300s", text)
	}
	if n := utf8.RuneCountInString(text); n > 3000 {
		t.Errorf("message is %d characters, a section may carry at most 3000", n)
	}
}

func TestPostApproval_ChoicePromptAndNoChoiceAreBounded(t *testing.T) {
	c, _ := hygieneSlack(t)
	_, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
		IncidentID: "i", ActionID: "a", Namespace: "ns", Name: "p",
		FailureMode: strings.Repeat("B", 5000), Action: strings.Repeat("C", 5000),
		ChoicePrompt: strings.Repeat("D", 5000), NoChoice: true,
	})
	if err != nil {
		t.Fatalf("an over-long no-choice message must still post: %v", err)
	}
}

func TestPostApproval_StripsControlCharactersFromFailureMode(t *testing.T) {
	c, posts := hygieneSlack(t)
	_, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{
		IncidentID: "i", ActionID: "a", Namespace: "ns", Name: "p",
		FailureMode: "Crash\x00Loop\x1b[31m\nInjected: line", Action: "restart_pod",
	})
	if err != nil {
		t.Fatal(err)
	}
	text := posts()[0]["text"].(string)
	if strings.ContainsAny(text, "\x00\x1b") || strings.Contains(text, "\nInjected:") {
		t.Errorf("control characters or an injected line survived: %q", text)
	}
}

func TestPostNotification_EscapesAndBoundsEveryDynamicField(t *testing.T) {
	c, posts := hygieneSlack(t)
	_, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{
		IncidentID: "i", ActionID: "a", Namespace: "ns", Name: "p",
		FailureMode: hostileMention + strings.Repeat("A", 5000),
		ApprovedBy:  hostileMention + strings.Repeat("U", 5000),
		Outcome:     hostileMention + strings.Repeat("O", 5000),
		Action:      "restart_pod (note=" + strings.Repeat("P", 5000) + ")",
	})
	if err != nil {
		t.Fatal(err)
	}
	text := posts()[0]["text"].(string)
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<https://") {
		t.Errorf("raw mention or link reached Slack: %.400s", text)
	}
	if got := strings.Count(text, escapedMention); got != 3 {
		t.Errorf("want the escaped text for failure_mode, approved_by and outcome (3), got %d in %.400s", got, text)
	}
	if n := utf8.RuneCountInString(text); n > 3000 {
		t.Errorf("message is %d characters, want at most 3000", n)
	}
}

func TestReplacementText_SkippedSaysNothingRanAndNeverClaimsItIsRunning(t *testing.T) {
	for _, tc := range []struct {
		name, reason, want string
	}{
		{"disabled", slackapproval.SkippedDisabled,
			"Approved by alice, but not run: the action is switched off in Settings. Nothing was run."},
		{"corrupt", slackapproval.SkippedContextCorrupt,
			"Approved by alice, but not run: SAGE could not read the stored approval. Nothing was run; the incident needs a human."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newResponseServer(t)
			d := &fakeDecider{outcome: &slackapproval.DecisionOutcome{Kind: slackapproval.OutcomeSkipped, Decision: "approved", Reason: tc.reason}}
			rec := httptest.NewRecorder()
			clientFor(srv).InteractionHandler(d)(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", srv.URL+"/x")))
			replacement(t, srv.waitFor(t, 1)[0], tc.want)
			if strings.Contains(tc.want, "is running it") {
				t.Fatal("test bug")
			}
		})
	}
}

func TestReplacementText_EscapesTheUserName(t *testing.T) {
	srv := newResponseServer(t)
	rec := httptest.NewRecorder()
	clientFor(srv).InteractionHandler(&fakeDecider{})(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "<!channel>", srv.URL+"/x")))
	replacement(t, srv.waitFor(t, 1)[0], "Approved by &lt;!channel&gt;. SAGE is running it.")
}

// The route is public and reads the body before checking the signature.
func TestInteractionHandler_OversizedBodyIsRefusedAndNothingIsDecided(t *testing.T) {
	d := &fakeDecider{}
	body := interactionBody("approve", "action-1", "alice", "") + "&pad=" + strings.Repeat("x", 2<<20)
	rec := httptest.NewRecorder()

	newClient().InteractionHandler(d)(rec, signedRequest("signing-secret", body))

	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("an oversized body must get a 4xx, got %d", rec.Code)
	}
	if got := len(d.recorded()); got != 0 {
		t.Fatalf("nothing may be decided for an oversized body, got %d calls", got)
	}
}
