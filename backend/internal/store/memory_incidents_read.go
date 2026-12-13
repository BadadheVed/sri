package store

import (
	"context"
	"sort"
	"time"
)

func toActionRow(a memAction) ActionRow {
	return ActionRow{
		ID: a.ID, ActionType: a.ActionType, Status: a.Status, ApprovalReason: a.ApprovalReason, Outcome: a.Outcome,
		RequiresApproval: a.RequiresApproval, ExecutedAt: copyTime(a.ExecutedAt), VerifiedAt: copyTime(a.VerifiedAt),
		CreatedAt: a.CreatedAt,
	}
}

func copyTime(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

// latestActionLocked returns the incident's newest action; the caller holds s.mu.
func (s *MemoryStore) latestActionLocked(incidentID string) (memAction, bool) {
	var (
		best  memAction
		found bool
	)
	for _, a := range s.Actions {
		if a.IncidentID == incidentID && (!found || a.seq > best.seq) {
			best, found = a, true
		}
	}
	return best, found
}

// latestDecisionLocked is the newest approval decision for an action, or "".
func (s *MemoryStore) latestDecisionLocked(actionID string) string {
	decision := ""
	for _, ap := range s.Approvals {
		if ap.ActionID == actionID {
			decision = ap.Decision
		}
	}
	return decision
}

func (s *MemoryStore) summaryLocked(inc Incident) IncidentSummary {
	a, ok := s.latestActionLocked(inc.ID)
	if !ok {
		return newSummary(inc, nil, "")
	}
	row := toActionRow(a)
	return newSummary(inc, &row, s.latestDecisionLocked(a.ID))
}

// summariesLocked returns every incident (optionally one namespace) newest first.
func (s *MemoryStore) summariesLocked(namespace string) []IncidentSummary {
	out := make([]IncidentSummary, 0, len(s.Incidents))
	for _, inc := range s.Incidents {
		if namespace != "" && inc.Namespace != namespace {
			continue
		}
		out = append(out, s.summaryLocked(inc))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func (s *MemoryStore) ListIncidents(ctx context.Context, f IncidentFilter) ([]IncidentSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := normalizeLimit(f.Limit)
	var out []IncidentSummary
	for _, sum := range s.summariesLocked(f.Namespace) {
		if f.State != "" && sum.State != f.State {
			continue
		}
		out = append(out, sum)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *MemoryStore) IncidentDetail(ctx context.Context, id string) (IncidentDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inc, ok := s.Incidents[id]
	if !ok {
		return IncidentDetail{}, ErrNotFound
	}
	d := IncidentDetail{IncidentSummary: s.summaryLocked(inc)}

	actions := make([]memAction, 0)
	mine := map[string]bool{}
	for _, a := range s.Actions {
		if a.IncidentID == id {
			actions = append(actions, a)
			mine[a.ID] = true
		}
	}
	sort.Slice(actions, func(i, j int) bool { return actions[i].seq < actions[j].seq })
	for _, a := range actions {
		d.Actions = append(d.Actions, toActionRow(a))
	}
	for _, ap := range s.Approvals {
		if mine[ap.ActionID] {
			decidedAt := ap.DecidedAt
			d.Approvals = append(d.Approvals, ApprovalRow{ActionID: ap.ActionID, DecidedBy: ap.DecidedBy, Decision: ap.Decision, DecidedAt: &decidedAt})
		}
	}
	for _, e := range s.AuditEntries {
		if e.IncidentID == id {
			d.AuditEvents = append(d.AuditEvents, AuditRow{EventType: e.EventType, Detail: e.Detail, Actor: e.Actor, CreatedAt: e.CreatedAt})
		}
	}
	return d, nil
}

func (s *MemoryStore) OverviewStats(ctx context.Context, since time.Time) (Overview, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var durations []float64
	for _, inc := range s.Incidents {
		a, ok := s.latestActionLocked(inc.ID)
		if !ok || a.Outcome != "resolved" || a.VerifiedAt == nil || inc.FirstSeen.Before(since) {
			continue
		}
		durations = append(durations, a.VerifiedAt.Sub(inc.FirstSeen).Seconds())
	}
	return newOverview(s.summariesLocked(""), median(durations)), nil
}
