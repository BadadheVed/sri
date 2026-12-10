// backend/internal/slackapproval/slack.go
package slackapproval

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"sre-platform/backend/internal/store"
)

// maxRequestTimestampSkew is the maximum allowed difference between a Slack
// webhook request's timestamp and the current time. Slack recommends
// rejecting requests outside this window to prevent replay attacks:
// https://api.slack.com/authentication/verifying-requests-from-slack
const maxRequestTimestampSkew = 5 * time.Minute

type ApprovalRequest struct {
	IncidentID  string
	ActionID    string
	FailureMode string
	Action      string
	Namespace   string
	Name        string
}

type Client struct {
	// mu guards token, channel and signingSecret, which Update can replace
	// while requests are in flight. httpClient and APIBaseURL are set once
	// before the client is shared and are never written afterwards.
	mu            sync.RWMutex
	token         string
	channel       string
	signingSecret string
	httpClient    *http.Client
	APIBaseURL    string
}

func NewClient(token, channel, signingSecret string, httpClient *http.Client) *Client {
	return &Client{
		token: token, channel: channel, signingSecret: signingSecret,
		httpClient: httpClient, APIBaseURL: "https://slack.com/api",
	}
}

// Update swaps in credentials saved through Settings without a restart. An
// empty argument leaves that value as it is, so a partial update (only the
// channel changed, say) cannot blank the rest of the client.
func (c *Client) Update(token, channel, signingSecret string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != "" {
		c.token = token
	}
	if channel != "" {
		c.channel = channel
	}
	if signingSecret != "" {
		c.signingSecret = signingSecret
	}
}

type postMessageResponse struct {
	OK    bool   `json:"ok"`
	TS    string `json:"ts"`
	Error string `json:"error"`
}

func (c *Client) PostApproval(ctx context.Context, req ApprovalRequest) (string, error) {
	text := fmt.Sprintf(
		"Remediation approval needed\nIncident: %s/%s\nDiagnosis: %s\nProposed action: %s\nAction ID: %s",
		req.Namespace, req.Name, req.FailureMode, req.Action, req.ActionID,
	)
	// The buttons carry the action ID as their value; InteractionHandler reads
	// it back to find which remediation the click is about. Without them Slack
	// never calls the interactivity webhook and approval can't resume anything.
	blocks := []map[string]any{
		{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": text}},
		{"type": "actions", "block_id": "approval_" + req.ActionID, "elements": []map[string]any{
			{"type": "button", "action_id": "approve", "style": "primary", "value": req.ActionID,
				"text": map[string]string{"type": "plain_text", "text": "Approve"}},
			{"type": "button", "action_id": "deny", "style": "danger", "value": req.ActionID,
				"text": map[string]string{"type": "plain_text", "text": "Deny"}},
		}},
	}
	return c.postMessage(ctx, text, blocks)
}

// NotificationRequest describes a non-blocking, FYI-only Slack message —
// unlike ApprovalRequest, nothing waits on a human response to this one. It's
// posted after auto mode has already executed and verified a remediation, so
// there's a visible record even when no approval round-trip ever happens.
type NotificationRequest struct {
	IncidentID  string
	ActionID    string
	FailureMode string
	Action      string
	Namespace   string
	Name        string
	Outcome     string
	// ApprovedBy is the person who approved this run on Slack. Empty means
	// auto mode ran it with no approval step.
	ApprovedBy string
}

func (c *Client) PostNotification(ctx context.Context, req NotificationRequest) (string, error) {
	header := "SAGE auto-remediated an incident (no approval required)"
	if req.ApprovedBy != "" {
		header = fmt.Sprintf("SAGE ran an approved remediation (approved by %s)", req.ApprovedBy)
	}
	text := fmt.Sprintf(
		"%s\nIncident: %s/%s in %s\nDiagnosis: %s\nAction taken: %s\nOutcome: %s\nAction ID: %s",
		header, req.Namespace, req.Name, req.Namespace, req.FailureMode, req.Action, req.Outcome, req.ActionID,
	)
	return c.postMessage(ctx, text, nil)
}

// postMessage is the shared chat.postMessage call behind both PostApproval
// and PostNotification. text is always sent: it is the notification preview and
// the fallback for clients that can't render blocks. blocks may be nil.
func (c *Client) postMessage(ctx context.Context, text string, blocks []map[string]any) (string, error) {
	// Read both under one lock so a concurrent Update cannot pair the old
	// token with the new channel.
	c.mu.RLock()
	token, channel := c.token, c.channel
	c.mu.RUnlock()

	payload := map[string]any{"channel": channel, "text": text}
	if len(blocks) > 0 {
		payload["blocks"] = blocks
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIBaseURL+"/chat.postMessage", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed postMessageResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", err
	}
	if !parsed.OK {
		return "", fmt.Errorf("slack chat.postMessage failed: %s", parsed.Error)
	}
	return parsed.TS, nil
}

// VerifySignature implements Slack's request signing verification:
// https://api.slack.com/authentication/verifying-requests-from-slack
func (c *Client) VerifySignature(timestamp, signature string, body []byte) bool {
	c.mu.RLock()
	secret := c.signingSecret
	c.mu.RUnlock()

	base := fmt.Sprintf("v0:%s:%s", timestamp, string(body))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(base))
	expected := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signature))
}

// isTimestampFresh reports whether the given Slack request timestamp (Unix
// seconds, encoded as a string, per the X-Slack-Request-Timestamp header) is
// within maxRequestTimestampSkew of the current time. A stale or unparsable
// timestamp is treated as invalid; this guards against replay of a captured
// (signature, timestamp, body) tuple, since the signature alone never
// expires. See https://api.slack.com/authentication/verifying-requests-from-slack
func (c *Client) isTimestampFresh(timestamp string) bool {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	diff := time.Now().Unix() - ts
	if diff < 0 {
		diff = -diff
	}
	return time.Duration(diff)*time.Second <= maxRequestTimestampSkew
}

type interactionPayload struct {
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
	} `json:"actions"`
	User struct {
		Username string `json:"username"`
	} `json:"user"`
}

// decisionCallbackTimeout bounds how long a DecisionFunc may run: long enough
// for an approved remediation to execute and be verified.
const decisionCallbackTimeout = 2 * time.Minute

// DecisionFunc is told about each approve/deny decision after it has been
// recorded. It gets its own context, not the request's, because it runs after
// the HTTP response has been sent.
type DecisionFunc func(ctx context.Context, actionID, decidedBy, decision string)

// InteractionHandler returns an http.HandlerFunc for Slack's interactivity
// webhook. It verifies the request signature, then records the human's
// approve/deny decision against the given Store.
//
// Each non-nil onDecision is then called in a new goroutine with a context
// that times out after decisionCallbackTimeout, so the handler still answers
// within the 3 seconds Slack allows while the remediation runs. With none, the
// handler only records the decision.
func (c *Client) InteractionHandler(s store.Store, onDecision ...DecisionFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			slog.Warn("slack interaction: failed to read body", "error", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		timestamp := r.Header.Get("X-Slack-Request-Timestamp")
		signature := r.Header.Get("X-Slack-Signature")
		// Check timestamp freshness before the more expensive HMAC
		// comparison, and fail both cases identically so a caller can't
		// distinguish "stale timestamp" from "bad signature".
		if !c.isTimestampFresh(timestamp) || !c.VerifySignature(timestamp, signature, bodyBytes) {
			slog.Warn("slack interaction: rejected invalid signature or stale timestamp", "remote_addr", r.RemoteAddr)
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}

		form, err := url.ParseQuery(string(bodyBytes))
		if err != nil {
			slog.Warn("slack interaction: failed to parse form body", "error", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}

		var payload interactionPayload
		if err := json.Unmarshal([]byte(form.Get("payload")), &payload); err != nil {
			slog.Warn("slack interaction: failed to unmarshal payload", "error", err)
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		if len(payload.Actions) == 0 {
			slog.Warn("slack interaction: payload had no actions")
			http.Error(w, "no action in payload", http.StatusBadRequest)
			return
		}

		actionID := payload.Actions[0].Value
		decision := "denied"
		if payload.Actions[0].ActionID == "approve" {
			decision = "approved"
		}

		if err := s.RecordApprovalDecision(r.Context(), actionID, payload.User.Username, decision); err != nil {
			slog.Error("slack interaction: RecordApprovalDecision failed", "action_id", actionID, "error", err)
			http.Error(w, "failed to record decision", http.StatusInternalServerError)
			return
		}
		slog.Info("slack interaction: approval decision recorded", "action_id", actionID, "decision", decision, "user", payload.User.Username)

		for _, fn := range onDecision {
			if fn != nil {
				go runDecisionCallback(fn, actionID, payload.User.Username, decision)
			}
		}

		w.WriteHeader(http.StatusOK)
	}
}

// runDecisionCallback runs fn on its own bounded context. A panic is logged
// and contained: this goroutine is outside net/http's per-request recovery, so
// an escaped panic would take the whole backend down.
func runDecisionCallback(fn DecisionFunc, actionID, decidedBy, decision string) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("slack interaction: decision callback panicked", "action_id", actionID, "panic", r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), decisionCallbackTimeout)
	defer cancel()
	fn(ctx, actionID, decidedBy, decision)
}
