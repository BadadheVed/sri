package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// approvalColumns is the RETURNING / SELECT list that approvalRow scans.
const approvalColumns = `action_id::text, incident_id::text, context, state, COALESCE(decided_by, ''), decided_at, expires_at, chosen_params`

// Only actions whose approval transitioned in this statement can be finalized.
// The data-modifying CTEs run in the same transaction as the state change.
const finalizeExpiredActions = `
	RETURNING action_id, incident_id
), failed_actions AS (
	UPDATE remediation_actions AS a SET status = 'failed', outcome = 'not_executed'
	FROM expired WHERE a.id = expired.action_id AND a.outcome IS NULL AND a.executed_at IS NULL
)`

const auditTTLExpiries = `, audited_expiries AS (
	INSERT INTO audit_log (incident_id, event_type, detail)
	SELECT incident_id, 'approval_expired', jsonb_build_object('action_id', action_id, 'reason', 'ttl')
	FROM expired
)`

func scanApproval(row pgx.Row) (ParkedApproval, error) {
	var p ParkedApproval
	var raw, chosen []byte
	if err := row.Scan(&p.ActionID, &p.IncidentID, &raw, &p.State, &p.DecidedBy, &p.DecidedAt, &p.ExpiresAt, &chosen); err != nil {
		return ParkedApproval{}, err
	}
	p.Context = raw
	if chosen != nil {
		p.ChosenParams = chosen
	}
	p.DecidedAt = utcPtr(p.DecidedAt)
	p.ExpiresAt = utc(p.ExpiresAt)
	return p, nil
}

func (s *PostgresStore) ParkApproval(ctx context.Context, actionID, incidentID string, contextJSON []byte, expiresAt time.Time) error {
	if err := validateParkContext(contextJSON); err != nil {
		return err
	}
	// The primary key refuses a second park of the same action and the two
	// foreign keys refuse an unknown action or incident; none of them
	// overwrites anything.
	_, err := s.pool.Exec(ctx,
		`INSERT INTO pending_approvals (action_id, incident_id, context, expires_at) VALUES ($1,$2,$3,$4)`,
		actionID, incidentID, contextJSON, dbTime(expiresAt),
	)
	return err
}

func (s *PostgresStore) AbandonApproval(ctx context.Context, actionID string) error {
	_, err := s.pool.Exec(ctx,
		`WITH expired AS (
			UPDATE pending_approvals SET state = 'expired' WHERE action_id = $1 AND state = 'pending'`+
			finalizeExpiredActions+` SELECT action_id FROM expired`,
		actionID,
	)
	if pgErrCode(err) == pgInvalidText {
		return nil // not even a UUID: nothing is parked under it
	}
	return err
}

// DecideApproval claims the decision with ONE conditional UPDATE. Postgres
// serialises concurrent claims on the row lock: the first commits, the others
// re-check the WHERE clause against the new row and update nothing. The
// approvals audit row is inserted in the same transaction, for the winner
// only, so a decision and its row exist together or not at all.
func (s *PostgresStore) DecideApproval(ctx context.Context, actionID, decidedBy, decision string, chosenParams json.RawMessage, now time.Time) (DecideResult, error) {
	if err := validateDecision(decision); err != nil {
		return DecideResult{}, err
	}
	if err := validateChosenParams(chosenParams); err != nil {
		return DecideResult{}, err
	}
	// nil is sent as SQL NULL; the choice is written by the claim itself, so
	// only the winner's lands.
	var chosen []byte
	if chosenParams != nil {
		chosen = []byte(chosenParams)
	}
	if err := validateNow(now); err != nil {
		return DecideResult{}, err
	}
	now = dbTime(now)
	// READ COMMITTED is part of the design, not the server default we happen
	// to get: a loser blocks on the winner's row lock and, once the winner
	// commits, the UPDATE re-evaluates the WHERE clause on the new row version
	// and matches nothing. REPEATABLE READ and SERIALIZABLE would fail that
	// loser with SQLSTATE 40001 instead of letting it report already_decided.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return DecideResult{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op once committed

	won, err := scanApproval(tx.QueryRow(ctx,
		`UPDATE pending_approvals SET state = $2, decided_by = $3, decided_at = $4, chosen_params = $5
		 WHERE action_id = $1 AND state = 'pending' AND expires_at > $4
		 RETURNING `+approvalColumns,
		actionID, decision, decidedBy, now, chosen,
	))
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx,
			`INSERT INTO approvals (remediation_action_id, decided_by, decision, decided_at) VALUES ($1,$2,$3,$4)`,
			actionID, decidedBy, decision, now,
		); err != nil {
			return DecideResult{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return DecideResult{}, err
		}
		return DecideResult{Outcome: DecideWon, Approval: won}, nil
	case pgErrCode(err) == pgInvalidText:
		return DecideResult{Outcome: DecideNotFound}, nil // not a UUID, so not an action we parked
	case !errors.Is(err, pgx.ErrNoRows):
		return DecideResult{}, err
	}

	// The claim updated nothing. Read the row to say why; each read is a fresh
	// statement, so it sees whatever a racing winner committed. At most two
	// reads: the second only happens when marking an overdue row expired
	// matched nothing because somebody else got to the row first, and a row
	// that has left "pending" never goes back.
	for attempt := 0; attempt < 2; attempt++ {
		p, err := scanApproval(tx.QueryRow(ctx,
			`SELECT `+approvalColumns+` FROM pending_approvals WHERE action_id = $1`, actionID))
		if errors.Is(err, pgx.ErrNoRows) {
			return DecideResult{Outcome: DecideNotFound}, nil
		}
		if err != nil {
			return DecideResult{}, err
		}
		switch {
		case p.State == ApprovalApproved || p.State == ApprovalDenied:
			return DecideResult{Outcome: DecideAlreadyDecided, Approval: p}, nil
		case p.State == "expired":
			return DecideResult{Outcome: DecideExpired, Approval: p}, nil
		case p.State == "pending" && !p.ExpiresAt.After(now):
			// Past its time but nobody has swept it yet: mark it expired now.
			tag, err := tx.Exec(ctx,
				`WITH expired AS (
					UPDATE pending_approvals SET state = 'expired' WHERE action_id = $1 AND state = 'pending' AND expires_at <= $2`+
					finalizeExpiredActions+auditTTLExpiries+` SELECT action_id FROM expired`,
				actionID, now,
			)
			if err != nil {
				return DecideResult{}, err
			}
			if tag.RowsAffected() == 0 {
				continue // decided (or expired) in the meantime: classify the new row
			}
			if err := tx.Commit(ctx); err != nil {
				return DecideResult{}, err
			}
			p.State = "expired"
			return DecideResult{Outcome: DecideExpired, Approval: p}, nil
		}
		// Pending and unexpired although the claim found nothing: ParkApproval
		// committed between the claim and this read. A click only exists after
		// ParkApproval returned, so the Slack flow cannot get here.
		break
	}
	return DecideResult{}, errors.New("approval " + actionID + " could not be claimed or classified")
}

func (s *PostgresStore) GetApproval(ctx context.Context, actionID string) (ParkedApproval, error) {
	p, err := scanApproval(s.pool.QueryRow(ctx,
		`SELECT `+approvalColumns+` FROM pending_approvals WHERE action_id = $1`, actionID))
	switch {
	case errors.Is(err, pgx.ErrNoRows), pgErrCode(err) == pgInvalidText:
		return ParkedApproval{}, ErrNotFound // not a UUID cannot be parked either
	case err != nil:
		return ParkedApproval{}, err
	}
	return p, nil
}

func (s *PostgresStore) ExpireStale(ctx context.Context, now time.Time) ([]ExpiredApproval, error) {
	if err := validateNow(now); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`WITH expired AS (
			UPDATE pending_approvals SET state = 'expired' WHERE state = 'pending' AND expires_at <= $1`+
			finalizeExpiredActions+auditTTLExpiries+` SELECT action_id::text, incident_id::text FROM expired`, dbTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var expired []ExpiredApproval
	for rows.Next() {
		var e ExpiredApproval
		if err := rows.Scan(&e.ActionID, &e.IncidentID); err != nil {
			return nil, err
		}
		expired = append(expired, e)
	}
	return expired, rows.Err()
}

func (s *PostgresStore) PendingApprovalCount(ctx context.Context, now time.Time) (int, error) {
	if err := validateNow(now); err != nil {
		return 0, err
	}
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM pending_approvals WHERE state = 'pending' AND expires_at > $1`, dbTime(now)).Scan(&n)
	return n, err
}
