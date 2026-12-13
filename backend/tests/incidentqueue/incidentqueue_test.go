// backend/tests/incidentqueue/incidentqueue_test.go
package incidentqueue_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natstest "github.com/nats-io/nats-server/v2/test"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"sre-platform/backend/internal/correlate"
	"sre-platform/backend/internal/incidentqueue"
	"sre-platform/backend/internal/signal"
)

func startTestNATS(t *testing.T) string {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	var srv *natsserver.Server
	srv = natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

func TestClient_PublishPendingIncident_DeliversToConsumer(t *testing.T) {
	ctx := context.Background()
	url := startTestNATS(t)

	client, err := incidentqueue.NewClient(ctx, url, "")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	inc := correlate.Incident{
		Namespace: "default", Kind: "Pod", Name: "web-1", GroupKey: "default/Pod/web-1",
		Signals:   []signal.Signal{{Type: "CrashLoopBackOff", Severity: "warning", Raw: "Back-off restarting"}},
		FirstSeen: time.Now(), LastSeen: time.Now(),
	}
	if err := client.PublishPendingIncident(ctx, "incident-1", inc); err != nil {
		t.Fatalf("PublishPendingIncident: %v", err)
	}

	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("nats.Connect: %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream.New: %v", err)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, incidentqueue.StreamName, jetstream.ConsumerConfig{
		Durable: "test-consumer", AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("CreateOrUpdateConsumer: %v", err)
	}
	msgs, err := cons.Fetch(1, jetstream.FetchMaxWait(2*time.Second))
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	var got incidentqueue.PendingIncident
	count := 0
	for msg := range msgs.Messages() {
		count++
		if err := json.Unmarshal(msg.Data(), &got); err != nil {
			t.Fatalf("Unmarshal: %v", err)
		}
		msg.Ack()
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 message delivered, got %d", count)
	}
	if got.IncidentID != "incident-1" || got.Namespace != "default" || got.GroupKey != "default/Pod/web-1" {
		t.Fatalf("unexpected payload: %+v", got)
	}
	if len(got.Signals) != 1 || got.Signals[0].Type != "CrashLoopBackOff" {
		t.Fatalf("expected 1 CrashLoopBackOff signal in payload, got %+v", got.Signals)
	}
}

func TestNewClient_BoundsAnExistingStreamWithoutResettingItsConsumer(t *testing.T) {
	ctx := t.Context()
	url := startTestNATS(t)
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: incidentqueue.StreamName, Subjects: []string{incidentqueue.PendingSubject},
		Storage: jetstream.FileStorage,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: "ai-diagnosis-worker", AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.Publish(ctx, incidentqueue.PendingSubject, []byte("pending")); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		client, err := incidentqueue.NewClient(ctx, url, "")
		if err != nil {
			t.Fatal(err)
		}
		client.Close()
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	if cfg.Retention != jetstream.LimitsPolicy || cfg.MaxAge != 24*time.Hour ||
		cfg.MaxBytes != 512<<20 || cfg.Discard != jetstream.DiscardNew {
		t.Fatalf("unexpected retention configuration: %+v", cfg)
	}
	if info.State.Msgs != 1 || info.State.Consumers != 1 {
		t.Fatalf("applying limits lost the pending incident or its consumer: %+v", info.State)
	}
}

// startTokenNATS is a real server that, like the chart's NATS with natsToken
// set, refuses any client that does not present the shared token.
func startTokenNATS(t *testing.T, token string) string {
	t.Helper()
	opts := natstest.DefaultTestOptions
	opts.Port = -1
	opts.JetStream = true
	opts.StoreDir = t.TempDir()
	opts.Authorization = token
	srv := natstest.RunServer(&opts)
	t.Cleanup(srv.Shutdown)
	return srv.ClientURL()
}

func TestNewClient_PresentsTheTokenOnlyWhenOneIsConfigured(t *testing.T) {
	ctx := context.Background()
	const token = "shared-nats-token"

	t.Run("a server that requires a token accepts the client that has it", func(t *testing.T) {
		url := startTokenNATS(t, token)
		client, err := incidentqueue.NewClient(ctx, url, token)
		if err != nil {
			t.Fatalf("NewClient with the right token: %v", err)
		}
		defer client.Close()
		inc := correlate.Incident{Namespace: "default", Kind: "Pod", Name: "web-1", GroupKey: "default/Pod/web-1", FirstSeen: time.Now(), LastSeen: time.Now()}
		if err := client.PublishPendingIncident(ctx, "incident-1", inc); err != nil {
			t.Fatalf("publish over an authenticated connection: %v", err)
		}
	})

	t.Run("a server that requires a token refuses a client with none or the wrong one", func(t *testing.T) {
		url := startTokenNATS(t, token)
		for name, tok := range map[string]string{"none": "", "wrong": "not-the-token"} {
			client, err := incidentqueue.NewClient(ctx, url, tok)
			if err == nil {
				client.Close()
				t.Fatalf("NewClient with %s token connected to a server that requires %q", name, token)
			}
		}
	})

	t.Run("without a token it still connects to an open server (local dev)", func(t *testing.T) {
		client, err := incidentqueue.NewClient(ctx, startTestNATS(t), "")
		if err != nil {
			t.Fatalf("NewClient without a token against an open server: %v", err)
		}
		client.Close()
	})
}
