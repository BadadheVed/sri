package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// CredentialMeta is everything that may be shown about a stored credential.
// It deliberately has no byte-slice fields, so listing it cannot leak secrets.
type CredentialMeta struct {
	Name, Last4 string
	KeyVersion  int
	UpdatedAt   time.Time
}

type Credential struct {
	CredentialMeta
	Ciphertext, Nonce []byte `json:"-"` // never serialized
}

type SettingsStore interface {
	GetSetting(ctx context.Context, key string) (value json.RawMessage, found bool, err error)
	// PutSetting upserts a JSON value; updatedBy is a user id, or "" (stored NULL).
	PutSetting(ctx context.Context, key string, value json.RawMessage, updatedBy string) error
	GetCredential(ctx context.Context, name string) (Credential, bool, error)
	PutCredential(ctx context.Context, name string, ciphertext, nonce []byte, keyVersion int, last4, updatedBy string) error
	// DeleteCredential is idempotent.
	DeleteCredential(ctx context.Context, name string) error
	ListCredentialMeta(ctx context.Context) ([]CredentialMeta, error) // NEVER returns ciphertext
	// WriteSystemAudit records an event with no incident (incident_id NULL)
	// and the acting user in the actor column.
	WriteSystemAudit(ctx context.Context, actor, eventType string, detail map[string]any) error
}

// CredentialSnapshots is implemented by stores that can atomically publish
// settings and credentials across server processes.
type CredentialSnapshots interface {
	// UpdateCredentialSnapshot serializes writers. The callback must use the
	// provided context for settings operations so they share the transaction.
	UpdateCredentialSnapshot(ctx context.Context, update func(context.Context) error) error
	ReadCredentialSnapshot(ctx context.Context, key string, names []string) (json.RawMessage, map[string]Credential, error)
}

// validateJSON is checked by both implementations so the in-memory fake
// rejects what a JSONB column would.
func validateJSON(value json.RawMessage) error {
	if !json.Valid(value) {
		return errors.New("setting value is not valid JSON")
	}
	return nil
}
