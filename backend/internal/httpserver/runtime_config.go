package httpserver

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"sre-platform/backend/internal/settingsvc"
)

// RuntimeConfigSource is satisfied by *settingsvc.Service.
type RuntimeConfigSource interface {
	RuntimeConfig(ctx context.Context) (settingsvc.RuntimeConfig, error)
}

// NewRuntimeConfigHandler serves GET /internal/runtime-config: the LLM and
// Langfuse settings and enabled read tools ai/ should run with. The response
// holds decrypted secrets, so it is marked no-store and the body is never
// logged; failures are logged by cause only and the client gets a generic
// error, which ai/ answers by falling back to its environment. Mount it only
// behind its own bearer token (WithRuntimeConfig).
func NewRuntimeConfigHandler(src RuntimeConfigSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		cfg, err := src.RuntimeConfig(r.Context())
		if err != nil {
			slog.Error("runtime config unavailable", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"runtime config is unavailable"}}` + "\n"))
			return
		}
		// Encode before writing so a failure cannot leave a half-written 200.
		body, err := json.Marshal(cfg)
		if err != nil {
			slog.Error("runtime config could not be encoded", "error", err)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"runtime config is unavailable"}}` + "\n"))
			return
		}
		_, _ = w.Write(append(body, '\n'))
	})
}
