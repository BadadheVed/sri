package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/chat"
)

// Bounds on one conversation. ai/ checks the per-message ones again.
const (
	maxChatMessages     = 20
	maxChatContentChars = 4000
	maxChatTotalChars   = 20000
)

type chatRequest struct {
	Messages []chat.Message `json:"messages"`
}

type chatToolDTO struct {
	Name string `json:"name"`
}

// chatDTO carries tool NAMES only: what the AI asked the cluster, with the
// arguments it used, stays out of the browser.
type chatDTO struct {
	Reply     string        `json:"reply"`
	ToolCalls []chatToolDTO `json:"tool_calls"`
}

// handleChat answers one question about the cluster. It asks the ai/ service,
// which can only read cluster metadata; nothing here can change the cluster.
// The browser sends the whole conversation (nothing is stored), so the size
// limits are what bound the model's input.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if s.chat == nil {
		WriteError(w, http.StatusServiceUnavailable, "chat_disabled", "The cluster chat is not enabled on this server.")
		return
	}
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	var req chatRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	if msg := validateChat(req.Messages); msg != "" {
		WriteError(w, http.StatusBadRequest, "bad_request", msg)
		return
	}
	// After validation, so a malformed request does not spend the budget.
	if !s.allowWithMessage(w, s.chatUser, "user:"+u.ID, "You are asking too fast. Wait a minute and try again.") {
		return
	}

	reply, err := s.chat.Ask(r.Context(), chat.Request{Messages: req.Messages, User: u.ID})
	if err != nil {
		writeChatError(w, err)
		return
	}

	tools := make([]chatToolDTO, 0, len(reply.ToolCalls))
	names := make([]string, 0, len(reply.ToolCalls))
	for _, c := range reply.ToolCalls {
		tools = append(tools, chatToolDTO{Name: c.Name})
		names = append(names, c.Name)
	}
	// The question and the answer are never stored: only which tools ran and
	// how big the exchange was. The answer is already paid for, so a failed
	// audit write is logged, not turned into an error.
	err = s.store.WriteSystemAudit(r.Context(), u.ID, "chat_request", map[string]any{
		"tool_calls": names, "messages": len(req.Messages), "reply_chars": utf8.RuneCountInString(reply.Reply),
	})
	if err != nil {
		slog.Error("api: audit write failed", "event", "chat_request", "error", err)
	}
	WriteJSON(w, http.StatusOK, chatDTO{Reply: reply.Reply, ToolCalls: tools})
}

// validateChat returns what is wrong with a conversation, or "" if it is fine.
func validateChat(messages []chat.Message) string {
	switch {
	case len(messages) == 0:
		return "Send at least one message."
	case len(messages) > maxChatMessages:
		return "A conversation can have at most 20 messages."
	case messages[len(messages)-1].Role != "user":
		return "The last message must be yours."
	}
	total := 0
	for _, m := range messages {
		if m.Role != "user" && m.Role != "assistant" {
			return `Each message needs a role of "user" or "assistant".`
		}
		n := utf8.RuneCountInString(m.Content)
		if strings.TrimSpace(m.Content) == "" {
			return "A message cannot be empty."
		}
		if n > maxChatContentChars {
			return "A message can have at most 4000 characters."
		}
		total += n
	}
	if total > maxChatTotalChars {
		return "A conversation can have at most 20000 characters in all."
	}
	return ""
}

// writeChatError maps what went wrong to a status and a code the page can act
// on. Messages are fixed text: an error from the transport can carry
// addresses.
func writeChatError(w http.ResponseWriter, err error) {
	var re *chat.ReplyError
	switch {
	case errors.Is(err, chat.ErrUnavailable):
		WriteError(w, http.StatusServiceUnavailable, "chat_unavailable", "The AI service is not reachable right now. Try again in a moment.")
	case errors.Is(err, chat.ErrTimeout), errors.As(err, &re) && re.Code == "timeout":
		WriteError(w, http.StatusGatewayTimeout, "chat_timeout", "The answer took too long. Try a narrower question.")
	case errors.As(err, &re) && re.Code == "tools_disabled":
		WriteError(w, http.StatusConflict, "tools_disabled", "An admin needs to switch on the cluster tools in Settings -> Permissions.")
	case errors.As(err, &re) && re.Code == "model_unavailable":
		WriteError(w, http.StatusBadGateway, "model_unavailable", "The AI model could not be reached. An admin can check the model settings.")
	default:
		slog.Error("api: chat failed", "error", err)
		WriteError(w, http.StatusBadGateway, "chat_failed", "The chat could not answer this time. Try again.")
	}
}
