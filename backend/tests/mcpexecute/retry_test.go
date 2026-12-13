package mcpexecute_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"sre-platform/backend/internal/mcpexecute"
)

func TestClient_RestartRetriesOnlyRejectedToolPOST(t *testing.T) {
	for _, first := range []string{"missing session", "lost response", "missing after response start"} {
		t.Run(first, func(t *testing.T) {
			var calls, mutations, handshakes atomic.Int32
			reconnecting := make(chan struct{})
			releaseHandshake := make(chan struct{})
			release := sync.OnceFunc(func() { close(releaseHandshake) })
			defer release()
			backend := mcp.NewServer(&mcp.Implementation{Name: "executor-test", Version: "1"}, nil)
			mcp.AddTool(backend, &mcp.Tool{Name: "restart_pod"}, func(context.Context, *mcp.CallToolRequest, restartPodInput) (*mcp.CallToolResult, restartPodOutput, error) {
				mutations.Add(1)
				return nil, restartPodOutput{}, nil
			})
			mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return backend }, &mcp.StreamableHTTPOptions{JSONResponse: true})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && first == "missing after response start" {
					http.NotFound(w, r)
					return
				}
				if r.Method != http.MethodPost {
					mcpHandler.ServeHTTP(w, r)
					return
				}
				var body bytes.Buffer
				var req struct{ Method string }
				if err := json.NewDecoder(io.TeeReader(r.Body, &body)).Decode(&req); err != nil {
					t.Error(err)
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				r.Body = io.NopCloser(&body)
				if req.Method == "initialize" && handshakes.Add(1) == 2 && first == "missing session" {
					close(reconnecting)
					<-releaseHandshake
				}
				if req.Method != "tools/call" || calls.Add(1) != 1 {
					mcpHandler.ServeHTTP(w, r)
					return
				}
				switch first {
				case "missing session":
					http.NotFound(w, r)
				case "lost response":
					mcpHandler.ServeHTTP(httptest.NewRecorder(), r)
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				case "missing after response start":
					mcpHandler.ServeHTTP(httptest.NewRecorder(), r)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("id: lost-response\n\n"))
				}
			}))
			t.Cleanup(server.Close)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client, err := mcpexecute.NewClient(ctx, server.URL, "test-token")
			if err != nil {
				t.Fatal(err)
			}
			if first == "missing session" {
				firstDone := make(chan error, 1)
				go func() { firstDone <- client.RestartPod(ctx, "default", "first") }()
				select {
				case <-reconnecting:
				case <-ctx.Done():
					t.Fatal("missing session did not trigger a new handshake")
				}

				// The other call shares the handshake, but its own short deadline
				// still applies while the server has not finished connecting.
				waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
				waiting := make(chan error, 1)
				go func() { waiting <- client.RestartPod(waitCtx, "default", "waiting") }()
				select {
				case err := <-waiting:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("waiting caller returned %v, want deadline exceeded", err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("waiting caller did not honor its deadline")
				}
				release()
				err := <-firstDone
				if err != nil || calls.Load() != 2 || mutations.Load() != 1 || handshakes.Load() != 2 {
					t.Fatalf("explicit 404 = %v, POSTs = %d, mutations = %d, handshakes = %d", err, calls.Load(), mutations.Load(), handshakes.Load())
				}
				return
			}
			err = client.RestartPod(ctx, "default", "first")
			if !errors.Is(err, mcpexecute.ErrOutcomeUnconfirmed) || calls.Load() != 1 || mutations.Load() != 1 || handshakes.Load() != 1 {
				t.Fatalf("lost response = %v, POSTs = %d, mutations = %d, handshakes = %d", err, calls.Load(), mutations.Load(), handshakes.Load())
			}
			if err := client.RestartPod(ctx, "default", "next"); err != nil {
				t.Fatalf("next action did not recover: %v", err)
			}
			if calls.Load() != 2 || mutations.Load() != 2 || handshakes.Load() != 2 {
				t.Fatalf("next action POSTs = %d, mutations = %d, handshakes = %d", calls.Load(), mutations.Load(), handshakes.Load())
			}
		})
	}
}
