package store

import (
	"context"
	"time"
)

type Incident struct {
	ID          string
	Namespace   string
	Kind        string
	Name        string
	FailureMode string
	Status      string
	FirstSeen   time.Time
	LastSeen    time.Time
}

type Store interface {
	CreatePendingIncident(ctx context.Context, namespace, kind, name string, firstSeen, lastSeen time.Time) (string, error)
	RecordDiagnosis(ctx context.Context, incidentID, failureMode string) error
	CreateRemediationAction(ctx context.Context, incidentID, actionType string, requiresApproval bool, reason string) (string, error)
	RecordApprovalDecision(ctx context.Context, actionID, decidedBy, decision string) error
	MarkExecuted(ctx context.Context, actionID string) error
	MarkVerified(ctx context.Context, actionID, outcome string) error
	// MarkFailed records an outcome for an action that was refused by the
	// executor ("not_executed") or ran but could not be verified
	// ("unverified"). It sets status "failed" and the outcome and touches
	// neither executed_at (a refusal never ran) nor verified_at.
	MarkFailed(ctx context.Context, actionID, outcome string) error
	WriteAudit(ctx context.Context, incidentID, eventType string, detail map[string]any) error
	CreateDeadLetterDispatch(ctx context.Context, incidentID, namespace, kind, name, reason string, attempts int) error
}
