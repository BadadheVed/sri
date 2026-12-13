// backend/tests/slackapproval/slack_log_test.go
package slackapproval_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/slackapproval"
)

// lockedBuffer is a bytes.Buffer safe for the replacement goroutine to write
// while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A response_url carries Slack's secret in its path. When the POST to it fails
// (Slack down, a timeout), the log line may name the host, never the path or
// the query: Go's *url.Error text would print the whole URL.
func TestInteractionHandler_FailedReplacementLogsOnlyTheHost(t *testing.T) {
	logs := &lockedBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dead := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	host := dead.Listener.Addr().String()
	c := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", dead.Client())
	c.SetResponseHost(host)
	responseURL := dead.URL + "/actions/T1/2/s3cr3tpath?token=q-secret"
	dead.Close() // every POST to it now fails

	rec := httptest.NewRecorder()
	c.InteractionHandler(&fakeDecider{})(rec, signedRequest("signing-secret", interactionBody("approve", "action-1", "alice", responseURL)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logs.String(), "replacing the message failed") {
		if time.Now().After(deadline) {
			t.Fatalf("no log line for the failed replacement; logs:\n%s", logs.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	out := logs.String()
	if !strings.Contains(out, host) {
		t.Errorf("the log must name the host %q; logs:\n%s", host, out)
	}
	for _, secret := range []string{"s3cr3tpath", "/actions/T1/2", "token=", "q-secret"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log leaks %q from the response_url; logs:\n%s", secret, out)
		}
	}
}
