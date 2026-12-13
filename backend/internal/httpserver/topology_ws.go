// backend/internal/httpserver/topology_ws.go
package httpserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"sre-platform/backend/internal/topology"
)

// TicketRedeemer spends a single-use ticket and says which user it was minted
// for (satisfied by *wsticket.Store). A typed-nil *wsticket.Store must not be
// passed: leave the field unset instead.
type TicketRedeemer interface {
	Redeem(ticket string) (userID string, ok bool)
}

// TopologyWSOptions tunes the /ws/topology connection lifecycle and how it
// authenticates. Zero fields take the defaults below.
type TopologyWSOptions struct {
	// Tickets, when set, lets a request authenticate with ?ticket= (single
	// use, minted by POST /api/topology/ticket) in addition to the legacy
	// ?token=.
	Tickets TicketRedeemer
	// AllowedOrigins are browser origins accepted besides the request's own
	// host (the ALLOWED_ORIGINS setting). A request with no Origin header is
	// not a browser and is accepted.
	AllowedOrigins []string

	// WriteTimeout bounds every write; a client that cannot accept a frame
	// within it is considered stuck and disconnected.
	WriteTimeout time.Duration
	// PongWait is how long the server waits for any client traffic (a pong
	// or a message) before giving up on the connection.
	PongWait time.Duration
	// PingPeriod is how often the server pings; must be < PongWait.
	PingPeriod time.Duration
	// ReadLimit caps the size of one client message in bytes.
	ReadLimit int64
	// SyncWait bounds how long a new connection waits for the node
	// provider's informer caches to sync before its namespaces frame is
	// sent (so it is not a blank list during startup). If the wait times
	// out the frame is sent anyway and the hub pushes the real list on a
	// later tick once it changes.
	SyncWait time.Duration
}

const (
	defaultTopologyWriteTimeout = 10 * time.Second
	defaultTopologyPongWait     = 60 * time.Second
	defaultTopologyPingPeriod   = 54 * time.Second
	defaultTopologyReadLimit    = 64 * 1024
	defaultTopologySyncWait     = 10 * time.Second
)

func (o TopologyWSOptions) withDefaults() TopologyWSOptions {
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = defaultTopologyWriteTimeout
	}
	if o.PongWait <= 0 {
		o.PongWait = defaultTopologyPongWait
	}
	if o.PingPeriod <= 0 || o.PingPeriod >= o.PongWait {
		o.PingPeriod = o.PongWait * 9 / 10
	}
	if o.ReadLimit <= 0 {
		o.ReadLimit = defaultTopologyReadLimit
	}
	if o.SyncWait <= 0 {
		o.SyncWait = defaultTopologySyncWait
	}
	return o
}

type topologyWSHandler struct {
	hub      *topology.Hub
	token    string
	opts     TopologyWSOptions
	allowed  map[string]bool
	upgrader websocket.Upgrader
}

// NewTopologyWSHandler serves the topology stream, authenticating the
// ?token= query parameter against token (see router.go for why a query
// parameter rather than a header).
func NewTopologyWSHandler(hub *topology.Hub, token string) http.Handler {
	return NewTopologyWSHandlerWithOptions(hub, token, TopologyWSOptions{})
}

// NewTopologyWSHandlerWithOptions is NewTopologyWSHandler with tunable
// timeouts (used by tests).
func NewTopologyWSHandlerWithOptions(hub *topology.Hub, token string, opts TopologyWSOptions) http.Handler {
	h := &topologyWSHandler{hub: hub, token: token, opts: opts.withDefaults(), allowed: map[string]bool{}}
	for _, o := range opts.AllowedOrigins {
		h.allowed[normalizeOrigin(o)] = true
	}
	// The upgrader re-checks the origin itself, so the policy holds even if
	// ServeHTTP is changed to upgrade earlier.
	h.upgrader = websocket.Upgrader{CheckOrigin: h.originOK}
	return h
}

func normalizeOrigin(o string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/"))
}

// originOK implements the WebSocket origin policy. Browsers always send
// Origin on a WebSocket handshake, and a page on another site can open a
// socket to us with the visitor's network position, so a browser request must
// come from our own host or an allowlisted origin. A request without Origin
// is a script, curl or a test, which can send any header anyway.
func (h *topologyWSHandler) originOK(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if origin == "null" {
		return false
	}
	if h.allowed[normalizeOrigin(origin)] {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// authenticated spends a ticket or compares the legacy token. Neither value is
// ever logged.
func (h *topologyWSHandler) authenticated(r *http.Request) bool {
	q := r.URL.Query()
	if ticket := q.Get("ticket"); ticket != "" && h.opts.Tickets != nil {
		if _, ok := h.opts.Tickets.Redeem(ticket); ok {
			return true
		}
	}
	return tokenOK(q.Get("token"), h.token)
}

// tokenOK compares in constant time. An unconfigured (empty) expected token
// never authenticates anything.
func tokenOK(presented, expected string) bool {
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) == 1
}

type topologyClientMessage struct {
	Type       string   `json:"type"`
	Namespaces []string `json:"namespaces"`
}

func (h *topologyWSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Origin first: a request from a foreign page must not spend a ticket,
	// and must be refused whatever it presents.
	if !h.originOK(r) {
		slog.Warn("topology ws: rejected request from a disallowed origin", "remote_addr", r.RemoteAddr, "origin", r.Header.Get("Origin"))
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if !h.authenticated(r) {
		slog.Warn("topology ws: rejected request with missing or invalid credentials", "remote_addr", r.RemoteAddr)
		http.Error(w, "missing or invalid ticket or token", http.StatusUnauthorized)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.Warn("topology ws: upgrade failed", "remote_addr", r.RemoteAddr, "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.opts.SyncWait)
	synced := h.hub.WaitProviderSynced(ctx)
	cancel()
	if !synced {
		slog.Warn("topology ws: node provider not synced yet, sending current namespaces", "waited", h.opts.SyncWait.String())
	}
	c := h.hub.Register()
	go h.writeLoop(conn, c)
	h.readLoop(conn, c)
}

// shutdown unregisters c (closing its frame channel, which stops the
// writer) and closes the socket, unblocking whichever loop is still in
// I/O. Safe to call from both loops.
func (h *topologyWSHandler) shutdown(conn *websocket.Conn, c *topology.Client) {
	h.hub.Unregister(c)
	conn.Close()
}

// writeLoop is the connection's only data writer (gorilla's one-writer
// rule); pings go through WriteControl, which is concurrency-safe.
func (h *topologyWSHandler) writeLoop(conn *websocket.Conn, c *topology.Client) {
	ticker := time.NewTicker(h.opts.PingPeriod)
	defer ticker.Stop()
	defer h.shutdown(conn, c)
	for {
		select {
		case b, ok := <-c.Frames():
			if !ok {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(h.opts.WriteTimeout))
			if err := conn.WriteMessage(websocket.TextMessage, b); err != nil {
				slog.Warn("topology ws: write failed, disconnecting client", "error", err)
				return
			}
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(h.opts.WriteTimeout)); err != nil {
				return
			}
		}
	}
}

// closeWith sends a close frame with code and reason (best effort).
func (h *topologyWSHandler) closeWith(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(h.opts.WriteTimeout))
}

func (h *topologyWSHandler) readLoop(conn *websocket.Conn, c *topology.Client) {
	defer h.shutdown(conn, c)
	conn.SetReadLimit(h.opts.ReadLimit)
	extend := func() { conn.SetReadDeadline(time.Now().Add(h.opts.PongWait)) }
	extend()
	conn.SetPongHandler(func(string) error { extend(); return nil })
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return // disconnect, deadline, or read limit (gorilla already sent 1009)
		}
		extend()
		var msg topologyClientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			h.closeWith(conn, websocket.CloseInvalidFramePayloadData, "invalid JSON")
			return
		}
		if msg.Type != "subscribe" {
			slog.Debug("topology ws: ignoring unknown message type", "type", msg.Type)
			continue
		}
		if err := h.hub.Subscribe(c, msg.Namespaces); err != nil {
			if errors.Is(err, topology.ErrTooManyNamespaces) {
				h.closeWith(conn, websocket.ClosePolicyViolation, "too many namespaces")
			}
			return
		}
	}
}
