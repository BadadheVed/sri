package api

import (
	"errors"
	"net/http"
	"strings"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/settingsvc"
)

// All settings reads and writes go through settingsvc, never the settings
// table: the service owns validation, audit rows, rollback and the running
// policy, and a stored value can be a rollback placeholder only it understands.

func (s *Server) handleGetRemediation(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	got, err := s.settings.Remediation(r.Context())
	if err != nil {
		InternalError(w, "settings: read remediation", err)
		return
	}
	WriteJSON(w, http.StatusOK, newRemediationDTO(got))
}

func (s *Server) handlePutRemediation(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	var req remediationRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	if req.MaxAutoRemediations == nil {
		WriteError(w, http.StatusBadRequest, "invalid_max_auto_remediations", "Invalid max_auto_remediations: send a whole number from 1 to 20.")
		return
	}
	in := settingsvc.RemediationInput{Mode: req.Mode, MaxAutoRemediations: *req.MaxAutoRemediations}
	if err := s.settings.SetRemediation(r.Context(), actorID(r), in); err != nil {
		writeSettingsError(w, "settings: write remediation", err)
		return
	}
	s.handleGetRemediation(w, r)
}

func (s *Server) handleGetPermissions(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	got, err := s.settings.Permissions(r.Context())
	if err != nil {
		InternalError(w, "settings: read permissions", err)
		return
	}
	WriteJSON(w, http.StatusOK, newPermissionsDTO(got))
}

func (s *Server) handlePutPermissions(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	var req permissionsRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	// A missing list would read as "switch everything off". That is safe but
	// a surprise, so it is refused: the client must say what it means.
	if req.EnabledActions == nil {
		WriteError(w, http.StatusBadRequest, "invalid_enabled_actions", "Invalid enabled_actions: send the list of action names to switch on, or [] for none.")
		return
	}
	if req.EnabledReadTools == nil {
		WriteError(w, http.StatusBadRequest, "invalid_enabled_read_tools", "Invalid enabled_read_tools: send the list of read tool names to switch on, or [] for none.")
		return
	}
	if err := s.settings.SetPermissions(r.Context(), actorID(r), *req.EnabledActions, *req.EnabledReadTools); err != nil {
		writeSettingsError(w, "settings: write permissions", err)
		return
	}
	s.handleGetPermissions(w, r)
}

func (s *Server) handleGetCredentials(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	got, err := s.settings.CredentialsStatus(r.Context())
	if err != nil {
		InternalError(w, "settings: read credentials", err)
		return
	}
	WriteJSON(w, http.StatusOK, newCredentialsDTO(got))
}

func (s *Server) handlePutCredentials(w http.ResponseWriter, r *http.Request) {
	if !s.settingsReady(w) {
		return
	}
	var req credentialsRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	if err := s.settings.UpdateCredentials(r.Context(), actorID(r), req.update()); err != nil {
		writeSettingsError(w, "settings: write credentials", err)
		return
	}
	s.handleGetCredentials(w, r)
}

// settingsReady answers 503 when no settings service was wired.
func (s *Server) settingsReady(w http.ResponseWriter) bool {
	if s.settings == nil {
		WriteError(w, http.StatusServiceUnavailable, "settings_unavailable", "Settings are not available on this server.")
		return false
	}
	return true
}

func actorID(r *http.Request) string {
	if u, ok := auth.UserFrom(r.Context()); ok {
		return u.ID
	}
	return ""
}

// writeSettingsError maps the service's errors to the API's. Validation
// problems name the field (code invalid_<field>, dots as underscores); a
// disabled credential store is 503; anything else is a fixed 500, because a
// service error can wrap store detail.
func writeSettingsError(w http.ResponseWriter, op string, err error) {
	var ve *settingsvc.ValidationError
	switch {
	case errors.As(err, &ve):
		code := "invalid_" + strings.NewReplacer(".", "_", "-", "_").Replace(ve.Field)
		WriteError(w, http.StatusBadRequest, code, "Invalid "+ve.Field+": "+ve.Message+".")
	case errors.Is(err, settingsvc.ErrCredentialsDisabled):
		WriteError(w, http.StatusServiceUnavailable, "credentials_disabled",
			"Credential storage is off because SETTINGS_ENCRYPTION_KEY is not set on the backend. Set it and restart to store credentials here.")
	default:
		InternalError(w, op, err)
	}
}
