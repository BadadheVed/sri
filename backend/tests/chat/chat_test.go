package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"

	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/incidentqueue"
)

// startNATS runs a real in-process server with JetStream on, the way the
// deployment has it, so the incident stream exists next to the chat subject.
func startNATS(t *testing.T) string {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

func connect(t *testing.T, url string) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// respond plays the ai/ service: it answers every request on the chat subject
// in the queue group with the given body, after delay, and records each request.
func respond(t *testing.T, nc *nats.Conn, body string, delay time.Duration) chan []byte {
	t.Helper()
	got := make(chan []byte, 10)
	_, err := nc.QueueSubscribe(chat.Subject, chat.Queue, func(m *nats.Msg) {
		got <- m.Data
		time.Sleep(delay)
		_ = m.Respond([]byte(body))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return got
}

var request = chat.Request{
	Messages: []chat.Message{{Role: "user", Content: "What is the state of my cluster?"}},
	User:     "user-1",
}

func TestTheSubjectAndQueueGroupAreTheContractWithTheAIService(t *testing.T) {
	if chat.Subject != "sage.chat.request" || chat.Queue != "ai-chat" {
		t.Fatalf("subject %q queue %q", chat.Subject, chat.Queue)
	}
	if chat.Timeout != 60*time.Second {
		t.Fatalf("timeout %v", chat.Timeout)
	}
}

func TestAsk_SendsTheRequestJSONAndReturnsTheReplyAndToolCalls(t *testing.T) {
	url := startNATS(t)
	got := respond(t, connect(t, url), `{"reply":"3 nodes ready","tool_calls":[{"name":"cluster_overview","args":{}},{"name":"list_pods","args":{"namespace":"shop"}}],"error":null}`, 0)
	client := chat.NewNATS(connect(t, url), chat.Timeout)

	reply, err := client.Ask(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Reply != "3 nodes ready" || len(reply.ToolCalls) != 2 || reply.ToolCalls[0].Name != "cluster_overview" || reply.ToolCalls[1].Name != "list_pods" {
		t.Fatalf("reply = %+v", reply)
	}
	var sent map[string]any
	if err := json.Unmarshal(<-got, &sent); err != nil {
		t.Fatal(err)
	}
	msgs, _ := sent["messages"].([]any)
	if sent["user"] != "user-1" || len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" || msgs[0].(map[string]any)["content"] != "What is the state of my cluster?" {
		t.Fatalf("sent %v", sent)
	}
}

func TestAsk_WorksThroughTheConnectionTheIncidentQueueOwns(t *testing.T) {
	// main.go reuses the incident publisher's connection; the JetStream stream
	// on sage.incidents.pending must not swallow the chat subject (a stream
	// that did would answer the request with its own acknowledgement).
	url := startNATS(t)
	publisher, err := incidentqueue.NewClient(context.Background(), url, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	respond(t, connect(t, url), `{"reply":"ok","tool_calls":[],"error":null}`, 0)

	reply, err := chat.NewNATS(publisher.Conn(), chat.Timeout).Ask(context.Background(), request)
	if err != nil || reply.Reply != "ok" {
		t.Fatalf("reply %+v, err %v", reply, err)
	}
}

func TestAsk_WorksOverATokenProtectedServerThroughTheQueueConnection(t *testing.T) {
	// With natsToken set the chart's NATS refuses anonymous clients. The chat
	// shares the incident queue's connection, so the token that connection
	// presents is what lets the request through; an anonymous client (any other
	// pod) is refused outright.
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	opts.Authorization = "shared-nats-token"
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	url := srv.ClientURL()

	if anon, err := nats.Connect(url); err == nil {
		anon.Close()
		t.Fatal("an anonymous client connected to a token-protected server")
	}

	publisher, err := incidentqueue.NewClient(context.Background(), url, "shared-nats-token")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	ai, err := nats.Connect(url, nats.Token("shared-nats-token"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ai.Close)
	respond(t, ai, `{"reply":"ok","tool_calls":[],"error":null}`, 0)

	reply, err := chat.NewNATS(publisher.Conn(), chat.Timeout).Ask(context.Background(), request)
	if err != nil || reply.Reply != "ok" {
		t.Fatalf("reply %+v, err %v", reply, err)
	}
}

func TestAsk_NoOneListeningIsErrUnavailable(t *testing.T) {
	client := chat.NewNATS(connect(t, startNATS(t)), chat.Timeout)

	_, err := client.Ask(context.Background(), request)

	if !errors.Is(err, chat.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestAsk_ASlowAnswerIsErrTimeout(t *testing.T) {
	url := startNATS(t)
	respond(t, connect(t, url), `{"reply":"late","tool_calls":[],"error":null}`, 500*time.Millisecond)
	client := chat.NewNATS(connect(t, url), 50*time.Millisecond)

	start := time.Now()
	_, err := client.Ask(context.Background(), request)

	if !errors.Is(err, chat.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Fatalf("waited %v for a 50 ms timeout", time.Since(start))
	}
}

func TestAsk_ACallerDeadlineIsErrTimeoutToo(t *testing.T) {
	url := startNATS(t)
	respond(t, connect(t, url), `{"reply":"late","tool_calls":[],"error":null}`, 500*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := chat.NewNATS(connect(t, url), chat.Timeout).Ask(ctx, request)

	if !errors.Is(err, chat.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
}

func TestAsk_ACancelledCallerIsNotReportedAsATimeoutOrAnOutage(t *testing.T) {
	url := startNATS(t)
	respond(t, connect(t, url), `{"reply":"late","tool_calls":[],"error":null}`, 500*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)

	_, err := chat.NewNATS(connect(t, url), chat.Timeout).Ask(ctx, request)

	if err == nil || errors.Is(err, chat.ErrTimeout) || errors.Is(err, chat.ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestAsk_ACodeInTheReplyIsAReplyError(t *testing.T) {
	for _, code := range []string{"tools_disabled", "model_unavailable", "timeout", "bad_request", "internal", "something_new"} {
		url := startNATS(t)
		respond(t, connect(t, url), `{"reply":"","tool_calls":[],"error":"`+code+`"}`, 0)

		_, err := chat.NewNATS(connect(t, url), chat.Timeout).Ask(context.Background(), request)

		var re *chat.ReplyError
		if !errors.As(err, &re) || re.Code != code {
			t.Errorf("code %q: err = %v", code, err)
		}
		if errors.Is(err, chat.ErrTimeout) || errors.Is(err, chat.ErrUnavailable) {
			t.Errorf("code %q was mapped to a transport error: %v", code, err)
		}
	}
}

func TestAsk_AReplyThatIsNotTheContractIsAnErrorNotAnEmptyAnswer(t *testing.T) {
	for _, body := range []string{`not json`, `[]`, ``, `{"tool_calls":[]}`, `{"reply":"","tool_calls":[],"error":null}`} {
		url := startNATS(t)
		respond(t, connect(t, url), body, 0)

		reply, err := chat.NewNATS(connect(t, url), chat.Timeout).Ask(context.Background(), request)

		if err == nil {
			t.Errorf("body %q was accepted: %+v", body, reply)
		}
		if errors.Is(err, chat.ErrUnavailable) || errors.Is(err, chat.ErrTimeout) {
			t.Errorf("body %q: wrong class of error %v", body, err)
		}
	}
}

func TestReplyError_Message(t *testing.T) {
	if got := (&chat.ReplyError{Code: "tools_disabled"}).Error(); got != "chat: the AI service answered with error tools_disabled" {
		t.Fatal(got)
	}
}

func TestAsk_AClosedConnectionIsErrUnavailable(t *testing.T) {
	nc := connect(t, startNATS(t))
	nc.Close()

	_, err := chat.NewNATS(nc, chat.Timeout).Ask(context.Background(), request)

	if !errors.Is(err, chat.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}
