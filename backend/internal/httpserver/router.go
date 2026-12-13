// backend/internal/httpserver/router.go
package httpserver

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/mcpauth"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/topology"
)

type routerOpts struct {
	api http.Handler

	topologyTickets TicketRedeemer
	topologyOrigins []string

	runtimeConfig      http.Handler
	runtimeConfigToken string

	approvalDecider slackapproval.Decider
}

// RouterOption adds an optional route group to NewRouter. Options exist so
// the many positional call sites do not grow another parameter per feature.
type RouterOption func(*routerOpts)

// WithAPI mounts the product API (sessions, clusters, settings, ...) at /api.
// The handler owns its own authentication: NewRouter adds none around it.
func WithAPI(h http.Handler) RouterOption {
	return func(o *routerOpts) { o.api = h }
}

// WithTopologyTickets lets /ws/topology authenticate with single-use tickets
// (?ticket=, minted by POST /api/topology/ticket) and sets the browser
// origins it accepts besides its own host. With it the route is registered
// even when TOPOLOGY_WS_TOKEN is empty; the legacy ?token= still works when a
// token is configured. tickets must not be a typed-nil pointer.
func WithTopologyTickets(tickets TicketRedeemer, allowedOrigins []string) RouterOption {
	return func(o *routerOpts) {
		o.topologyTickets = tickets
		o.topologyOrigins = allowedOrigins
	}
}

// WithRuntimeConfig mounts h at GET /internal/runtime-config, guarded ONLY by
// token (RUNTIME_CONFIG_TOKEN). That token is separate from the diagnosis
// callback token on purpose: the response carries decrypted LLM credentials,
// so holding one /internal token must not open the other route. An empty
// token or nil handler leaves the route unregistered (404) rather than
// accepting an empty bearer.
func WithRuntimeConfig(h http.Handler, token string) RouterOption {
	return func(o *routerOpts) {
		o.runtimeConfig = h
		o.runtimeConfigToken = token
	}
}

// WithApprovalDecider has /slack/interactions hand every Approve/Deny click to
// d. The reconciler goes here: its Decide settles the click against the durable
// approval and, for the one winning Approve, runs the action. Without it the
// route still verifies the signature but then answers 503, since nothing could
// record or run the decision.
func WithApprovalDecider(d slackapproval.Decider) RouterOption {
	return func(o *routerOpts) { o.approvalDecider = d }
}

// NewRouter builds backend/'s entire HTTP surface, grouped by prefix, so
// main.go never defines a route directly. New route groups attach here.
//
// The store parameter is no longer used: approvals are decided through the
// Decider (WithApprovalDecider), not by writing to the store from here. It stays
// so the many call sites do not change.
func NewRouter(slackClient *slackapproval.Client, _ store.Store, diagnosisReceiver DiagnosisReceiver, diagnosisCallbackToken string, metricsHub *MetricsHub, mcpReadonlyToken string, topologyHub *topology.Hub, topologyWSToken string, opts ...RouterOption) http.Handler {
	var o routerOpts
	for _, opt := range opts {
		opt(&o)
	}
	r := chi.NewRouter()

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	r.Route("/slack", func(r chi.Router) {
		r.Post("/interactions", slackClient.InteractionHandler(o.approvalDecider))
	})

	// /internal is called by ai/ only, never by an external client — bearer
	// token checked the same way mcp-execute-server checks its own, an
	// independent layer rather than trusting network placement alone.
	//
	// Each route carries its own token rather than the group sharing one, so
	// the diagnosis-callback token cannot read runtime-config (which holds
	// decrypted credentials) and the runtime-config token cannot post a
	// diagnosis.
	r.Route("/internal", func(r chi.Router) {
		r.With(func(next http.Handler) http.Handler {
			return mcpauth.RequireBearerToken(diagnosisCallbackToken, next)
		}).Post("/incidents/{id}/diagnosis", diagnosisHandler(diagnosisReceiver))

		if o.runtimeConfig != nil && o.runtimeConfigToken != "" {
			r.With(func(next http.Handler) http.Handler {
				return mcpauth.RequireBearerToken(o.runtimeConfigToken, next)
			}).Method(http.MethodGet, "/runtime-config", o.runtimeConfig)
		}
	})

	// /ws/metrics streams live per-route latency (p50/p95/p99) and
	// requests/sec, gated by the same MCPReadonlyToken already used for
	// read-only MCP access — reused deliberately (same "read-only
	// observability" trust tier) rather than minting a new token.
	//
	// Scope boundary, deliberate: a browser's native WebSocket API cannot
	// set a custom Authorization header on the upgrade handshake, so this
	// endpoint is only reachable today by header-capable clients
	// (service-to-service callers, test clients, or a future frontend-side
	// proxy that holds the token server-side). Solving browser-side token
	// delivery is frontend-consumption work, out of scope here.
	r.Route("/ws", func(r chi.Router) {
		r.With(func(next http.Handler) http.Handler {
			return mcpauth.RequireBearerToken(mcpReadonlyToken, next)
		}).Get("/metrics", metricsHub.ServeWS)

		// /ws/topology streams the live service graph for the namespaces a
		// client subscribes to. It sits OUTSIDE the bearer middleware and
		// instead authenticates ?token= against its own TOPOLOGY_WS_TOKEN
		// (constant-time compare, 401 before any upgrade) — deliberately
		// not MCPReadonlyToken, because this token is handed to a browser
		// and must be rotatable/revocable without touching MCP access.
		// With no token and no ticket store the route is not registered at all
		// (404); main logs that at startup.
		//
		// Browsers cannot set an Authorization header on a WebSocket
		// handshake, so a long-lived token in the query string would leak into
		// access logs, proxies and history. Browsers therefore use a
		// short-lived, single-use ticket minted by an authenticated HTTP
		// endpoint (see WithTopologyTickets); the token stays for scripts and
		// is DEV-ONLY for browsers.
		if topologyHub != nil && (topologyWSToken != "" || o.topologyTickets != nil) {
			r.Method(http.MethodGet, "/topology", NewTopologyWSHandlerWithOptions(topologyHub, topologyWSToken, TopologyWSOptions{
				Tickets:        o.topologyTickets,
				AllowedOrigins: o.topologyOrigins,
			}))
		}
	})

	if o.api != nil {
		r.Mount("/api", o.api)
	}

	return r
}
