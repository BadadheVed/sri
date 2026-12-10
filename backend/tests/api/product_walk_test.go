package api_test

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
)

// productRoutes is every route the real Server serves. The walk below must
// find exactly these, so adding a route forces a decision here about who may
// call it.
var productRoutes = []string{
	"DELETE /clusters/{id}",
	"GET /auth/me",
	"GET /auth/oauth/{provider}/callback",
	"GET /auth/oauth/{provider}/start",
	"GET /auth/providers",
	"GET /clusters",
	"GET /clusters/{id}",
	"GET /incidents",
	"GET /incidents/{id}",
	"GET /overview",
	"GET /settings/credentials",
	"GET /settings/permissions",
	"GET /settings/remediation",
	"POST /agent/v1/heartbeat",
	"POST /auth/login",
	"POST /auth/logout",
	"POST /auth/signup",
	"POST /chat",
	"POST /clusters",
	"POST /clusters/{id}/rotate-token",
	"POST /topology/ticket",
	"PUT /settings/credentials",
	"PUT /settings/permissions",
	"PUT /settings/remediation",
}

// Routes that answer without a session. The heartbeat authenticates with the
// agent's bearer token instead of a cookie.
var productAllowlist = map[string]bool{
	"GET /auth/providers": true,
	// Both OAuth routes are browser navigations that sign a person in; they
	// authenticate with the state cookie and PKCE, and answer 404 unless the
	// provider is configured.
	"GET /auth/oauth/{provider}/start":    true,
	"GET /auth/oauth/{provider}/callback": true,
	"POST /auth/signup":                   true,
	"POST /auth/login":                    true,
	"POST /agent/v1/heartbeat":            true,
}

// Non-GET routes a viewer may call. Logout ends the viewer's own session, the
// topology ticket is a read in effect: it mints a credential for the live view
// every signed-in user may open; and the chat is a read too: it can only look
// at the cluster, and any signed-in user may ask.
var viewerWriteExceptions = map[string]bool{
	"POST /auth/logout":     true,
	"POST /topology/ticket": true,
	"POST /chat":            true,
}

// Reads that are admin-only because they reveal configuration status.
var adminOnlyReads = map[string]bool{
	"GET /settings/credentials": true,
}

func TestRealRoutes_Inventory(t *testing.T) {
	e := newProductEnv(t)
	var got []string
	for _, rt := range walkRoutes(t, e.h) {
		got = append(got, rt.String())
	}
	sort.Strings(got)
	want := append([]string(nil), productRoutes...)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("routes = %v\nwant     %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("routes = %v\nwant     %v", got, want)
		}
	}
}

func TestRealRoutes_DefaultDeny(t *testing.T) {
	e := newProductEnv(t)
	assertDefaultDeny(t, e.h, e.cookieName(), productAllowlist)

	// The allowlist is not hiding a route that demands a session by mistake.
	if w := e.do("GET", "/auth/providers", nil); w.Code != http.StatusOK {
		t.Errorf("providers = %d", w.Code)
	}
	if w := e.do("POST", "/agent/v1/heartbeat", nil, withOrigin("")); w.Code != http.StatusUnauthorized {
		t.Errorf("heartbeat without a token = %d", w.Code)
	} else if errorCode(t, w) != "invalid_agent_token" {
		t.Errorf("heartbeat without a token: %s", w.Body)
	}
}

func TestRealRoutes_ViewerIsForbiddenFromEveryWriteAndFromCredentials(t *testing.T) {
	e := newProductEnv(t)
	var forbidden, readable []walkedRoute
	for _, rt := range walkRoutes(t, e.h) {
		switch {
		case productAllowlist[rt.String()], viewerWriteExceptions[rt.String()]:
		case rt.Method != http.MethodGet, adminOnlyReads[rt.String()]:
			forbidden = append(forbidden, rt)
		default:
			readable = append(readable, rt)
		}
	}
	if len(forbidden) < 7 {
		t.Fatalf("only %d admin routes found: %v", len(forbidden), forbidden)
	}
	assertForbiddenForCookie(t, e.h, e.viewer, forbidden)

	// Reads are open to a viewer: anything but 401/403 (404 for an id that
	// does not exist is fine).
	for _, rt := range readable {
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, newRequest(rt.Method, rt.Path, nil, withCookie(e.viewer)))
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("viewer on %s: %d %s", rt, w.Code, w.Body)
		}
	}
	// And the exceptions really are reachable by a viewer.
	for k := range viewerWriteExceptions {
		method, path := splitRoute(k)
		w := httptest.NewRecorder()
		// A fresh session each time: logout ends the one it is called with.
		e.h.ServeHTTP(w, newRequest(method, path, nil, withCookie(e.loginAs("viewer@example.com"))))
		if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
			t.Errorf("viewer on exception %s: %d", k, w.Code)
		}
	}
}

func TestRealRoutes_AdminIsNotLockedOutOfAnything(t *testing.T) {
	e := newProductEnv(t)
	for _, rt := range walkRoutes(t, e.h) {
		if rt.String() == "POST /auth/logout" || productAllowlist[rt.String()] {
			continue // ends the session the loop is using / public
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, newRequest(rt.Method, rt.Path, nil, withCookie(e.admin)))
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
			t.Errorf("admin on %s: %d %s", rt, w.Code, w.Body)
		}
	}
}

func splitRoute(k string) (method, path string) {
	for i := 0; i < len(k); i++ {
		if k[i] == ' ' {
			return k[:i], k[i+1:]
		}
	}
	return k, ""
}
