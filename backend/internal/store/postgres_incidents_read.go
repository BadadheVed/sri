package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each incident joins its latest remediation action and that action's latest
// approval decision. Latest means newest created_at, id as the tie-break.
const incidentSummarySQL = `
SELECT i.id::text, i.namespace, i.kind, i.name, COALESCE(i.failure_mode, ''), i.status, i.first_seen, i.last_seen,
       a.id::text, a.action_type, a.status, a.requires_approval, COALESCE(a.approval_reason, ''), COALESCE(a.outcome, ''),
       a.executed_at, a.verified_at, a.created_at,
       COALESCE(d.decision, '')
FROM incidents i
LEFT JOIN LATERAL (
    SELECT * FROM remediation_actions ra
    WHERE ra.incident_id = i.id
    ORDER BY ra.created_at DESC, ra.id DESC
    LIMIT 1
) a ON true
LEFT JOIN LATERAL (
    SELECT ap.decision FROM approvals ap
    WHERE ap.remediation_action_id = a.id
    ORDER BY ap.decided_at DESC NULLS LAST, ap.created_at DESC
    LIMIT 1
) d ON true`

func scanSummary(row pgx.Row) (IncidentSummary, error) {
	var (
		inc                       Incident
		aID, aType, aStatus       *string
		aRequires                 *bool
		aReason, aOutcome         string
		aExecuted, aVerified, aAt *time.Time
		decision                  string
	)
	if err := row.Scan(&inc.ID, &inc.Namespace, &inc.Kind, &inc.Name, &inc.FailureMode, &inc.Status, &inc.FirstSeen, &inc.LastSeen,
		&aID, &aType, &aStatus, &aRequires, &aReason, &aOutcome, &aExecuted, &aVerified, &aAt, &decision); err != nil {
		return IncidentSummary{}, err
	}
	inc.FirstSeen, inc.LastSeen = utc(inc.FirstSeen), utc(inc.LastSeen)

	var latest *ActionRow
	if aID != nil {
		latest = &ActionRow{
			ID: *aID, ActionType: *aType, Status: *aStatus, RequiresApproval: *aRequires,
			ApprovalReason: aReason, Outcome: aOutcome,
			ExecutedAt: utcPtr(aExecuted), VerifiedAt: utcPtr(aVerified), CreatedAt: utc(*aAt),
		}
	}
	return newSummary(inc, latest, decision), nil
}

// querySummaries returns summaries newest first. State is derived in Go (by
// DeriveState, shared with the memory store), so a state filter is applied
// while streaming rows and the limit counts only matching ones; without a
// state filter the limit goes to SQL.
func (s *PostgresStore) querySummaries(ctx context.Context, where string, args []any, state string, limit int) ([]IncidentSummary, error) {
	sql := incidentSummarySQL + where + ` ORDER BY i.last_seen DESC, i.id DESC`
	if limit > 0 && state == "" {
		sql += ` LIMIT ` + strconv.Itoa(limit)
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
		if state != "" && sum.State != state {
			continue
		}
		out = append(out, sum)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *PostgresStore) ListIncidents(ctx context.Context, f IncidentFilter) ([]IncidentSummary, error) {
	where, args := "", []any(nil)
	if f.Namespace != "" {
		where, args = ` WHERE i.namespace = $1`, []any{f.Namespace}
	}
	return s.querySummaries(ctx, where, args, f.State, normalizeLimit(f.Limit))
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
	summaries, err := s.querySummaries(ctx, "", nil, "", 0)
	if err != nil {
		return Overview{}, err
	}
	var mttr *float64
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
	).Scan(&mttr)
	if err != nil {
		return Overview{}, err
	}
	return newOverview(summaries, mttr), nil
}
