// backend/tests/httpserver/metrics_ws_test.go
package httpserver_test

import (
	"context"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"sre-platform/backend/internal/histogramquantile"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/metricsagg"
)

// waitForClientCount polls hub.ClientCount() until it matches want or
// 2s elapse — registration/unregistration happen asynchronously relative
// to Dial()/Close() returning on the client side, so a bare assertion
// right after Dial would be flaky.
func waitForClientCount(t *testing.T, hub *httpserver.MetricsHub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.ClientCount() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("ClientCount = %d after timeout, want %d", hub.ClientCount(), want)
}

func wsURL(server *httptest.Server) string {
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func TestMetricsHub_RegisterBroadcastUnregister_HappyPath(t *testing.T) {
	hub := httpserver.NewMetricsHub()
	server := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(server), nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()
	waitForClientCount(t, hub, 1)

	key := metricsagg.SeriesKey{Namespace: "prod", Service: "api", Route: "/a", Method: "GET"}
	hub.Publish(key, histogramquantile.Result{
		Quantiles:         map[float64]float64{0.5: 12.5},
		RequestsPerSecond: 3,
	})

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got map[string]any
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got["namespace"] != "prod" || got["route"] != "/a" {
		t.Errorf("got %+v, want namespace=prod route=/a", got)
	}
	if got["requests_per_second"] != 3.0 {
		t.Errorf("requests_per_second = %v, want 3", got["requests_per_second"])
	}
	quantiles, ok := got["quantiles"].(map[string]any)
	if !ok || quantiles["0.5"] != 12.5 {
		t.Errorf("quantiles = %+v, want {\"0.5\": 12.5}", got["quantiles"])
	}

	conn.Close()
	waitForClientCount(t, hub, 0)
}

func TestMetricsHub_OmitsUnavailableQuantilesAndKeepsSocketOpen(t *testing.T) {
	hub := httpserver.NewMetricsHub()
	server := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(server), nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()
	waitForClientCount(t, hub, 1)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))

	key := metricsagg.SeriesKey{Namespace: "prod", Service: "api", Route: "/a", Method: "GET"}
	hub.Publish(key, histogramquantile.Result{Quantiles: map[float64]float64{0.5: math.NaN(), 0.9: math.Inf(1)}})
	hub.Publish(key, histogramquantile.Result{Quantiles: map[float64]float64{0.5: 0.02}, RequestsPerSecond: 3})
	for i, want := range []float64{0, 3} {
		var got struct {
			Quantiles map[string]float64 `json:"quantiles"`
			Rate      float64            `json:"requests_per_second"`
		}
		if err := conn.ReadJSON(&got); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		if got.Rate != want || len(got.Quantiles) != i || (i > 0 && got.Quantiles["0.5"] != 0.02) {
			t.Errorf("frame %d = %+v", i, got)
		}
	}
}

func TestMetricsHub_DisconnectDetectedViaReadError(t *testing.T) {
	hub := httpserver.NewMetricsHub()
	server := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer server.Close()

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(server), nil)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	waitForClientCount(t, hub, 1)

	conn.Close() // client-initiated disconnect, no close handshake

	waitForClientCount(t, hub, 0)
}

// TestMetricsHub_SlowClientDoesNotBlockOthers uses TCP backpressure to fill
// the idle client's queue while the other client receives every broadcast.
func TestMetricsHub_SlowClientDoesNotBlockOthers(t *testing.T) {
	hub := httpserver.NewMetricsHub()
	server := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer server.Close()

	slow, _, err := websocket.DefaultDialer.Dial(wsURL(server), nil)
	if err != nil {
		t.Fatalf("Dial slow: %v", err)
	}
	defer slow.Close()
	// Shrink the slow client's TCP receive window so backpressure kicks in
	// after a handful of messages instead of requiring megabytes of
	// undrained data — a standard technique for deterministically forcing
	// a blocked write in a test. slow never calls ReadMessage in a loop
	// (deliberately), so nothing ever drains this connection.
	if tcpConn, ok := slow.UnderlyingConn().(*net.TCPConn); ok {
		_ = tcpConn.SetReadBuffer(1)
	}

	fast, _, err := websocket.DefaultDialer.Dial(wsURL(server), nil)
	if err != nil {
		t.Fatalf("Dial fast: %v", err)
	}
	defer fast.Close()

	fastReceived := make(chan struct{}, 1)
	go func() {
		for {
			if _, _, err := fast.ReadMessage(); err != nil {
				return
			}
			fastReceived <- struct{}{}
		}
	}()

	waitForClientCount(t, hub, 2)

	key := metricsagg.SeriesKey{Namespace: "prod", Service: "api", Route: "/a", Method: "GET"}
	// bigResult pads the message with a large Quantiles map (~1200 entries,
	// tens of KB once JSON-encoded) rather than relying on message COUNT
	// alone. A first attempt at 300, then 5000, small (~100 byte) messages
	// never actually triggered real TCP backpressure on macOS loopback —
	// SetReadBuffer(1) is only a request the OS is free to clamp upward,
	// and the kernel comfortably buffers a surprising amount of small
	// writes regardless. Large per-message payloads force genuine
	// backpressure within a handful of publishes instead of requiring an
	// enormous, slow message count to reach the same total byte volume.
	bigQuantiles := make(map[float64]float64, 1200)
	for i := 0; i < 1200; i++ {
		bigQuantiles[float64(i)+0.0001] = float64(i)
	}
	bigResult := histogramquantile.Result{Quantiles: bigQuantiles, RequestsPerSecond: 1}

	const publishes = 500
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < publishes; i++ {
			hub.Publish(key, bigResult)
			// Pace this fixture by fast-client delivery. The slow client's
			// queue fills while the fast client continues draining, regardless
			// of race-detector overhead on the WebSocket writer.
			select {
			case <-fastReceived:
			case <-ctx.Done():
				return
			}
		}
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the fast client did not receive every frame while the slow client was connected")
	}

	// The slow client should eventually be dropped by the hub once its
	// buffer fills. Some messages sent before the drop are already sitting
	// in the client's own OS receive buffer, so the first read (or several)
	// can still succeed — drain until an error surfaces (EOF/reset from the
	// server closing its side) or the deadline passes. A timeout error
	// means the deadline elapsed without ever seeing the connection close,
	// which is the actual failure case; any other error proves it closed.
	slow.SetReadDeadline(time.Now().Add(3 * time.Second))
	var readErr error
	for readErr == nil {
		_, _, readErr = slow.ReadMessage()
	}
	if netErr, ok := readErr.(net.Error); ok && netErr.Timeout() {
		t.Error("expected the slow client's connection to eventually be closed by the hub, but only timed out waiting")
	}
}
