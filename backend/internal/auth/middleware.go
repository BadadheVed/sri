package auth

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"sre-platform/backend/internal/store"
)

type userKey struct{}

// UserFrom returns the signed-in user that RequireSession put in the context.
func UserFrom(ctx context.Context) (store.User, bool) {
	u, ok := ctx.Value(userKey{}).(store.User)
	return u, ok
}

// WriteError writes the API's one error shape, {"error":{"code","message"}}.
// It lives here rather than in package api because this middleware needs it
// and api imports auth; api/errors.go re-exports it.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]map[string]string{
		"error": {"code": code, "message": message},
	})
}

// RequireSession rejects requests without a valid session (401) and puts
// the user in the context for the handlers behind it.
func RequireSession(sm *SessionManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, err := sm.Resolve(r.Context(), r)
			if err != nil {
				if !errors.Is(err, ErrNoSession) {
					slog.Error("resolve session", "error", err)
					WriteError(w, http.StatusInternalServerError, "internal", "Could not check your session. Try again.")
					return
				}
				WriteError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
		})
	}
}

// RequireRole allows only users with the given role; admins pass every
// role check. With no user in the context it answers 401, never passes.
func RequireRole(role string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, ok := UserFrom(r.Context())
			if !ok {
				WriteError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
				return
			}
			if u.Role != role && u.Role != store.RoleAdmin {
				WriteError(w, http.StatusForbidden, "forbidden", "Your role cannot do this. Ask an admin.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CSRFOrigin guards state-changing requests. SameSite=Lax already keeps the
// cookie off most cross-site POSTs; this is the second layer. Origin is
// required (browsers always send it on unsafe methods) and must be an
// allowlisted origin or share the request's Host. Requiring a JSON body
// rules out the "simple" content types an HTML form can send cross-site.
func CSRFOrigin(allowed []string) func(http.Handler) http.Handler {
	allow := make(map[string]bool, len(allowed))
	for _, o := range allowed {
		allow[normalizeOrigin(o)] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Safe methods are an allowlist, not the unsafe ones a denylist: a
			// method added later (or a custom one a proxy passes through)
			// is checked unless it is explicitly known to be read-only.
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if !originOK(r, allow) {
				WriteError(w, http.StatusForbidden, "csrf_rejected", "This request did not come from the SAGE app. Reload the page and try again.")
				return
			}
			// ContentLength -1 (unknown, e.g. chunked) still has a body.
			if r.Method != http.MethodDelete && r.ContentLength != 0 {
				mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil || mt != "application/json" {
					WriteError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Send the request body as JSON with Content-Type: application/json.")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func originOK(r *http.Request, allow map[string]bool) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return false
	}
	if allow[normalizeOrigin(origin)] {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func normalizeOrigin(o string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/"))
}
