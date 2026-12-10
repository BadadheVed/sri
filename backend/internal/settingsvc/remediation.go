package settingsvc

import "context"

type RemediationInput struct {
	Mode                string
	MaxAutoRemediations int
}

type RemediationSettings struct {
	Mode                string `json:"mode"`
	MaxAutoRemediations int    `json:"max_auto_remediations"`
	Source              string `json:"source"` // "stored" | "default"
}

func (s *Service) Remediation(ctx context.Context) (RemediationSettings, error) {
	st, err := s.load(ctx)
	if err != nil {
		return RemediationSettings{}, err
	}
	return remediationSettings(st), nil
}

func remediationSettings(st state) RemediationSettings {
	src := "default"
	if st.remediationSet {
		src = "stored"
	}
	return RemediationSettings{Mode: st.remediation.Mode, MaxAutoRemediations: st.remediation.MaxAutoRemediations, Source: src}
}

// SetRemediation persists the new mode and cap, audits the change, then swaps
// the running policy. If either the write or the audit fails, the stored
// value is restored and the running policy is left alone.
func (s *Service) SetRemediation(ctx context.Context, actorUserID string, in RemediationInput) error {
	if err := validateRemediation(in); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.load(ctx)
	if err != nil {
		return err
	}
	next := remediationValue{Mode: in.Mode, MaxAutoRemediations: in.MaxAutoRemediations}

	var undo undoLog
	if err := s.putSetting(ctx, &undo, keyRemediation, next, actorUserID); err != nil {
		return undo.fail(ctx, "remediation update", err)
	}
	detail := map[string]any{
		"from": map[string]any{"mode": cur.remediation.Mode, "max_auto_remediations": cur.remediation.MaxAutoRemediations},
		"to":   map[string]any{"mode": next.Mode, "max_auto_remediations": next.MaxAutoRemediations},
	}
	if err := s.commit(ctx, undo, actorUserID, "settings_remediation_updated", detail); err != nil {
		return err
	}

	cur.remediation, cur.remediationSet = next, true
	s.holder.Set(cur.policy())
	return nil
}
