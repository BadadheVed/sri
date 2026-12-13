package store

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each incident joins its latest remediation action and that action's latest
// approval decision. The state CASE mirrors DeriveState in the memory store.
const incidentStateJoinsSQL = `
LEFT JOIN LATERAL (
    SELECT ra.id, ra.action_type, ra.requires_approval, ra.outcome, ra.executed_at
    FROM remediation_actions ra
    WHERE ra.incident_id = i.id
    ORDER BY ra.created_at DESC, ra.id DESC
    LIMIT 1
) a ON true
LEFT JOIN LATERAL (
    SELECT ap.decision FROM approvals ap
    WHERE ap.remediation_action_id = a.id
    ORDER BY ap.decided_at DESC NULLS LAST, ap.created_at DESC
    LIMIT 1
) d ON true
CROSS JOIN LATERAL (
    SELECT CASE
        WHEN i.status IN ('pending_diagnosis', 'detected') THEN '` + StateDiagnosing + `'
        WHEN a.id IS NULL THEN '` + StateNoAction + `'
        WHEN d.decision = 'denied' THEN '` + StateDenied + `'
        WHEN a.outcome = 'resolved' THEN '` + StateResolved + `'
        WHEN a.outcome IN ('unresolved', 'contained', 'not_executed', 'unverified') THEN '` + StateUnresolved + `'
        WHEN a.executed_at IS NOT NULL THEN '` + StateExecuting + `'
        WHEN a.requires_approval AND d.decision IS DISTINCT FROM 'approved' THEN '` + StateAwaitingApproval + `'
        ELSE '` + StateExecuting + `'
    END AS state
) derived`

const incidentStateFromSQL = "\nFROM incidents i" + incidentStateJoinsSQL

const incidentSummarySelectSQL = `
SELECT i.id::text, i.namespace, i.kind, i.name, COALESCE(i.failure_mode, ''), i.status, i.first_seen, i.last_seen,
       derived.state, COALESCE(a.action_type, ''), a.requires_approval, COALESCE(a.outcome, '')`

const incidentSummarySQL = incidentSummarySelectSQL + incidentStateFromSQL

const incidentOrderSQL = ` ORDER BY i.last_seen DESC, i.id DESC`

func scanSummary(row pgx.Row) (IncidentSummary, error) {
	var s IncidentSummary
	if err := row.Scan(&s.ID, &s.Namespace, &s.Kind, &s.Name, &s.FailureMode, &s.Status, &s.FirstSeen, &s.LastSeen,
		&s.State, &s.ActionType, &s.RequiresApproval, &s.Outcome); err != nil {
		return IncidentSummary{}, err
	}
	s.FirstSeen, s.LastSeen = utc(s.FirstSeen), utc(s.LastSeen)
	return s, nil
}

func (s *PostgresStore) ListIncidents(ctx context.Context, f IncidentFilter) ([]IncidentSummary, error) {
	var args []any
	var conditions []string
	if f.Namespace != "" {
		args = append(args, f.Namespace)
		conditions = append(conditions, `i.namespace = $1`)
	}
	if f.State != "" {
		args = append(args, f.State)
		conditions = append(conditions, `derived.state = $`+strconv.Itoa(len(args)))
	}
	where := ""
	if len(conditions) > 0 {
		where = ` WHERE ` + strings.Join(conditions, ` AND `)
	}
	limit := normalizeLimit(f.Limit)
	var sql string
	if f.State == "" {
		// These filters depend only on the incident. Select the page before
		// looking up actions and approvals. Keep the bounded LIMIT visible to
		// the planner so a generic prepared plan still knows the page size.
		page := `SELECT * FROM incidents i` + where + incidentOrderSQL + ` LIMIT ` + strconv.Itoa(limit)
		sql = incidentSummarySelectSQL + ` FROM (` + page + `) i` + incidentStateJoinsSQL + incidentOrderSQL
	} else {
		args = append(args, limit)
		sql = incidentSummarySQL + where + incidentOrderSQL + ` LIMIT $` + strconv.Itoa(len(args))
	}
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []IncidentSummary
	for rows.Next() {
		sum, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) IncidentDetail(ctx context.Context, id string) (IncidentDetail, error) {
	sum, err := scanSummary(s.pool.QueryRow(ctx, incidentSummarySQL+` WHERE i.id = $1`, id))
	if isNoRowsOrBadID(err) {
		return IncidentDetail{}, ErrNotFound
	}
	if err != nil {
		return IncidentDetail{}, err
	}
	d := IncidentDetail{IncidentSummary: sum}
	// Each helper closes its rows before the next query runs, so one call
	// never holds more than one pooled connection at a time.
	if d.Actions, err = s.incidentActions(ctx, id); err != nil {
		return IncidentDetail{}, err
	}
	if d.Approvals, err = s.incidentApprovals(ctx, id); err != nil {
		return IncidentDetail{}, err
	}
	if d.AuditEvents, err = s.incidentAuditEvents(ctx, id); err != nil {
		return IncidentDetail{}, err
	}
	return d, nil
}

func (s *PostgresStore) incidentActions(ctx context.Context, incidentID string) ([]ActionRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, action_type, status, COALESCE(approval_reason, ''), COALESCE(outcome, ''),
		        requires_approval, executed_at, verified_at, created_at
		 FROM remediation_actions WHERE incident_id = $1 ORDER BY created_at, id`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActionRow
	for rows.Next() {
		var a ActionRow
		if err := rows.Scan(&a.ID, &a.ActionType, &a.Status, &a.ApprovalReason, &a.Outcome,
			&a.RequiresApproval, &a.ExecutedAt, &a.VerifiedAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.ExecutedAt, a.VerifiedAt, a.CreatedAt = utcPtr(a.ExecutedAt), utcPtr(a.VerifiedAt), utc(a.CreatedAt)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) incidentApprovals(ctx context.Context, incidentID string) ([]ApprovalRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT ap.remediation_action_id::text, COALESCE(ap.decided_by, ''), COALESCE(ap.decision, ''), ap.decided_at
		 FROM approvals ap JOIN remediation_actions ra ON ra.id = ap.remediation_action_id
		 WHERE ra.incident_id = $1 ORDER BY ap.created_at, ap.id`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApprovalRow
	for rows.Next() {
		var a ApprovalRow
		if err := rows.Scan(&a.ActionID, &a.DecidedBy, &a.Decision, &a.DecidedAt); err != nil {
			return nil, err
		}
		a.DecidedAt = utcPtr(a.DecidedAt)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) incidentAuditEvents(ctx context.Context, incidentID string) ([]AuditRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT event_type, detail, COALESCE(actor, ''), created_at
		 FROM audit_log WHERE incident_id = $1 ORDER BY created_at, id`, incidentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var (
			e   AuditRow
			raw []byte
		)
		if err := rows.Scan(&e.EventType, &raw, &e.Actor, &e.CreatedAt); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &e.Detail); err != nil {
				return nil, err
			}
		}
		e.CreatedAt = utc(e.CreatedAt)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) OverviewStats(ctx context.Context, since time.Time) (Overview, error) {
	rows, err := s.pool.Query(ctx, `SELECT derived.state, count(*)`+incidentStateFromSQL+` GROUP BY derived.state`)
	if err != nil {
		return Overview{}, err
	}
	ov := newOverview(nil, nil)
	var state string
	var count int
	_, err = pgx.ForEachRow(rows, []any{&state, &count}, func() error {
		ov.CountsByState[state] = count
		if isOpenState(state) {
			ov.Open += count
		}
		return nil
	})
	if err != nil {
		return Overview{}, err
	}
	err = s.pool.QueryRow(ctx,
		`SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM (a.verified_at - i.first_seen))::float8)
		 FROM incidents i
		 JOIN LATERAL (
		     SELECT ra.outcome, ra.verified_at FROM remediation_actions ra
		     WHERE ra.incident_id = i.id
		     ORDER BY ra.created_at DESC, ra.id DESC
		     LIMIT 1
		 ) a ON true
		 WHERE a.outcome = 'resolved' AND a.verified_at IS NOT NULL AND i.first_seen >= $1`, since,
	).Scan(&ov.MTTRMedianSeconds)
	if err != nil {
		return Overview{}, err
	}
	return ov, nil
}
