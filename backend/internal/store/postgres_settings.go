package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

func (s *PostgresStore) GetSetting(ctx context.Context, key string) (json.RawMessage, bool, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `SELECT value FROM app_settings WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return json.RawMessage(raw), true, nil
}

func (s *PostgresStore) PutSetting(ctx context.Context, key string, value json.RawMessage, updatedBy string) error {
	if err := validateJSON(value); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO app_settings (key, value, updated_by) VALUES ($1,$2,$3)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		key, []byte(value), nullIfEmpty(updatedBy))
	return err
}

func (s *PostgresStore) GetCredential(ctx context.Context, name string) (Credential, bool, error) {
	var c Credential
	err := s.pool.QueryRow(ctx,
		`SELECT name, last4, key_version, updated_at, ciphertext, nonce FROM credentials WHERE name = $1`, name,
	).Scan(&c.Name, &c.Last4, &c.KeyVersion, &c.UpdatedAt, &c.Ciphertext, &c.Nonce)
	if errors.Is(err, pgx.ErrNoRows) {
		return Credential{}, false, nil
	}
	if err != nil {
		return Credential{}, false, err
	}
	c.UpdatedAt = utc(c.UpdatedAt)
	return c, true, nil
}

func (s *PostgresStore) PutCredential(ctx context.Context, name string, ciphertext, nonce []byte, keyVersion int, last4, updatedBy string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO credentials (name, ciphertext, nonce, key_version, last4, updated_by) VALUES ($1,$2,$3,$4,$5,$6)
		 ON CONFLICT (name) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, nonce = EXCLUDED.nonce,
		   key_version = EXCLUDED.key_version, last4 = EXCLUDED.last4, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		name, ciphertext, nonce, keyVersion, last4, nullIfEmpty(updatedBy))
	return err
}

func (s *PostgresStore) DeleteCredential(ctx context.Context, name string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM credentials WHERE name = $1`, name)
	return err
}

// ListCredentialMeta never selects ciphertext or nonce.
func (s *PostgresStore) ListCredentialMeta(ctx context.Context) ([]CredentialMeta, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT name, last4, key_version, updated_at FROM credentials ORDER BY name COLLATE "C"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CredentialMeta
	for rows.Next() {
		var m CredentialMeta
		if err := rows.Scan(&m.Name, &m.Last4, &m.KeyVersion, &m.UpdatedAt); err != nil {
			return nil, err
		}
		m.UpdatedAt = utc(m.UpdatedAt)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) WriteSystemAudit(ctx context.Context, actor, eventType string, detail map[string]any) error {
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx,
		`INSERT INTO audit_log (incident_id, event_type, detail, actor) VALUES (NULL,$1,$2,$3)`,
		eventType, raw, nullIfEmpty(actor))
	return err
}
