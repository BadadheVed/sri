// backend/tests/slackapproval/slack_update_test.go
package slackapproval_test

import (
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
	"sre-platform/backend/internal/store"
)

// recordingSlack captures the Authorization header and channel of every
// chat.postMessage call so tests can assert which credentials were live.
type recordingSlack struct {
	mu       sync.Mutex
	auths    []string
	channels []string
}

func (r *recordingSlack) handler(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	channel, _ := parsed["channel"].(string)
	r.mu.Lock()
	r.auths = append(r.auths, req.Header.Get("Authorization"))
	r.channels = append(r.channels, channel)
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"ok":true,"ts":"1700000000.000300"}`))
}

func (r *recordingSlack) last() (auth, channel string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.auths[len(r.auths)-1], r.channels[len(r.channels)-1]
}

func interactionRequest(t *testing.T, secret, actionID string) *http.Request {
	t.Helper()
	payload := url.Values{}
	payload.Set("payload", `{"actions":[{"action_id":"approve","value":"`+actionID+`"}],"user":{"username":"alice"}}`)
	body := payload.Encode()
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	req := httptest.NewRequest(http.MethodPost, "/slack/interactions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signSlackRequest(secret, timestamp, body))
	return req
}

func TestUpdate_SwapsTokenChannelAndSecretForSubsequentCalls(t *testing.T) {
	rec := &recordingSlack{}
	server := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer server.Close()

	c := slackapproval.NewClient("xoxb-old", "#old", "old-secret", server.Client())
	c.APIBaseURL = server.URL
	memStore := store.NewMemoryStore()

	c.Update("xoxb-new", "#new", "new-secret")

	if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{ActionID: "a"}); err != nil {
		t.Fatalf("PostApproval: %v", err)
	}
	if auth, channel := rec.last(); auth != "Bearer xoxb-new" || channel != "#new" {
		t.Errorf("PostApproval used stale credentials: auth=%q channel=%q", auth, channel)
	}
	if _, err := c.PostNotification(t.Context(), slackapproval.NotificationRequest{ActionID: "a"}); err != nil {
		t.Fatalf("PostNotification: %v", err)
	}
	if auth, channel := rec.last(); auth != "Bearer xoxb-new" || channel != "#new" {
		t.Errorf("PostNotification used stale credentials: auth=%q channel=%q", auth, channel)
	}

	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")

	handler := c.InteractionHandler(memStore)

	oldSigned := httptest.NewRecorder()
	handler(oldSigned, interactionRequest(t, "old-secret", actionID))
	if oldSigned.Code != http.StatusUnauthorized {
		t.Errorf("signature from the replaced secret must be rejected, got %d", oldSigned.Code)
	}
	if memStore.Actions[actionID].Status == "approved" {
		t.Fatal("request signed with the replaced secret must not record a decision")
	}

	newSigned := httptest.NewRecorder()
	handler(newSigned, interactionRequest(t, "new-secret", actionID))
	if newSigned.Code != http.StatusOK {
		t.Fatalf("signature from the new secret must verify, got %d: %s", newSigned.Code, newSigned.Body.String())
	}
	if memStore.Actions[actionID].Status != "approved" {
		t.Errorf("expected approved after valid new-secret request, got %q", memStore.Actions[actionID].Status)
	}
}

// A partial update from Settings (say, only the channel changed) must not
// blank the other credentials: empty means "leave unchanged".
func TestUpdate_EmptyArgumentsLeaveExistingValuesUnchanged(t *testing.T) {
	rec := &recordingSlack{}
	server := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer server.Close()

	c := slackapproval.NewClient("xoxb-old", "#old", "old-secret", server.Client())
	c.APIBaseURL = server.URL
	memStore := store.NewMemoryStore()

	c.Update("", "", "")
	if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{ActionID: "a"}); err != nil {
		t.Fatalf("PostApproval: %v", err)
	}
	if auth, channel := rec.last(); auth != "Bearer xoxb-old" || channel != "#old" {
		t.Errorf("all-empty Update changed token/channel: auth=%q channel=%q", auth, channel)
	}

	c.Update("", "#only-channel", "")
	if _, err := c.PostApproval(t.Context(), slackapproval.ApprovalRequest{ActionID: "a"}); err != nil {
		t.Fatalf("PostApproval: %v", err)
	}
	if auth, channel := rec.last(); auth != "Bearer xoxb-old" || channel != "#only-channel" {
		t.Errorf("channel-only Update: want token kept and channel changed, got auth=%q channel=%q", auth, channel)
	}

	incidentID, _ := memStore.CreatePendingIncident(t.Context(), "default", "Pod", "web-1", time.Now(), time.Now())
	actionID, _ := memStore.CreateRemediationAction(t.Context(), incidentID, "restart_pod", true, "manual_mode")
	w := httptest.NewRecorder()
	c.InteractionHandler(memStore)(w, interactionRequest(t, "old-secret", actionID))
	if w.Code != http.StatusOK {
		t.Errorf("signing secret must survive an Update that left it empty, got %d", w.Code)
	}
}

// Run under -race: Update must be safe against in-flight posts and
// interaction verification.
func TestUpdate_ConcurrentWithPostAndInteractionHandler(t *testing.T) {
	rec := &recordingSlack{}
	server := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer server.Close()

	c := slackapproval.NewClient("xoxb-0", "#c0", "secret-0", server.Client())
	c.APIBaseURL = server.URL
	memStore := store.NewMemoryStore()
	handler := c.InteractionHandler(memStore)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				c.Update("xoxb-"+strconv.Itoa(j), "#c"+strconv.Itoa(j), "secret-"+strconv.Itoa(j))
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = c.PostApproval(t.Context(), slackapproval.ApprovalRequest{ActionID: "a"})
				_, _ = c.PostNotification(t.Context(), slackapproval.NotificationRequest{ActionID: "a"})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				// Signature outcome is irrelevant here; only the race matters.
				handler(httptest.NewRecorder(), interactionRequest(t, "secret-"+strconv.Itoa(j), "missing"))
			}
		}()
	}
	wg.Wait()
}
