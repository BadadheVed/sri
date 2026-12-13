package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// DecideOutcome says what a DecideApproval call did.
type DecideOutcome string

const (
	DecideWon            DecideOutcome = "won"             // this call made the decision
	DecideAlreadyDecided DecideOutcome = "already_decided" // somebody decided first (Approval.State / DecidedBy say who and what)
	DecideExpired        DecideOutcome = "expired"
	DecideNotFound       DecideOutcome = "not_found"
)

// MaxApprovalContextBytes caps the opaque context parked with an approval.
const MaxApprovalContextBytes = 256 << 10

// Decisions DecideApproval accepts. They are also the approvals.decision
// values and the terminal ParkedApproval.State values.
const (
	ApprovalApproved = "approved"
	ApprovalDenied   = "denied"
)

// ParkedApproval is one row of pending_approvals.
type ParkedApproval struct {
	ActionID, IncidentID string
	Context              json.RawMessage
	State                string // pending | approved | denied | expired
	DecidedBy            string
	DecidedAt            *time.Time
	ExpiresAt            time.Time
	// ChosenParams is what the winning click chose (set_image_pull_secret:
	// {"secret_name": ...}), stored in the same step that claimed the
	// decision. Nil when the decision carried no choice or is not made yet.
	ChosenParams json.RawMessage
}

// ExpiredApproval identifies an approval ExpireStale just expired.
type ExpiredApproval struct {
	ActionID, IncidentID string
}

// MaxChosenParamsBytes caps what one click can store with its decision.
const MaxChosenParamsBytes = 4 << 10

// DecideResult is the outcome of one DecideApproval call. Approval is filled
// for won and already_decided, and also for expired (so the caller can name
// the incident); it is zero for not_found.
type DecideResult struct {
	Outcome  DecideOutcome
	Approval ParkedApproval
}

// ApprovalStore makes a posted approval durable and its decision single-shot:
// exactly one DecideApproval call per action wins, however many clicks race.
type ApprovalStore interface {
	// ParkApproval records a posted approval. The action and the incident must
	// exist, an action can be parked once (a second call is an error and does
	// not overwrite), and contextJSON must be valid JSON of at most
	// MaxApprovalContextBytes.
	ParkApproval(ctx context.Context, actionID, incidentID string, contextJSON []byte, expiresAt time.Time) error
	// AbandonApproval moves a pending approval to expired and marks its action
	// not executed when the Slack post failed. Decided approvals and unknown
	// actions are left alone.
	AbandonApproval(ctx context.Context, actionID string) error
	// DecideApproval claims the decision in one atomic step and, for the
	// winner only, writes the approvals row and chosenParams (nil for none; else
	// a JSON object of at most MaxChosenParamsBytes, or an error that changes
	// nothing). decision must be "approved" or "denied" (anything else is an
	// error and changes nothing). now is the caller's clock, so tests control
	// time. An overdue pending approval is expired with its action outcome and
	// a TTL audit entry in the same operation.
	DecideApproval(ctx context.Context, actionID, decidedBy, decision string, chosenParams json.RawMessage, now time.Time) (DecideResult, error)
	// GetApproval reads one parked approval in whatever state it is, claiming
	// nothing. ErrNotFound when nothing is parked under actionID.
	GetApproval(ctx context.Context, actionID string) (ParkedApproval, error)
	// ExpireStale marks overdue pending rows as expired, records their actions
	// as not executed, and audits the expiries atomically. It returns the rows
	// it expired.
	ExpireStale(ctx context.Context, now time.Time) ([]ExpiredApproval, error)
	// PendingApprovalCount counts pending rows that have not expired at now.
	PendingApprovalCount(ctx context.Context, now time.Time) (int, error)
}

// validateParkContext is shared by both stores so they refuse the same input.
// Besides size and syntax it refuses a NUL character in any string or object
// key: json.Marshal writes a NUL byte as \u0000, json.Valid accepts that, and
// Postgres JSONB cannot store it, so without this check Memory-backed tests
// would pass on input production refuses. The error never echoes the context.
func validateParkContext(contextJSON []byte) error {
	if len(contextJSON) > MaxApprovalContextBytes {
		return fmt.Errorf("approval context is %d bytes, the limit is %d", len(contextJSON), MaxApprovalContextBytes)
	}
	if !json.Valid(contextJSON) {
		return errors.New("approval context is not valid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(contextJSON))
	dec.UseNumber() // keep numbers as text: JSONB accepts ones float64 cannot hold, such as 1e999
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("approval context could not be read as JSON")
		}
		// Object keys arrive as string tokens, like string values.
		if str, ok := tok.(string); ok && strings.ContainsRune(str, 0) {
			return errors.New("approval context has a NUL character in a string or object key, which the database cannot store; remove it before parking")
		}
	}
}

// validateChosenParams accepts nil (no choice) or a JSON object of at most
// MaxChosenParamsBytes with no NUL character (Postgres JSONB cannot store one).
func validateChosenParams(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	if len(raw) > MaxChosenParamsBytes {
		return fmt.Errorf("chosen params are %d bytes, the limit is %d", len(raw), MaxChosenParamsBytes)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("chosen params must be a JSON object")
	}
	if err := validateParkContext(raw); err != nil {
		return errors.New("chosen params have a NUL character, which the database cannot store")
	}
	return nil
}

func validateDecision(decision string) error {
	if decision != ApprovalApproved && decision != ApprovalDenied {
		return fmt.Errorf("approval decision must be %q or %q, got %q", ApprovalApproved, ApprovalDenied, decision)
	}
	return nil
}

// validateNow refuses the zero time: a caller that forgot to pass its clock
// would otherwise see every approval as expired (and the count as everything).
func validateNow(now time.Time) error {
	if now.IsZero() {
		return errors.New("approval clock is the zero time")
	}
	return nil
}

// dbTime is a time as the database keeps it. Postgres stores microseconds and
// truncates what it is given, so Memory truncates too: both stores then agree
// on every comparison, including exactly at an expiry.
func dbTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }
