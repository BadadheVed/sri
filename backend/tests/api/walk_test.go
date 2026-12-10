package api_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

// authAllowlist is every route that may answer without a session. The agent
// heartbeat authenticates with a bearer token instead of a cookie; the two
// OAuth routes are the browser navigations that sign a person in.
var authAllowlist = map[string]bool{
	"GET /auth/providers":                 true,
	"POST /auth/signup":                   true,
	"POST /auth/login":                    true,
	"POST /agent/v1/heartbeat":            true,
	"GET /auth/oauth/{provider}/start":    true,
	"GET /auth/oauth/{provider}/callback": true,
}

// registerProbeRoutes adds routes the way B4 will: reads and writes through
// Protected, an admin-only route behind RequireRole, one with a path
// parameter, and a nested route group.
func registerProbeRoutes(srv *api.Server) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }
	srv.Protected(func(r chi.Router) {
		r.Get("/probe/items", ok)
		r.Post("/probe/items", ok)
		r.Get("/probe/items/{id}", ok)
		r.Delete("/probe/items/{id}", ok)
		r.Route("/probe/nested", func(r chi.Router) {
			r.Get("/deep", ok)
		})
		r.With(auth.RequireRole(store.RoleAdmin)).Post("/probe/admin", ok)
		r.With(auth.RequireRole(store.RoleAdmin)).Delete("/probe/admin/{id}", ok)
	})
	srv.Public(func(r chi.Router) {
		r.Get("/probe/open", ok)
	})
}

func TestDefaultDeny_EveryRouteOutsideTheAllowlistNeedsASession(t *testing.T) {
	e := newEnv(t, nil, registerProbeRoutes)

	routes := walkRoutes(t, e.h)
	seen := map[string]bool{}
	for _, rt := range routes {
		seen[rt.String()] = true
	}
	// The walk must actually see both the routes this task registers and the
	// probes, or "every route is denied" would be vacuously true.
	for _, want := range []string{
		"GET /auth/providers", "POST /auth/signup", "POST /auth/login", "POST /auth/logout", "GET /auth/me",
		"GET /probe/items", "POST /probe/items", "GET /probe/items/{id}", "DELETE /probe/items/{id}",
		"GET /probe/nested/deep", "POST /probe/admin", "DELETE /probe/admin/{id}", "GET /probe/open",
	} {
		if !seen[want] {
			t.Errorf("walk did not find %s (found %v)", want, routes)
		}
	}

	// The probe's deliberately public route must be listed explicitly, which
	// is exactly what a reviewer sees when a route is opened up.
	allow := map[string]bool{"GET /probe/open": true}
	for k := range authAllowlist {
		allow[k] = true
	}
	assertDefaultDeny(t, e.h, e.cookieName(), allow)

	// And the allowlist is not hiding a route that wrongly demands a session:
	// the public probe answers without one.
	if w := e.do("GET", "/probe/open", nil); w.Code != http.StatusNoContent {
		t.Fatalf("public route = %d", w.Code)
	}
}

func TestDefaultDeny_ViewerCannotReachAdminRoutes(t *testing.T) {
	e := newEnv(t, nil, registerProbeRoutes)
	e.seedUser("viewer@example.com", store.RoleViewer)
	e.seedUser("admin@example.com", store.RoleAdmin)
	viewer := e.loginAs("viewer@example.com")
	admin := e.loginAs("admin@example.com")

	adminRoutes := []walkedRoute{
		{"POST", "/probe/admin", "/probe/admin"},
		{"DELETE", "/probe/admin/{id}", "/probe/admin/x"},
	}
	assertForbiddenForCookie(t, e.h, viewer, adminRoutes)

	for _, rt := range adminRoutes {
		if w := e.do(rt.Method, rt.Path, nil, withCookie(admin)); w.Code != http.StatusNoContent {
			t.Errorf("admin on %s: %d %s", rt, w.Code, w.Body)
		}
	}
	// A viewer still reaches ordinary protected routes.
	if w := e.do("GET", "/probe/items", nil, withCookie(viewer)); w.Code != http.StatusNoContent {
		t.Errorf("viewer on a read route: %d", w.Code)
	}
}

// A signed-in caller still faces the CSRF check on every unsafe method of a
// Protected route; a missing Origin is refused before the handler runs.
func TestProtectedRoutes_EnforceCSRFOriginForSignedInCallers(t *testing.T) {
	e := newEnv(t, nil, registerProbeRoutes)
	e.seedUser("viewer@example.com", store.RoleViewer)
	c := e.loginAs("viewer@example.com")

	for _, tc := range []struct{ method, path string }{
		{"POST", "/probe/items"}, {"DELETE", "/probe/items/1"},
	} {
		w := e.do(tc.method, tc.path, nil, withCookie(c), withOrigin(""))
		if w.Code != http.StatusForbidden || errorCode(t, w) != "csrf_rejected" {
			t.Errorf("%s %s without Origin: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
		w = e.do(tc.method, tc.path, nil, withCookie(c), withOrigin("https://evil.example"))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s from a foreign Origin: %d", tc.method, tc.path, w.Code)
		}
		w = e.do(tc.method, tc.path, nil, withCookie(c))
		if w.Code != http.StatusNoContent {
			t.Errorf("%s %s from the app origin: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	// A JSON body is required on writes that carry one.
	w := e.do("POST", "/probe/items", `a=b`, withCookie(c), withHeader("Content-Type", "application/x-www-form-urlencoded"))
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("form post to a protected route: %d", w.Code)
	}
	// Safe methods need no Origin.
	if w := e.do("GET", "/probe/items", nil, withCookie(c), withOrigin("")); w.Code != http.StatusNoContent {
		t.Errorf("GET without Origin: %d", w.Code)
	}
}

// If the same method and path is registered both ways, the protected
// registration wins, so an accidental duplicate can only tighten access.
func TestDefaultDeny_ProtectedWinsOverPublicOnTheSameRoute(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }
	e := newEnv(t, nil, func(srv *api.Server) {
		srv.Public(func(r chi.Router) { r.Get("/probe/dup", ok) })
		srv.Protected(func(r chi.Router) { r.Get("/probe/dup", ok) })
	})
	if w := e.do("GET", "/probe/dup", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate public+protected route answered %d without a session", w.Code)
	}
}

// Registering after Handler() would silently drop the route; fail loudly at
// boot instead.
func TestServer_RegisteringAfterHandlerPanics(t *testing.T) {
	e := newEnv(t, nil, nil)
	for name, register := range map[string]func(){
		"Public":    func() { e.srv.Public(func(chi.Router) {}) },
		"Protected": func() { e.srv.Protected(func(chi.Router) {}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s after Handler() did not panic", name)
				}
			}()
			register()
		}()
	}
}

func TestServer_HandlerCanBeBuiltRepeatedly(t *testing.T) {
	e := newEnv(t, nil, registerProbeRoutes)
	again := e.srv.Handler()
	for _, h := range []http.Handler{e.h, again} {
		allow := map[string]bool{"GET /probe/open": true}
		for k := range authAllowlist {
			allow[k] = true
		}
		assertDefaultDeny(t, h, e.cookieName(), allow)
	}
}

func TestUnknownPathsAnswerWithTheErrorEnvelope(t *testing.T) {
	e := newEnv(t, nil, nil)
	w := e.do("GET", "/no/such/endpoint", nil)
	if w.Code != http.StatusNotFound || errorCode(t, w) != "not_found" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The API handler is built to be mounted at /api; prove the real router
// serves it there, cookies and Origin checks included, beside the other
// route groups.
func TestMountedAtApiInTheRealRouter(t *testing.T) {
	e := newEnv(t, nil, nil)
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	router := httpserver.NewRouter(slackClient, e.st, nil, "diagnosis-token", httpserver.NewMetricsHub(), "readonly-token", nil, "", httpserver.WithAPI(e.srv.Handler()))
	do := func(method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, newRequest(method, path, body, opts...))
		return w
	}

	if w := do("GET", "/api/auth/providers", nil); w.Code != http.StatusOK {
		t.Fatalf("providers: %d %s", w.Code, w.Body)
	}
	w := do("POST", "/api/auth/signup", map[string]string{"email": "a@example.com", "password": testPassword, "name": "A", "setup_token": testSetupToken})
	if w.Code != http.StatusCreated {
		t.Fatalf("signup: %d %s", w.Code, w.Body)
	}
	c := sessionCookie(t, w)
	if w := do("GET", "/api/auth/me", nil, withCookie(c)); w.Code != http.StatusOK {
		t.Fatalf("me: %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/auth/me", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("me without a cookie: %d", w.Code)
	}
	if w := do("POST", "/api/auth/logout", nil, withCookie(c), withOrigin("")); w.Code != http.StatusForbidden {
		t.Fatalf("logout without Origin: %d", w.Code)
	}
	if w := do("GET", "/api/nope", nil); w.Code != http.StatusNotFound || errorCode(t, w) != "not_found" {
		t.Fatalf("unknown /api path: %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/healthz", nil); w.Code != http.StatusOK {
		t.Fatalf("/healthz beside the API: %d", w.Code)
	}
	// The API is not reachable without its prefix.
	if w := do("GET", "/auth/providers", nil); w.Code != http.StatusNotFound {
		t.Fatalf("/auth/providers outside /api: %d", w.Code)
	}
}
