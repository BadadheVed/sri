package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not an error envelope: %v", w.Body.String(), err)
	}
	if body.Error.Message == "" {
		t.Errorf("error %q has no message", body.Error.Code)
	}
	return body.Error.Code
}

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusTeapot)
})

func TestRequireSession(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)

	var seen store.User
	h := auth.RequireSession(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok := auth.UserFrom(r.Context())
		if !ok {
			t.Error("user missing from context")
		}
		seen = got
		w.WriteHeader(http.StatusTeapot)
	}))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "unauthenticated" {
		t.Fatalf("no cookie: %d %s", w.Code, w.Body)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q", w.Header().Get("Content-Type"))
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(c)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusTeapot || seen.ID != u.ID {
		t.Fatalf("valid cookie: %d, user %+v", w.Code, seen)
	}
}

func TestRequireRole(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	viewer := login(t, sm, newUser(t, st, "v@example.com", store.RoleViewer).ID, nil)
	admin := login(t, sm, newUser(t, st, "a@example.com", store.RoleAdmin).ID, nil)
	h := auth.RequireSession(sm)(auth.RequireRole(store.RoleAdmin)(okHandler))

	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		status int
		code   string
	}{
		{"viewer", viewer, http.StatusForbidden, "forbidden"},
		{"admin", admin, http.StatusTeapot, ""},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(tc.cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatalf("%s: status %d", tc.name, w.Code)
		}
		if tc.code != "" && errorCode(t, w) != tc.code {
			t.Fatalf("%s: wrong code", tc.name)
		}
	}

	// Without RequireSession in front there is no user: refuse, never pass.
	w := httptest.NewRecorder()
	auth.RequireRole(store.RoleAdmin)(okHandler).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("RequireRole without a user: %d", w.Code)
	}
}

func TestCSRFOrigin(t *testing.T) {
	h := auth.CSRFOrigin([]string{"https://app.example.com", "http://localhost:3000/"})(okHandler)
	cases := []struct {
		name, method, host, origin, ctype, body string
		status                                  int
		code                                    string
	}{
		{"GET needs nothing", "GET", "api.internal", "", "", "", http.StatusTeapot, ""},
		{"HEAD needs nothing", "HEAD", "api.internal", "", "", "", http.StatusTeapot, ""},
		{"OPTIONS needs nothing", "OPTIONS", "api.internal", "", "", "", http.StatusTeapot, ""},
		// Inverted rule: only GET, HEAD and OPTIONS are safe, so a method the
		// router does not know about cannot skip the check.
		{"custom method missing Origin", "PURGE", "api.internal", "", "", "", http.StatusForbidden, "csrf_rejected"},
		{"custom method wrong Origin", "PURGE", "api.internal", "https://evil.example", "", "", http.StatusForbidden, "csrf_rejected"},
		{"custom method allowlisted Origin", "PURGE", "api.internal", "https://app.example.com", "", "", http.StatusTeapot, ""},
		{"TRACE missing Origin", "TRACE", "api.internal", "", "", "", http.StatusForbidden, "csrf_rejected"},
		{"POST missing Origin", "POST", "api.internal", "", "application/json", "{}", http.StatusForbidden, "csrf_rejected"},
		{"DELETE missing Origin", "DELETE", "api.internal", "", "", "", http.StatusForbidden, "csrf_rejected"},
		{"POST wrong Origin", "POST", "api.internal", "https://evil.example", "application/json", "{}", http.StatusForbidden, "csrf_rejected"},
		{"POST null Origin", "POST", "api.internal", "null", "application/json", "{}", http.StatusForbidden, "csrf_rejected"},
		{"lookalike Origin", "POST", "api.internal", "https://app.example.com.evil.example", "application/json", "{}", http.StatusForbidden, "csrf_rejected"},
		{"allowlisted Origin", "POST", "api.internal", "https://app.example.com", "application/json", "{}", http.StatusTeapot, ""},
		{"allowlist entry with trailing slash", "PUT", "api.internal", "http://localhost:3000", "application/json", "{}", http.StatusTeapot, ""},
		{"same host as request", "PATCH", "sage.example.org", "https://sage.example.org", "application/json", "{}", http.StatusTeapot, ""},
		{"same host different port", "POST", "sage.example.org:8080", "https://sage.example.org", "application/json", "{}", http.StatusForbidden, "csrf_rejected"},
		{"json with charset", "POST", "api.internal", "https://app.example.com", "application/json; charset=utf-8", "{}", http.StatusTeapot, ""},
		{"form content type", "POST", "api.internal", "https://app.example.com", "application/x-www-form-urlencoded", "a=b", http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"text/plain body", "PUT", "api.internal", "https://app.example.com", "text/plain", "{}", http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"missing content type with body", "POST", "api.internal", "https://app.example.com", "", "{}", http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"bodyless POST needs no content type", "POST", "api.internal", "https://app.example.com", "", "", http.StatusTeapot, ""},
		{"DELETE needs no content type", "DELETE", "api.internal", "https://app.example.com", "", "", http.StatusTeapot, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r *http.Request
			if tc.body != "" {
				r = httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body))
			} else {
				r = httptest.NewRequest(tc.method, "/", nil)
			}
			r.Host = tc.host
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.ctype != "" {
				r.Header.Set("Content-Type", tc.ctype)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d (%s)", w.Code, tc.status, w.Body)
			}
			if tc.code != "" && errorCode(t, w) != tc.code {
				t.Fatalf("code mismatch: %s", w.Body)
			}
		})
	}
}

// A body sent with chunked encoding has ContentLength -1 (unknown); it still
// carries a body, so it must still declare JSON.
func TestCSRFOrigin_UnknownLengthCountsAsBody(t *testing.T) {
	h := auth.CSRFOrigin([]string{"https://app.example.com"})(okHandler)
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("a=b"))
	r.ContentLength = -1
	r.Header.Set("Origin", "https://app.example.com")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status %d", w.Code)
	}
}
