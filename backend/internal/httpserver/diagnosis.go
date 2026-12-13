// backend/internal/httpserver/diagnosis.go
package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/analyze"
)

// DiagnosisReceiver is satisfied by *reconcile.Reconciler — defined here,
// at the point of use, rather than importing the concrete type, matching
// this codebase's existing pattern (see reconcile.Remediator).
type DiagnosisReceiver interface {
	OnDiagnosis(ctx context.Context, incidentID string, diag analyze.Diagnosis)
}

type diagnosisRequest struct {
	FailureMode       string         `json:"failure_mode"`
	RecommendedAction string         `json:"recommended_action"`
	Confidence        float64        `json:"confidence"`
	ActionParams      map[string]any `json:"action_params"`
	// Summary is optional: the rule's explanation, trimmed and capped at
	// analyze.MaxSummaryRunes.
	Summary string `json:"summary"`
}

// capSummary trims s and keeps at most analyze.MaxSummaryRunes runes of it.
func capSummary(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > analyze.MaxSummaryRunes {
		s = strings.TrimSpace(string([]rune(s)[:analyze.MaxSummaryRunes]))
	}
	return s
}

// maxFailureModeRunes caps failure_mode, which is model text that reaches
// Slack and the audit log. Real modes are short identifiers (CrashLoopBackOff).
const maxFailureModeRunes = 80

// maxDiagnosisBodyBytes bounds the callback body; a diagnosis is a few KB.
const maxDiagnosisBodyBytes = 1 << 20

// capFailureMode drops control characters (line breaks and tabs become a
// space), trims, and keeps at most maxFailureModeRunes runes. It truncates and
// never rejects: a long mode is still a diagnosis.
func capFailureMode(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r) || r == utf8.RuneError:
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxFailureModeRunes {
		s = strings.TrimSpace(string([]rune(s)[:maxFailureModeRunes]))
	}
	return s
}

// diagnosisHandler is deliberately the one place that enforces ai/'s
// output vocabulary against analyze.ValidActions, the single source of
// truth reconcile.go's dispatch also reads from — rather than trusting
// ai/'s prompt/rules alone (see docs/superpowers/specs/2026-08-08-ai-diagnosis-service-design.md §5).
func diagnosisHandler(receiver DiagnosisReceiver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		incidentID := chi.URLParam(r, "id")
		if incidentID == "" {
			http.Error(w, "missing incident id", http.StatusBadRequest)
			return
		}

		var req diagnosisRequest
		r.Body = http.MaxBytesReader(w, r.Body, maxDiagnosisBodyBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				slog.Warn("diagnosis callback: body too large", "incident_id", incidentID, "limit", maxDiagnosisBodyBytes)
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			slog.Warn("diagnosis callback: bad request body", "incident_id", incidentID, "error", err)
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		req.FailureMode = capFailureMode(req.FailureMode)
		if !analyze.ValidActions[req.RecommendedAction] {
			slog.Warn("diagnosis callback: rejected out-of-vocabulary recommended_action", "incident_id", incidentID, "recommended_action", req.RecommendedAction)
			http.Error(w, "recommended_action not recognized", http.StatusBadRequest)
			return
		}

		slog.Info("diagnosis callback received", "incident_id", incidentID, "failure_mode", req.FailureMode, "recommended_action", req.RecommendedAction, "confidence", req.Confidence)
		// context.WithoutCancel strips the parent's cancellation/deadline
		// while keeping any request-scoped values — OnDiagnosis can run for
		// up to VERIFY_TIMEOUT_SECONDS (default 60s) inside executeAndVerify's
		// health-check poll, which must not be aborted just because ai/'s
		// own HTTP client (a much shorter timeout) gives up and disconnects.
		receiver.OnDiagnosis(context.WithoutCancel(r.Context()), incidentID, analyze.Diagnosis{
			FailureMode:       req.FailureMode,
			RecommendedAction: req.RecommendedAction,
			Confidence:        req.Confidence,
			ActionParams:      req.ActionParams,
			Summary:           capSummary(req.Summary),
		})
		w.WriteHeader(http.StatusOK)
	}
}
