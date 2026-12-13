// backend/internal/slackapproval/slack.go
package slackapproval

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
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
	// Choices, when not empty, are offered in a dropdown (ChooseActionID)
	// before the buttons; the approver must pick one before Approve counts
	// (set_image_pull_secret's pull secret names). At most MaxChoices, each
	// at most MaxChoiceValueLen bytes.
	Choices []string
	// ChoicePrompt is a short sentence added to the message: what to pick, or
	// with NoChoice why there is nothing to pick.
	ChoicePrompt string
	// NoChoice means the action needs a choice and there is none: the message
	// is posted with no button at all, so nothing can be approved.
	NoChoice bool
}

// ChooseActionID is the action_id of the approval dropdown. Changing it in
// Slack fires an interaction that InteractionHandler acknowledges and ignores;
// its value is read from the Approve click's state.
const ChooseActionID = "choose_pull_secret"

// Slack's limits on a static_select: 100 options, an option value of 150
// characters and an option text of 75.
const (
	MaxChoices        = 100
	MaxChoiceValueLen = 150
	maxOptionTextLen  = 75
)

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
	// responseHost is the one host a click's response_url may point at. Set
	// once, before the client is shared (see SetResponseHost).
	responseHost string
}

func NewClient(token, channel, signingSecret string, httpClient *http.Client) *Client {
	return &Client{
		token: token, channel: channel, signingSecret: signingSecret,
		httpClient: httpClient, APIBaseURL: "https://slack.com/api",
		responseHost: slackResponseHost,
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
	// FailureMode is model text and Action/ChoicePrompt arrive already escaped
	// by their callers (so they are only cut, never escaped twice).
	text := fmt.Sprintf(
		"Remediation approval needed\nIncident: %s/%s\nDiagnosis: %s\nProposed action: %s\nAction ID: %s",
		req.Namespace, req.Name, cleanField(req.FailureMode, maxFailureModeRunes), cutEscaped(req.Action, maxActionRunes), req.ActionID,
	)
	if req.ChoicePrompt != "" {
		text += "\n" + cutEscaped(req.ChoicePrompt, maxChoicePromptRunes)
	}
	if req.NoChoice {
		// Nothing to choose, so nothing to approve: no buttons at all.
		text += "\nNothing will run from this message."
		text = fitSection(text)
		blocks := []map[string]any{{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": text}}}
		return c.postMessage(ctx, text, blocks)
	}
	text = fitSection(text)
	// The buttons carry the action ID as their value; InteractionHandler reads
	// it back to find which remediation the click is about. Without them Slack
	// never calls the interactivity webhook and approval can't resume anything.
	var elements []map[string]any
	if len(req.Choices) > 0 {
		options := make([]map[string]any, 0, len(req.Choices))
		for _, name := range req.Choices {
			options = append(options, map[string]any{
				"text":  map[string]string{"type": "plain_text", "text": truncateRunes(name, maxOptionTextLen)},
				"value": name,
			})
		}
		elements = append(elements, map[string]any{
			"type": "static_select", "action_id": ChooseActionID,
			"placeholder": map[string]string{"type": "plain_text", "text": "Pick the pull secret"},
			"options":     options,
		})
	}
	elements = append(elements,
		map[string]any{"type": "button", "action_id": "approve", "style": "primary", "value": req.ActionID,
			"text": map[string]string{"type": "plain_text", "text": "Approve"}},
		map[string]any{"type": "button", "action_id": "deny", "style": "danger", "value": req.ActionID,
			"text": map[string]string{"type": "plain_text", "text": "Deny"}},
	)
	blocks := []map[string]any{
		{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": text}},
		{"type": "actions", "block_id": "approval_" + req.ActionID, "elements": elements},
	}
	return c.postMessage(ctx, text, blocks)
}

// EscapeMrkdwn escapes the three characters Slack treats as control syntax in
// mrkdwn text (links, mentions, entities): & < >, in that order so the result
// is not escaped twice. Text built from values that are not DNS-safe (error
// messages, say) goes through it before it is posted.
func EscapeMrkdwn(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// truncateRunes cuts s to at most n characters, the last one "…" when cut.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Limits on what one Slack message carries of model- or user-derived text. A
// section block over 3000 characters is refused by Slack, which would make an
// approval unpostable, so every field is cut well below that and the finished
// section is cut once more as a last guard.
const (
	maxFailureModeRunes  = 200
	maxApprovedByRunes   = 80
	maxOutcomeRunes      = 80
	maxActionRunes       = 1500
	maxChoicePromptRunes = 800
	maxSectionRunes      = 2900
)

// cleanField makes one untrusted value safe for mrkdwn text: control
// characters dropped, cut to n characters, then escaped (so the escape
// entities are never cut in half).
func cleanField(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return EscapeMrkdwn(truncateRunes(s, n))
}

// cutEscaped cuts text that is already escaped to n characters without
// leaving half an entity (&amp; &lt; &gt;) at the end.
func cutEscaped(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n-1])
	if i := strings.LastIndex(cut, "&"); i >= 0 && !strings.Contains(cut[i:], ";") {
		cut = cut[:i]
	}
	return cut + "…"
}

// fitSection keeps a finished section's text under Slack's limit.
func fitSection(text string) string {
	return cutEscaped(text, maxSectionRunes)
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
	// Target is the object the action changed when it is not the incident's
	// own object: for suspend_cronjob, the CronJob that owns the failed Job.
	// Set only once the change was sent; any note with it carries the
	// unsuspend command.
	Target string
}

// OutcomeContained is the outcome of an action that stopped the damage
// without fixing the cause (suspend_cronjob): the incident stays open.
const OutcomeContained = "contained"

func (c *Client) PostNotification(ctx context.Context, req NotificationRequest) (string, error) {
	header := "SAGE auto-remediated an incident (no approval required)"
	actionLabel := "Action taken"
	if req.Outcome == "unverified" {
		header = "SAGE could not confirm a remediation outcome"
		actionLabel = "Action"
	} else if req.ApprovedBy != "" {
		header = "SAGE ran an approved remediation"
	}
	if req.ApprovedBy != "" {
		header += fmt.Sprintf(" (approved by %s)", cleanField(req.ApprovedBy, maxApprovedByRunes))
	}
	// Action arrives already escaped by its callers, so it is only cut.
	text := fmt.Sprintf(
		"%s\nIncident: %s/%s in %s\nDiagnosis: %s\n%s: %s\nOutcome: %s\nAction ID: %s",
		header, req.Namespace, req.Name, req.Namespace, cleanField(req.FailureMode, maxFailureModeRunes), actionLabel, cutEscaped(req.Action, maxActionRunes),
		cleanField(req.Outcome, maxOutcomeRunes), req.ActionID,
	)
	switch {
	case req.Outcome == OutcomeContained:
		text += fmt.Sprintf("\nThe CronJob %s was suspended, so it starts no new Jobs: the failure is contained but NOT fixed. "+
			"Fix the cause, then unsuspend it yourself (SAGE has no unsuspend action): %s",
			req.Target, unsuspendCommand(req.Target, req.Namespace))
	case req.Target != "":
		// The suspend patch ran but its result is not confirmed (the read-back
		// failed or said otherwise): the CronJob may still be suspended.
		text += fmt.Sprintf("\nThe CronJob %s may be suspended and then starts no new Jobs. "+
			"Once the cause is fixed, unsuspend it yourself (SAGE has no unsuspend action): %s",
			req.Target, unsuspendCommand(req.Target, req.Namespace))
	}
	return c.postMessage(ctx, fitSection(text), nil)
}

func unsuspendCommand(cronJob, namespace string) string {
	return fmt.Sprintf(`kubectl patch cronjob %s -n %s -p '{"spec":{"suspend":false}}'`, cronJob, namespace)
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
		BlockID  string `json:"block_id"`
		Value    string `json:"value"`
	} `json:"actions"`
	// State holds the current value of every input in the message, keyed by
	// block_id then action_id: the dropdown's choice arrives here with the
	// Approve click.
	State struct {
		Values map[string]map[string]struct {
			SelectedOption *struct {
				Value string `json:"value"`
			} `json:"selected_option"`
		} `json:"values"`
	} `json:"state"`
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	// ResponseURL is the one-time URL Slack offers for replacing the message the
	// button was on. It is only used if ResponseURLAllowed accepts it.
	ResponseURL string `json:"response_url"`
}

// DecisionOutcome is what a Decider reports back for one click. Kind is one of
// "decided", "already_decided", "expired", "not_found", "choice_required",
// "choice_invalid", "skipped" or "error".
type DecisionOutcome struct {
	Kind     string
	Decision string // what THIS click asked: "approved" or "denied"
	By       string // already_decided: who decided first
	First    string // already_decided: what they decided
	Reason   string // skipped: SkippedDisabled or SkippedContextCorrupt
}

// The DecisionOutcome.Kind values.
const (
	OutcomeDecided        = "decided"
	OutcomeAlreadyDecided = "already_decided"
	OutcomeExpired        = "expired"
	OutcomeNotFound       = "not_found"
	OutcomeError          = "error"
	// The approval needs a choice from its dropdown and the Approve click
	// carried none, or one the message never offered. Nothing was claimed: the
	// approval is still pending and its buttons stay.
	OutcomeChoiceRequired = "choice_required"
	OutcomeChoiceInvalid  = "choice_invalid"
	// The approval won but SAGE then refused to run the action (it was switched
	// off in Settings since the request, or the stored context is unreadable).
	// Reason says which. Nothing ran and the action is recorded as not executed.
	OutcomeSkipped = "skipped"
)

// The DecisionOutcome.Reason values of an OutcomeSkipped.
const (
	SkippedDisabled       = "disabled"
	SkippedContextCorrupt = "context_corrupt"
)

// Decider settles one approve/deny click. Exactly one click per approval may
// win; the others come back as already_decided, expired or not_found. chosen is
// the dropdown's value sent with an Approve click ("" when none, and always ""
// for Deny). The reconciler is the production implementation.
type Decider interface {
	Decide(ctx context.Context, actionID, decidedBy, decision, chosen string) DecisionOutcome
}

// slackResponseHost is where Slack's response_url values point.
const slackResponseHost = "hooks.slack.com"

// maxInteractionBodyBytes bounds a Slack interaction request body.
const maxInteractionBodyBytes = 1 << 20

// replacementTimeout bounds the call that replaces the clicked message.
const replacementTimeout = 5 * time.Second

// SetResponseHost changes the one host a response_url may point at (default
// hooks.slack.com). It exists so a test can let an httptest server stand in for
// Slack; the scheme must still be https. Call it before the client is shared.
func (c *Client) SetResponseHost(host string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.responseHost = host
}

// ResponseURLAllowed reports whether raw is a URL this client will POST a
// replacement to: https, no credentials, and a host that is exactly
// hooks.slack.com (no port, no look-alike). Anything else is ignored, so a
// forged payload field can never make the backend call an arbitrary address.
func (c *Client) ResponseURLAllowed(raw string) bool {
	_, ok := c.allowedResponseURL(raw)
	return ok
}

func (c *Client) allowedResponseURL(raw string) (*url.URL, bool) {
	c.mu.RLock()
	host := c.responseHost
	c.mu.RUnlock()
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Host, host) {
		return nil, false
	}
	return u, true
}

// InteractionHandler returns an http.HandlerFunc for Slack's interactivity
// webhook. It verifies the request signature (before parsing anything), asks d
// to settle the click, answers within the 3 seconds Slack allows and then
// replaces the original message, buttons and all, with what happened.
//
// d is called with the request's context: it is one quick store round trip, and
// an approved remediation runs in the Decider's own goroutine, not here. Only a
// store failure is a 500, and then the message is left alone so the person can
// click again. With a nil d nothing could record or run the decision, so the
// handler says so (503) once the signature checks out.
func (c *Client) InteractionHandler(d Decider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Public route, read before the signature is checked: bounded.
		r.Body = http.MaxBytesReader(w, r.Body, maxInteractionBodyBytes)
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				slog.Warn("slack interaction: body too large", "limit", maxInteractionBodyBytes)
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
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
		clicked := payload.Actions[0]
		if clicked.ActionID != "approve" && clicked.ActionID != "deny" {
			// A dropdown change (or any other element) is not a decision:
			// acknowledged, and nothing is claimed or replaced.
			w.WriteHeader(http.StatusOK)
			return
		}
		if d == nil {
			slog.Error("slack interaction: no approval decider is wired, the click was not recorded")
			http.Error(w, "approvals are not available", http.StatusServiceUnavailable)
			return
		}

		actionID := clicked.Value
		decision, chosen := "denied", ""
		if clicked.ActionID == "approve" {
			decision = "approved"
			if sel := payload.State.Values[clicked.BlockID][ChooseActionID].SelectedOption; sel != nil {
				chosen = sel.Value
			}
		}

		outcome := d.Decide(r.Context(), actionID, payload.User.Username, decision, chosen)
		slog.Info("slack interaction: approval click settled", "action_id", actionID, "decision", decision, "user", payload.User.Username, "outcome", outcome.Kind)
		if outcome.Kind == OutcomeError {
			http.Error(w, "failed to record decision", http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
		if outcome.Kind == OutcomeChoiceRequired || outcome.Kind == OutcomeChoiceInvalid {
			// Still pending: keep the message and its buttons, tell only the clicker.
			c.respond(payload.ResponseURL, choiceReplyText, false)
			return
		}
		if text := replacementText(outcome, payload.User.Username); text != "" {
			c.replaceOriginal(payload.ResponseURL, text)
		}
	}
}

// replacementText is the plain sentence that replaces the buttons. Empty means
// there is nothing to say (an unknown outcome kind).
//
// The names in it come from Slack (a username) and the store, so they are
// escaped and cut like every other dynamic text.
func replacementText(o DecisionOutcome, user string) string {
	user = cleanField(user, maxApprovedByRunes)
	switch o.Kind {
	case OutcomeDecided:
		if o.Decision == "approved" {
			return "Approved by " + user + ". SAGE is running it."
		}
		return "Denied by " + user + "."
	case OutcomeSkipped:
		if o.Reason == SkippedDisabled {
			return "Approved by " + user + ", but not run: the action is switched off in Settings. Nothing was run."
		}
		return "Approved by " + user + ", but not run: SAGE could not read the stored approval. Nothing was run; the incident needs a human."
	case OutcomeAlreadyDecided:
		return "Already " + cleanField(o.First, maxOutcomeRunes) + " by " + cleanField(o.By, maxApprovedByRunes) + " (your click was ignored)."
	case OutcomeExpired:
		return "This approval expired. Nothing was run."
	case OutcomeNotFound:
		return "SAGE no longer has this approval. Nothing was run."
	}
	return ""
}

// choiceReplyText answers an Approve click that needs a dropdown choice first.
const choiceReplyText = "Pick a pull secret from the list first, then click Approve. Nothing was run."

// replaceOriginal starts the call that swaps the clicked message for text, in a
// goroutine so the handler's answer never waits on it. It is best effort: the
// decision is already settled, so a failure here is only logged.
func (c *Client) replaceOriginal(rawURL, text string) {
	c.respond(rawURL, text, true)
}

// respond posts text to the click's response_url in the background: with
// replace, as the button-free replacement of the message; without, as a reply
// only the clicker sees (the message and its buttons stay).
func (c *Client) respond(rawURL, text string, replace bool) {
	if rawURL == "" {
		return
	}
	u, ok := c.allowedResponseURL(rawURL)
	if !ok {
		// The path of a real response_url is a secret, so only its origin is logged.
		slog.Warn("slack interaction: response_url ignored, it is not https://"+slackResponseHost, "scheme", schemeOf(rawURL), "host", hostOf(rawURL))
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), replacementTimeout)
		defer cancel()
		// plain_text, so a name that looks like <!channel> is shown, not obeyed.
		msg := map[string]any{
			"replace_original": replace,
			"text":             text,
			"blocks": []map[string]any{
				{"type": "section", "text": map[string]any{"type": "plain_text", "text": text, "emoji": false}},
			},
		}
		if !replace {
			msg["response_type"] = "ephemeral"
		}
		body, err := json.Marshal(msg)
		if err != nil {
			slog.Error("slack interaction: encoding the replacement failed", "error", err)
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(string(body)))
		if err != nil {
			slog.Error("slack interaction: building the replacement failed", "host", u.Host, "error", withoutURL(err))
			return
		}
		req.Header.Set("Content-Type", "application/json")

		// A redirect would carry the POST to a host this client never vetted.
		noRedirects := *c.httpClient
		noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := noRedirects.Do(req)
		if err != nil {
			slog.Warn("slack interaction: replacing the message failed", "host", u.Host, "error", withoutURL(err))
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			slog.Warn("slack interaction: Slack refused the replacement", "host", u.Host, "status", resp.StatusCode)
		}
	}()
}

// withoutURL drops the URL from an error of a response_url request: a
// *url.Error's text is `Post "<full url>": <cause>`, and the path of a
// response_url is a secret. Only the inner cause is kept.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// schemeOf and hostOf describe a URL for a log line without its path or query.
func schemeOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Scheme
	}
	return "(unparsable)"
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return "(unparsable)"
}
