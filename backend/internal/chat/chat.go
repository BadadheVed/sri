// Package chat is the backend's side of the cluster chat: one question goes to
// the ai/ service over NATS and its answer comes back. The chat is read-only
// by construction, not by policy: nothing here, and nothing ai/ answers with,
// can start a remediation. It is NATS core request-reply, not JetStream, so
// there is no redelivery and nothing is stored.
package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
)

// Subject and Queue must match ai/ai/chat.py (CHAT_SUBJECT, CHAT_QUEUE): this
// and that file are the two ends of one contract. The incident stream only
// captures sage.incidents.pending, so this subject stays plain request-reply.
const (
	Subject = "sage.chat.request"
	Queue   = "ai-chat"
	// Timeout is how long one question may take, tool calls included.
	Timeout = 60 * time.Second
)

// Message is one turn of the conversation; Role is "user" or "assistant".
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is the whole conversation so far plus who is asking (a user id).
type Request struct {
	Messages []Message `json:"messages"`
	User     string    `json:"user"`
}

// ToolCall is one read tool the AI used. The arguments it passed are not kept.
type ToolCall struct {
	Name string `json:"name"`
}

type Reply struct {
	Reply     string     `json:"reply"`
	ToolCalls []ToolCall `json:"tool_calls"`
}

// Client asks the AI one question. A nil Client means chat is switched off.
type Client interface {
	Ask(ctx context.Context, req Request) (Reply, error)
}

var (
	// ErrUnavailable: nobody is listening (ai/ is down or has chat off).
	ErrUnavailable = errors.New("chat: the AI service is not listening")
	// ErrTimeout: no answer within the time allowed.
	ErrTimeout = errors.New("chat: no answer in time")
)

// ReplyError is an error code ai/ answered with: bad_request, tools_disabled,
// model_unavailable, timeout or internal.
type ReplyError struct{ Code string }

func (e *ReplyError) Error() string {
	return "chat: the AI service answered with error " + e.Code
}

// NATS asks over a NATS connection.
type NATS struct {
	nc      *nats.Conn
	timeout time.Duration
}

func NewNATS(nc *nats.Conn, timeout time.Duration) *NATS {
	return &NATS{nc: nc, timeout: timeout}
}

type wireReply struct {
	Reply     string     `json:"reply"`
	ToolCalls []ToolCall `json:"tool_calls"`
	Error     *string    `json:"error"`
}

func (c *NATS) Ask(ctx context.Context, req Request) (Reply, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return Reply{}, fmt.Errorf("chat: encoding the request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	msg, err := c.nc.RequestWithContext(ctx, Subject, data)
	switch {
	case errors.Is(err, nats.ErrNoResponders), errors.Is(err, nats.ErrConnectionClosed), errors.Is(err, nats.ErrDisconnected):
		return Reply{}, ErrUnavailable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
		return Reply{}, ErrTimeout
	case err != nil:
		return Reply{}, fmt.Errorf("chat: request: %w", err)
	}
	var wire wireReply
	if err := json.Unmarshal(msg.Data, &wire); err != nil {
		return Reply{}, errors.New("chat: the AI service sent a reply that is not valid JSON")
	}
	if wire.Error != nil && *wire.Error != "" {
		return Reply{}, &ReplyError{Code: *wire.Error}
	}
	if wire.Reply == "" {
		return Reply{}, errors.New("chat: the AI service sent an empty reply")
	}
	return Reply{Reply: wire.Reply, ToolCalls: wire.ToolCalls}, nil
}
