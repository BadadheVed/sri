package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"sre-platform/backend/internal/auth"
)

// maxBodyBytes bounds every request body. The API only takes small JSON
// documents, so anything larger is a mistake or an attack.
const maxBodyBytes = 64 << 10

// WriteError writes the API's single error shape, {"error":{"code","message"}}.
// The implementation lives in package auth because its middleware needs it
// and api imports auth; handlers use this name.
func WriteError(w http.ResponseWriter, status int, code, message string) {
	auth.WriteError(w, status, code, message)
}

// WriteJSON writes v as the response body. Callers pass DTO structs with
// explicit json tags, never store structs.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("write response", "error", err)
	}
}

// InternalError logs err and answers 500 with a fixed message: store and
// driver errors can carry hostnames, SQL or credentials and must not reach a
// client.
func InternalError(w http.ResponseWriter, op string, err error) {
	slog.Error("api request failed", "op", op, "error", err)
	WriteError(w, http.StatusInternalServerError, "internal", "Something went wrong on our side. Try again.")
}

// DecodeJSON reads the request body into dst and reports whether the handler
// should continue; on false it has already written the error. The body is
// capped at 64 KiB, unknown fields are refused, and a second JSON value after
// the first is refused, so a client cannot smuggle fields past validation.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	if err == nil {
		// Anything after the first value (other than whitespace) is an error;
		// reading it also surfaces an over-limit body.
		if _, next := dec.Token(); !errors.Is(next, io.EOF) {
			err = next
			if err == nil {
				err = errors.New("unexpected data after the JSON body")
			}
		}
	}
	if err == nil {
		return true
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		WriteError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "The request body is larger than 64 KiB.")
	case errors.Is(err, io.EOF):
		WriteError(w, http.StatusBadRequest, "bad_request", "Send a JSON body.")
	default:
		WriteError(w, http.StatusBadRequest, "bad_request", "The request body is not valid: "+err.Error()+".")
	}
	return false
}
