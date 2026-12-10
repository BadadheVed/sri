// Package api is the product HTTP API mounted at /api. It owns the router
// shell: every route is registered through Public or Protected, and Protected
// is default-deny (a valid session plus the CSRF origin check, before any
// handler). Later tasks add their handlers through those two methods only.
package api

import (
	"net"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/chat"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/wsticket"
)

// Config is the part of the process settings the API needs.
type Config struct {
	// AllowSignup opens self-service sign-up (as viewer) once an admin exists.
	AllowSignup bool
	// SetupToken must accompany the very first sign-up. Empty means nobody
	// can create the first admin.
	SetupToken string
	// AllowedOrigins are the browser origins the CSRF check accepts.
	AllowedOrigins []string
	CookieSecure   bool
	// OAuth configures GitHub and Google sign-in. A provider that is not fully
	// configured is off: its routes answer 404 and /auth/providers says false.
	OAuth OAuthConfig
	// TrustedProxies are the peer ranges whose X-Forwarded-For the rate
	// limiters believe. Empty means loopback and private peers (auth.ClientIP).
	TrustedProxies []*net.IPNet
}

// OAuthProviderConfig is one provider's client registration.
type OAuthProviderConfig struct{ ClientID, ClientSecret string }

// OAuthConfig is the OAUTH_* part of the process settings. RedirectBase is the
// public base URL of the web app (the browser's origin, not the backend's):
// each provider's callback is <RedirectBase>/api/auth/oauth/<provider>/callback.
type OAuthConfig struct {
	RedirectBase   string
	GitHub, Google OAuthProviderConfig
}

type Deps struct {
	Store  store.Full
	Hasher *auth.Hasher
	// Now is the clock for sessions and rate limits; nil means time.Now.
	Now func() time.Time
	// Settings backs /settings/*. Nil answers those routes with 503
	// settings_unavailable rather than leaving them unregistered, so the
	// route table (and the default-deny test over it) never depends on wiring.
	Settings *settingsvc.Service
	// Tickets mints topology WebSocket tickets. Nil answers 503
	// topology_disabled.
	Tickets *wsticket.Store
	// Chat answers POST /chat. Nil answers 503 chat_disabled.
	Chat chat.Client
	// OAuthHTTP and OAuthURLs let tests point the OAuth flow at fake provider
	// servers; production leaves them nil (a client with a timeout and the
	// providers' real endpoints). OAuthURLs is keyed by provider name.
	OAuthHTTP *http.Client
	OAuthURLs map[string]auth.OAuthURLs
}

// Attempt budgets per 15 minutes. The window is long enough to make online
// guessing impractical and short enough that a typo-prone user recovers. The
// per-email budgets are tighter than the per-IP ones because one account is
// the target of a guessing attack, while many people can share an address
// (an office NAT).
const (
	limitWindow    = 15 * time.Minute
	loginPerIP     = 30
	loginPerEmail  = 10
	signupPerIP    = 10
	signupPerEmail = 5
	// oauthPerIP is shared by OAuth start and callback: a real sign-in spends
	// two, and every callback costs outbound calls to the provider.
	oauthPerIP = 60
)

// Budgets per minute for the machine and live-view endpoints. An agent beats
// about once a minute, so 30 a minute per token is generous; the per-address
// budget is what stops token guessing, and counts every attempt including
// bad ones.
const (
	shortWindow        = time.Minute
	heartbeatPerToken  = 30
	heartbeatPerIP     = 120
	topologyTicketUser = 30
	// chatPerUser bounds the model calls one person can cause: every question
	// can run several tool calls, so this is a cost control, not just spam.
	chatPerUser = 10
)

type Server struct {
	cfg      Config
	store    store.Full
	now      func() time.Time
	settings *settingsvc.Service
	tickets  *wsticket.Store
	chat     chat.Client
	hasher   *auth.Hasher
	sessions *auth.SessionManager
	csrf     func(http.Handler) http.Handler

	loginIP, loginEmail   *auth.Limiter
	signupIP, signupEmail *auth.Limiter
	oauthIP               *auth.Limiter
	oauth                 map[string]*auth.OAuthProvider // only the enabled ones

	heartbeatIP, heartbeatToken *auth.Limiter
	ticketUser                  *auth.Limiter
	chatUser                    *auth.Limiter

	public, protected []func(chi.Router)
	built             bool
}

func New(cfg Config, deps Deps) *Server {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	hasher := deps.Hasher
	if hasher == nil {
		hasher = auth.NewHasher(auth.DefaultCost)
	}
	s := &Server{
		cfg:         cfg,
		store:       deps.Store,
		now:         now,
		settings:    deps.Settings,
		tickets:     deps.Tickets,
		chat:        deps.Chat,
		hasher:      hasher,
		sessions:    auth.NewSessionManager(deps.Store, cfg.CookieSecure, now),
		csrf:        auth.CSRFOrigin(cfg.AllowedOrigins),
		loginIP:     auth.NewLimiter(loginPerIP, limitWindow, now),
		loginEmail:  auth.NewLimiter(loginPerEmail, limitWindow, now),
		signupIP:    auth.NewLimiter(signupPerIP, limitWindow, now),
		signupEmail: auth.NewLimiter(signupPerEmail, limitWindow, now),
		oauthIP:     auth.NewLimiter(oauthPerIP, limitWindow, now),
		oauth:       newOAuthProviders(cfg.OAuth, deps),

		heartbeatIP:    auth.NewLimiter(heartbeatPerIP, shortWindow, now),
		heartbeatToken: auth.NewLimiter(heartbeatPerToken, shortWindow, now),
		ticketUser:     auth.NewLimiter(topologyTicketUser, shortWindow, now),
		chatUser:       auth.NewLimiter(chatPerUser, shortWindow, now),
	}
	s.Public(s.registerPublicAuth)
	s.Protected(s.registerProtectedAuth)
	s.Public(s.registerPublicAgent)
	s.Protected(s.registerProtectedProduct)
	return s
}

// Public registers routes that need no session. Use it only for routes that
// authenticate some other way or are meant for anonymous callers; each one
// should be justified in the default-deny test's allowlist. fn runs when
// Handler is called and must add routes only.
func (s *Server) Public(fn func(chi.Router)) {
	s.mustNotBeBuilt("Public")
	s.public = append(s.public, fn)
}

// Protected registers routes behind a valid session and the CSRF origin
// check. A route added here cannot be reached anonymously: the session check
// is a middleware of the group, not something a handler has to remember.
// Handlers still enforce roles themselves with auth.RequireRole.
func (s *Server) Protected(fn func(chi.Router)) {
	s.mustNotBeBuilt("Protected")
	s.protected = append(s.protected, fn)
}

func (s *Server) mustNotBeBuilt(method string) {
	// Routes added after Handler would be silently missing; failing at boot
	// is better than a route that 404s in production.
	if s.built {
		panic("api: Server." + method + " called after Handler")
	}
}

// Handler returns the router to mount at /api. Public routes are registered
// first and Protected second, so if a method and path are ever registered
// both ways the protected one wins.
func (s *Server) Handler() chi.Router {
	s.built = true
	r := chi.NewRouter()
	r.Use(noStore)
	// Unmatched paths get the API's error envelope too, not chi's plain text.
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		WriteError(w, http.StatusNotFound, "not_found", "There is no such endpoint.")
	})
	r.Group(func(r chi.Router) {
		for _, fn := range s.public {
			fn(r)
		}
	})
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireSession(s.sessions), s.csrf)
		for _, fn := range s.protected {
			fn(r)
		}
	})
	return r
}

// registerProtectedProduct wires the signed-in product routes. Reads are open
// to every role; each write sits behind RequireRole(admin), which runs before
// the handler looks at the path or body.
func (s *Server) registerProtectedProduct(r chi.Router) {
	admin := r.With(auth.RequireRole(store.RoleAdmin))

	r.Get("/clusters", s.handleListClusters)
	r.Get("/clusters/{id}", s.handleGetCluster)
	admin.Post("/clusters", s.handleCreateCluster)
	admin.Post("/clusters/{id}/rotate-token", s.handleRotateClusterToken)
	admin.Delete("/clusters/{id}", s.handleDeleteCluster)

	r.Get("/incidents", s.handleListIncidents)
	r.Get("/incidents/{id}", s.handleGetIncident)
	r.Get("/overview", s.handleOverview)

	r.Get("/settings/remediation", s.handleGetRemediation)
	admin.Put("/settings/remediation", s.handlePutRemediation)
	r.Get("/settings/permissions", s.handleGetPermissions)
	admin.Put("/settings/permissions", s.handlePutPermissions)
	// Credentials are admin-only even to read: the status says which
	// integrations are configured and where from.
	admin.Get("/settings/credentials", s.handleGetCredentials)
	admin.Put("/settings/credentials", s.handlePutCredentials)

	r.Post("/topology/ticket", s.handleTopologyTicket)

	// Any signed-in user may ask: the chat only reads (metadata, not logs).
	r.Post("/chat", s.handleChat)
}

// clientIP is the rate-limit key for the request's caller.
func (s *Server) clientIP(r *http.Request) string {
	return auth.ClientIPTrusting(r, s.cfg.TrustedProxies)
}

// noStore keeps browsers and proxies from caching API responses, which carry
// per-user data and session state.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
