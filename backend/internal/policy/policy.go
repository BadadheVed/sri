// Package policy holds the runtime remediation policy. It exists apart from
// settingsvc (which writes it) and reconcile (which reads it) so neither has
// to import the other.
package policy

import (
	"sync/atomic"

	"sre-platform/backend/internal/analyze"
	"sre-platform/backend/internal/gate"
)

// DefaultMaxAuto is the cap used by FailClosed and by the settings service
// when the configured one is out of range; it matches the env default.
const DefaultMaxAuto = 5

// RemediationActions returns the switchable remediation actions in display
// order, as a new slice. They come from analyze.Catalog (the ValidActions set
// minus "none"); the safety-floor actions are deliberately not in it: those
// are never switchable.
func RemediationActions() []string {
	cat := analyze.Catalog()
	names := make([]string, len(cat))
	for i, s := range cat {
		names[i] = s.Name
	}
	return names
}

func isRemediationAction(name string) bool {
	return name != analyze.ActionNone && analyze.ValidActions[name]
}

// Policy is immutable by convention: New and Holder copy EnabledActions on
// the way in and out, so no caller can mutate the policy another goroutine
// is reading.
type Policy struct {
	Mode           gate.Mode       // gate.ModeAuto | gate.ModeManual
	MaxAuto        int             // max automatic remediations per incident group (1..20)
	EnabledActions map[string]bool // keys: action names from analyze.Catalog
}

// ActionEnabled reports whether the operator has switched the action on.
// Anything outside the catalog is never enabled, even if a
// caller smuggled it into the map.
func (p Policy) ActionEnabled(name string) bool {
	return isRemediationAction(name) && p.EnabledActions[name]
}

// FailClosed is what applies when no policy has been loaded: approval is
// required for everything and no action is enabled.
func FailClosed() Policy {
	return Policy{Mode: gate.ModeManual, MaxAuto: DefaultMaxAuto, EnabledActions: map[string]bool{}}
}

// New copies enabled into a Policy. It does not validate: the caller (the
// settings service) has already done so, and ActionEnabled ignores unknown
// names regardless.
func New(mode gate.Mode, maxAuto int, enabled []string) Policy {
	m := make(map[string]bool, len(enabled))
	for _, name := range enabled {
		m[name] = true
	}
	return Policy{Mode: mode, MaxAuto: maxAuto, EnabledActions: m}
}

// clone always returns a non-nil map so a caller holding a snapshot can write
// to it without panicking.
func (p Policy) clone() Policy {
	m := make(map[string]bool, len(p.EnabledActions))
	for k, v := range p.EnabledActions {
		m[k] = v
	}
	p.EnabledActions = m
	return p
}

// Source is what the reconciler depends on.
type Source interface{ Snapshot() Policy }

// Holder publishes the current Policy to concurrent readers. The zero value
// is usable and reads as FailClosed.
type Holder struct {
	p atomic.Pointer[Policy]
}

func NewHolder(initial Policy) *Holder {
	h := &Holder{}
	h.Set(initial)
	return h
}

func (h *Holder) Set(p Policy) {
	c := p.clone()
	h.p.Store(&c)
}

// Snapshot returns a private copy: callers may keep or modify it freely.
func (h *Holder) Snapshot() Policy {
	if p := h.p.Load(); p != nil {
		return p.clone()
	}
	return FailClosed()
}
