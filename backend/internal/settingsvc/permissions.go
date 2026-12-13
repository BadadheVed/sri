package settingsvc

import (
	"context"
	"sort"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
)

// Effective states for an action.
const (
	EffectiveAuto     = "auto"
	EffectiveApproval = "approval"
	EffectiveDisabled = "disabled"
)

type ActionPermission struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Enabled   bool   `json:"enabled"`
	Effective string `json:"effective"`
	// ApprovalOnly: the action asks a human even in auto mode.
	ApprovalOnly bool `json:"approval_only"`
}

type ReadToolPermission struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type PermissionsSettings struct {
	Actions     []ActionPermission   `json:"actions"`
	ReadTools   []ReadToolPermission `json:"read_tools"`
	SafetyFloor []string             `json:"safety_floor"`
	// ReadToolsEnforced is false when no runtime-config token is configured:
	// ai/ then never fetches the permissions, so the read-tool switches change
	// nothing (the action switches are enforced by the backend either way).
	ReadToolsEnforced bool `json:"read_tools_enforced"`
}

func (s *Service) Permissions(ctx context.Context) (PermissionsSettings, error) {
	st, err := s.load(ctx)
	if err != nil {
		return PermissionsSettings{}, err
	}
	out := permissionsSettings(st)
	out.ReadToolsEnforced = s.env.RuntimeConfigToken
	return out, nil
}

func permissionsSettings(st state) PermissionsSettings {
	enabled := toSet(st.actions)
	mode := gate.Mode(st.remediation.Mode)
	out := PermissionsSettings{SafetyFloor: gate.SafetyFloorActions()}
	for _, spec := range analyze.Catalog() {
		name := spec.Name
		eff := EffectiveDisabled
		if enabled[name] {
			// Ask the gate rather than re-deriving its rule.
			eff = EffectiveApproval
			if !gate.Evaluate(name, mode).RequiresApproval {
				eff = EffectiveAuto
			} else if spec.NeedsEvictedPod {
				// Never asks a human (one question per evicted pod would be the
				// noise it removes): outside auto mode it neither runs nor waits.
				eff = EffectiveDisabled
			}
		}
		out.Actions = append(out.Actions, ActionPermission{Name: name, Label: spec.Label, Enabled: enabled[name], Effective: eff, ApprovalOnly: spec.ApprovalOnly})
	}
	tools := toSet(st.readTools)
	for _, name := range readTools {
		out.ReadTools = append(out.ReadTools, ReadToolPermission{Name: name, Enabled: tools[name]})
	}
	return out
}

// SetPermissions stores exactly the named actions and read tools as enabled
// (nil or empty switches everything off). Unknown names, safety-floor actions
// and "none" are rejected before anything is written.
func (s *Service) SetPermissions(ctx context.Context, actorUserID string, enabledActions, enabledReadTools []string) error {
	actions, err := validateActionNames(enabledActions)
	if err != nil {
		return err
	}
	tools, err := validateReadToolNames(enabledReadTools)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.load(ctx)
	if err != nil {
		return err
	}
	value := permissionsValue{EnabledActions: &actions, EnabledReadTools: &tools}

	var undo undoLog
	if err := s.putSetting(ctx, &undo, keyPermissions, value, actorUserID); err != nil {
		return undo.fail(ctx, "permissions update", err)
	}
	actionsAdded, actionsRemoved := diff(cur.actions, actions)
	toolsAdded, toolsRemoved := diff(cur.readTools, tools)
	detail := map[string]any{
		"actions_added":      actionsAdded,
		"actions_removed":    actionsRemoved,
		"read_tools_added":   toolsAdded,
		"read_tools_removed": toolsRemoved,
	}
	if err := s.commit(ctx, undo, actorUserID, "settings_permissions_updated", detail); err != nil {
		return err
	}

	cur.actions, cur.readTools = actions, tools
	s.holder.Set(cur.policy())
	return nil
}

func toSet(names []string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

// diff returns what next adds to and removes from prev, sorted, each non-nil
// so the audit detail always renders [] rather than null.
func diff(prev, next []string) (added, removed []string) {
	added, removed = []string{}, []string{}
	p, n := toSet(prev), toSet(next)
	for _, name := range next {
		if !p[name] {
			added = append(added, name)
		}
	}
	for _, name := range prev {
		if !n[name] {
			removed = append(removed, name)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}
