package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

func (s *MemoryStore) ParkApproval(ctx context.Context, actionID, incidentID string, contextJSON []byte, expiresAt time.Time) error {
	if err := validateParkContext(contextJSON); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.Actions[actionID]; !ok {
		return fmt.Errorf("unknown action id %q", actionID)
	}
	if _, ok := s.Incidents[incidentID]; !ok {
		return fmt.Errorf("unknown incident id %q", incidentID)
	}
	if _, ok := s.parked[actionID]; ok {
		return fmt.Errorf("an approval is already parked for action %q", actionID)
	}
	s.parked[actionID] = ParkedApproval{
		ActionID: actionID, IncidentID: incidentID,
		Context:   append(json.RawMessage(nil), contextJSON...),
		State:     "pending",
		ExpiresAt: dbTime(expiresAt),
	}
	return nil
}

func (s *MemoryStore) AbandonApproval(ctx context.Context, actionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.parked[actionID]; ok && p.State == "pending" {
		s.expireApprovalLocked(p, false)
	}
	return nil
}

func (s *MemoryStore) DecideApproval(ctx context.Context, actionID, decidedBy, decision string, chosenParams json.RawMessage, now time.Time) (DecideResult, error) {
	if err := validateDecision(decision); err != nil {
		return DecideResult{}, err
	}
	if err := validateChosenParams(chosenParams); err != nil {
		return DecideResult{}, err
	}
	if err := validateNow(now); err != nil {
		return DecideResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.parked[actionID]
	if !ok {
		return DecideResult{Outcome: DecideNotFound}, nil
	}
	now = dbTime(now)
	switch {
	case p.State == "pending" && p.ExpiresAt.After(now):
		p.State, p.DecidedBy, p.DecidedAt = decision, decidedBy, &now
		if chosenParams != nil {
			p.ChosenParams = append(json.RawMessage(nil), chosenParams...)
		}
		s.parked[actionID] = p
		// Same effect as RecordApprovalDecision, for the winner only.
		a := s.Actions[actionID]
		a.Status = decision
		s.Actions[actionID] = a
		s.Approvals = append(s.Approvals, memApproval{ActionID: actionID, DecidedBy: decidedBy, Decision: decision, DecidedAt: now})
		return DecideResult{Outcome: DecideWon, Approval: cloneParked(p)}, nil
	case p.State == ApprovalApproved || p.State == ApprovalDenied:
		return DecideResult{Outcome: DecideAlreadyDecided, Approval: cloneParked(p)}, nil
	case p.State == "pending": // past its expires_at
		s.expireApprovalLocked(p, true)
		p.State = "expired"
		return DecideResult{Outcome: DecideExpired, Approval: cloneParked(p)}, nil
	default: // already expired
		return DecideResult{Outcome: DecideExpired, Approval: cloneParked(p)}, nil
	}
}

func (s *MemoryStore) GetApproval(ctx context.Context, actionID string) (ParkedApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.parked[actionID]
	if !ok {
		return ParkedApproval{}, ErrNotFound
	}
	return cloneParked(p), nil
}

func (s *MemoryStore) ExpireStale(ctx context.Context, now time.Time) ([]ExpiredApproval, error) {
	if err := validateNow(now); err != nil {
		return nil, err
	}
	now = dbTime(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	var expired []ExpiredApproval
	for _, p := range s.parked {
		if p.State == "pending" && !p.ExpiresAt.After(now) {
			s.expireApprovalLocked(p, true)
			expired = append(expired, ExpiredApproval{ActionID: p.ActionID, IncidentID: p.IncidentID})
		}
	}
	return expired, nil
}

func (s *MemoryStore) expireApprovalLocked(p ParkedApproval, auditTTL bool) {
	p.State = "expired"
	s.parked[p.ActionID] = p
	a := s.Actions[p.ActionID]
	if a.Outcome == "" && a.ExecutedAt == nil {
		a.Status, a.Outcome = "failed", "not_executed"
		s.Actions[p.ActionID] = a
	}
	if auditTTL {
		s.AuditEntries = append(s.AuditEntries, memAuditEntry{
			IncidentID: p.IncidentID, EventType: "approval_expired", CreatedAt: time.Now().UTC(),
			Detail: map[string]any{"action_id": p.ActionID, "reason": "ttl"},
		})
	}
}

func (s *MemoryStore) PendingApprovalCount(ctx context.Context, now time.Time) (int, error) {
	if err := validateNow(now); err != nil {
		return 0, err
	}
	now = dbTime(now)
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.parked {
		if p.State == "pending" && p.ExpiresAt.After(now) {
			n++
		}
	}
	return n, nil
}

// cloneParked hands out a copy that shares no memory with the stored row.
func cloneParked(p ParkedApproval) ParkedApproval {
	p.Context = append(json.RawMessage(nil), p.Context...)
	if p.ChosenParams != nil {
		p.ChosenParams = append(json.RawMessage(nil), p.ChosenParams...)
	}
	p.DecidedAt = copyTime(p.DecidedAt)
	return p
}
