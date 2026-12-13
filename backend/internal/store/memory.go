// backend/internal/store/memory.go
package store

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type memAction struct {
	ID               string
	IncidentID       string
	ActionType       string
	Status           string
	RequiresApproval bool
	ApprovalReason   string
	Outcome          string
	CreatedAt        time.Time
	ExecutedAt       *time.Time
	VerifiedAt       *time.Time
	seq              int // creation order; "latest action" means highest seq
}

type memApproval struct {
	ActionID  string
	DecidedBy string
	Decision  string
	DecidedAt time.Time
}

type memAuditEntry struct {
	IncidentID string
	EventType  string
	Detail     map[string]any
	Actor      string
	CreatedAt  time.Time
}

type memDeadLetterEntry struct {
	IncidentID string
	Namespace  string
	Kind       string
	Name       string
	Reason     string
	Attempts   int
}

type MemoryStore struct {
	mu                   sync.Mutex
	seq                  int
	Incidents            map[string]Incident
	Actions              map[string]memAction
	Approvals            []memApproval
	AuditEntries         []memAuditEntry
	DeadLetterDispatches []memDeadLetterEntry

	// Product UI state (see memory_auth.go, memory_clusters.go,
	// memory_settings.go). Users is exported, like Incidents, so tests can
	// reach state that has no production method yet (e.g. a disabled user).
	Users       map[string]User
	sessions    map[string]memSession // keyed by string(token hash)
	oauth       map[string]string     // provider + "\x00" + subject -> user id
	clusters    map[string]Cluster
	settings    map[string]memSetting
	credentials map[string]Credential
	parked      map[string]ParkedApproval // durable approvals, keyed by action id (memory_approvals.go)
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		Incidents:   make(map[string]Incident),
		Actions:     make(map[string]memAction),
		Users:       make(map[string]User),
		sessions:    make(map[string]memSession),
		oauth:       make(map[string]string),
		clusters:    make(map[string]Cluster),
		settings:    make(map[string]memSetting),
		credentials: make(map[string]Credential),
		parked:      make(map[string]ParkedApproval),
	}
}

func (s *MemoryStore) nextID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%d", prefix, s.seq)
}

func (s *MemoryStore) CreatePendingIncident(ctx context.Context, namespace, kind, name string, firstSeen, lastSeen time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextID("incident")
	s.Incidents[id] = Incident{
		ID: id, Namespace: namespace, Kind: kind, Name: name,
		Status:    "pending_diagnosis",
		FirstSeen: firstSeen, LastSeen: lastSeen,
	}
	return id, nil
}

func (s *MemoryStore) RecordDiagnosis(ctx context.Context, incidentID, failureMode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	inc, ok := s.Incidents[incidentID]
	if !ok {
		return fmt.Errorf("unknown incident id %q", incidentID)
	}
	inc.FailureMode = failureMode
	inc.Status = "diagnosed"
	s.Incidents[incidentID] = inc
	return nil
}

func (s *MemoryStore) CreateRemediationAction(ctx context.Context, incidentID, actionType string, requiresApproval bool, reason string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextID("action")
	s.Actions[id] = memAction{
		ID: id, IncidentID: incidentID, ActionType: actionType,
		Status: "pending", RequiresApproval: requiresApproval, ApprovalReason: reason,
		CreatedAt: time.Now().UTC(), seq: s.seq,
	}
	return id, nil
}

func (s *MemoryStore) RecordApprovalDecision(ctx context.Context, actionID, decidedBy, decision string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Actions[actionID]
	if !ok {
		return fmt.Errorf("unknown action id %q", actionID)
	}
	if decision == "approved" {
		a.Status = "approved"
	} else {
		a.Status = "denied"
	}
	s.Actions[actionID] = a
	s.Approvals = append(s.Approvals, memApproval{ActionID: actionID, DecidedBy: decidedBy, Decision: decision, DecidedAt: time.Now().UTC()})
	return nil
}

func (s *MemoryStore) MarkExecuted(ctx context.Context, actionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Actions[actionID]
	if !ok {
		return fmt.Errorf("unknown action id %q", actionID)
	}
	now := time.Now().UTC()
	a.Status = "executed"
	a.ExecutedAt = &now
	s.Actions[actionID] = a
	return nil
}

func (s *MemoryStore) MarkVerified(ctx context.Context, actionID, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Actions[actionID]
	if !ok {
		return fmt.Errorf("unknown action id %q", actionID)
	}
	now := time.Now().UTC()
	a.Status = "verified"
	a.Outcome = outcome
	a.VerifiedAt = &now
	s.Actions[actionID] = a
	return nil
}

func (s *MemoryStore) MarkFailed(ctx context.Context, actionID, outcome string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.Actions[actionID]
	if !ok {
		return fmt.Errorf("unknown action id %q", actionID)
	}
	a.Status = "failed"
	a.Outcome = outcome
	s.Actions[actionID] = a
	return nil
}

func (s *MemoryStore) WriteAudit(ctx context.Context, incidentID, eventType string, detail map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.AuditEntries = append(s.AuditEntries, memAuditEntry{IncidentID: incidentID, EventType: eventType, Detail: detail, CreatedAt: time.Now().UTC()})
	return nil
}

func (s *MemoryStore) CreateDeadLetterDispatch(ctx context.Context, incidentID, namespace, kind, name, reason string, attempts int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.DeadLetterDispatches = append(s.DeadLetterDispatches, memDeadLetterEntry{
		IncidentID: incidentID, Namespace: namespace, Kind: kind, Name: name, Reason: reason, Attempts: attempts,
	})
	return nil
}
