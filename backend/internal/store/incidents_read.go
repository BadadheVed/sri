package store

import (
	"context"
	"sort"
	"time"
)

// Derived incident states. An incident's state comes from its stored status
// and the facts about its latest remediation action.
const (
	StateDiagnosing       = "diagnosing"
	StateNoAction         = "no_action"
	StateDenied           = "denied"
	StateAwaitingApproval = "awaiting_approval"
	StateExecuting        = "executing"
	StateResolved         = "resolved"
	StateUnresolved       = "unresolved"
)

var allStates = []string{
	StateDiagnosing, StateNoAction, StateDenied, StateAwaitingApproval,
	StateExecuting, StateResolved, StateUnresolved,
}

const (
	defaultIncidentLimit = 50
	maxIncidentLimit     = 200
)

type IncidentFilter struct {
	State, Namespace string
	Limit            int // <=0 means 50; capped at 200
}

type IncidentSummary struct {
	Incident                // existing struct (ID, Namespace, Kind, Name, FailureMode, Status, FirstSeen, LastSeen)
	State            string // derived, see DeriveState
	ActionType       string // latest remediation action's type, "" if none
	RequiresApproval *bool
	Outcome          string // latest action outcome, "" if none
}

type ActionRow struct {
	ID, ActionType, Status, ApprovalReason, Outcome string
	RequiresApproval                                bool
	ExecutedAt, VerifiedAt                          *time.Time
	CreatedAt                                       time.Time
}

type ApprovalRow struct {
	ActionID, DecidedBy, Decision string
	DecidedAt                     *time.Time
}

type AuditRow struct {
	EventType string
	Detail    map[string]any
	Actor     string
	CreatedAt time.Time
}

type IncidentDetail struct {
	IncidentSummary
	Actions     []ActionRow // oldest first
	Approvals   []ApprovalRow
	AuditEvents []AuditRow // oldest first
}

type Overview struct {
	// CountsByState has a key for every derived state, zero-filled, and covers
	// all incidents (an old incident that is still open is still open).
	CountsByState map[string]int
	// Open counts incidents whose state is not resolved, no_action or denied.
	Open int
	// MTTRMedianSeconds is the median of verified_at - first_seen over incidents
	// whose latest action's outcome is "resolved" and whose first_seen >= since;
	// nil when there are none.
	MTTRMedianSeconds *float64
}

type IncidentReader interface {
	ListIncidents(ctx context.Context, f IncidentFilter) ([]IncidentSummary, error) // newest first by last_seen
	IncidentDetail(ctx context.Context, id string) (IncidentDetail, error)          // ErrNotFound
	OverviewStats(ctx context.Context, since time.Time) (Overview, error)
}

// DeriveState turns an incident's status and its latest remediation action
// into the single state shown to operators. The Postgres CASE in
// incidentStateJoinsSQL mirrors these rules. latest is nil when the
// incident has no action; hasApproval means the action's latest approval
// decision is "approved", denied that it is "denied".
func DeriveState(status string, latest *ActionRow, hasApproval bool, denied bool) string {
	switch status {
	case "pending_diagnosis", "detected":
		return StateDiagnosing
	}
	if latest == nil {
		return StateNoAction
	}
	switch {
	case denied:
		return StateDenied
	case latest.Outcome == "resolved":
		return StateResolved
	case latest.Outcome == "unresolved":
		return StateUnresolved
	case latest.Outcome == "contained":
		// suspend_cronjob stopped new Jobs but fixed nothing: still open for a
		// person, with no state of its own.
		return StateUnresolved
	case latest.Outcome == "not_executed", latest.Outcome == "unverified":
		// The executor refused the action, or it ran and could not be verified
		// (reconcile.executeAndVerify): a person has to look, so it is not
		// "executing" forever.
		return StateUnresolved
	case latest.ExecutedAt != nil:
		return StateExecuting // executed, verification still running
	case latest.RequiresApproval && !hasApproval:
		return StateAwaitingApproval
	default:
		return StateExecuting // auto-approved, or approved and about to run
	}
}

// isOpenState reports whether an incident in this state still needs attention.
func isOpenState(state string) bool {
	switch state {
	case StateResolved, StateNoAction, StateDenied:
		return false
	}
	return true
}

func normalizeLimit(limit int) int {
	if limit <= 0 {
		return defaultIncidentLimit
	}
	if limit > maxIncidentLimit {
		return maxIncidentLimit
	}
	return limit
}

// newSummary assembles the list/detail row from an incident and its latest
// action (nil if none). decision is that action's latest approval decision
// ("approved", "denied" or "").
func newSummary(inc Incident, latest *ActionRow, decision string) IncidentSummary {
	sum := IncidentSummary{
		Incident: inc,
		State:    DeriveState(inc.Status, latest, decision == "approved", decision == "denied"),
	}
	if latest != nil {
		sum.ActionType = latest.ActionType
		requires := latest.RequiresApproval
		sum.RequiresApproval = &requires
		sum.Outcome = latest.Outcome
	}
	return sum
}

// newOverview counts summaries by state; MTTR is supplied by the caller
// because each store computes it from its own representation.
func newOverview(summaries []IncidentSummary, mttr *float64) Overview {
	ov := Overview{CountsByState: make(map[string]int, len(allStates)), MTTRMedianSeconds: mttr}
	for _, st := range allStates {
		ov.CountsByState[st] = 0
	}
	for _, sum := range summaries {
		ov.CountsByState[sum.State]++
		if isOpenState(sum.State) {
			ov.Open++
		}
	}
	return ov
}

// median matches Postgres percentile_cont(0.5): the mean of the middle pair
// when the count is even. nil for an empty input.
func median(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	m := sorted[mid]
	if len(sorted)%2 == 0 {
		m = (sorted[mid-1] + sorted[mid]) / 2
	}
	return &m
}
