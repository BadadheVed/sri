package store

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"time"
)

type memSetting struct {
	value     json.RawMessage
	updatedBy string
	updatedAt time.Time
}

func (s *MemoryStore) GetSetting(ctx context.Context, key string) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.settings[key]
	if !ok {
		return nil, false, nil
	}
	return bytes.Clone(v.value), true, nil
}

func (s *MemoryStore) PutSetting(ctx context.Context, key string, value json.RawMessage, updatedBy string) error {
	if err := validateJSON(value); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings[key] = memSetting{value: bytes.Clone(value), updatedBy: updatedBy, updatedAt: time.Now().UTC()}
	return nil
}

func copyCredential(c Credential) Credential {
	c.Ciphertext, c.Nonce = bytes.Clone(c.Ciphertext), bytes.Clone(c.Nonce)
	return c
}

func (s *MemoryStore) GetCredential(ctx context.Context, name string) (Credential, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.credentials[name]
	if !ok {
		return Credential{}, false, nil
	}
	return copyCredential(c), true, nil
}

func (s *MemoryStore) PutCredential(ctx context.Context, name string, ciphertext, nonce []byte, keyVersion int, last4, updatedBy string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentials[name] = copyCredential(Credential{
		CredentialMeta: CredentialMeta{Name: name, Last4: last4, KeyVersion: keyVersion, UpdatedAt: time.Now().UTC()},
		Ciphertext:     ciphertext, Nonce: nonce,
	})
	return nil
}

func (s *MemoryStore) DeleteCredential(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.credentials, name)
	return nil
}

func (s *MemoryStore) ListCredentialMeta(ctx context.Context) ([]CredentialMeta, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CredentialMeta, 0, len(s.credentials))
	for _, c := range s.credentials {
		out = append(out, c.CredentialMeta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *MemoryStore) WriteSystemAudit(ctx context.Context, actor, eventType string, detail map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.AuditEntries = append(s.AuditEntries, memAuditEntry{
		EventType: eventType, Detail: detail, Actor: actor, CreatedAt: time.Now().UTC(),
	})
	return nil
}
