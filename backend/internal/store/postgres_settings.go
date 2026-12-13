package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const credentialWriteLockKey int64 = 0x5a67_0004_0002

type settingsDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type settingsTxKey struct{ store *PostgresStore }

func (s *PostgresStore) settingsDB(ctx context.Context) settingsDB {
	if tx, ok := ctx.Value(settingsTxKey{s}).(pgx.Tx); ok {
		return tx
	}
	return s.pool
}

func (s *PostgresStore) UpdateCredentialSnapshot(ctx context.Context, update func(context.Context) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Serialize even the first update, when there is no settings row to lock.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, credentialWriteLockKey); err != nil {
			return err
		}
		return update(context.WithValue(ctx, settingsTxKey{s}, tx))
	})
}

func (s *PostgresStore) ReadCredentialSnapshot(ctx context.Context, key string, names []string) (json.RawMessage, map[string]Credential, error) {
	// Every row comes from the same statement snapshot. Keep a row even if
	// there are no saved secrets so the public setting can still be read.
	rows, err := s.settingsDB(ctx).Query(ctx,
		`SELECT (SELECT value FROM app_settings WHERE key = $1), c.name, c.ciphertext, c.nonce, c.key_version
		 FROM (VALUES (1)) AS snapshot
		 LEFT JOIN credentials c ON c.name = ANY($2::text[])`, key, names)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var raw []byte
	credentials := make(map[string]Credential, len(names))
	for rows.Next() {
		var c Credential
		var name *string
		var version *int
		if err := rows.Scan(&raw, &name, &c.Ciphertext, &c.Nonce, &version); err != nil {
			return nil, nil, err
		}
		if name != nil {
			c.Name, c.KeyVersion = *name, *version
			credentials[c.Name] = c
		}
	}
	return json.RawMessage(raw), credentials, rows.Err()
}

func (s *PostgresStore) GetSetting(ctx context.Context, key string) (json.RawMessage, bool, error) {
	var raw []byte
	err := s.settingsDB(ctx).QueryRow(ctx, `SELECT value FROM app_settings WHERE key = $1`, key).Scan(&raw)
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
	_, err := s.settingsDB(ctx).Exec(ctx,
		`INSERT INTO app_settings (key, value, updated_by) VALUES ($1,$2,$3)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		key, []byte(value), nullIfEmpty(updatedBy))
	return err
}

func (s *PostgresStore) GetCredential(ctx context.Context, name string) (Credential, bool, error) {
	var c Credential
	err := s.settingsDB(ctx).QueryRow(ctx,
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
	_, err := s.settingsDB(ctx).Exec(ctx,
		`INSERT INTO credentials (name, ciphertext, nonce, key_version, last4, updated_by) VALUES ($1,$2,$3,$4,$5,$6)
		 ON CONFLICT (name) DO UPDATE SET ciphertext = EXCLUDED.ciphertext, nonce = EXCLUDED.nonce,
		   key_version = EXCLUDED.key_version, last4 = EXCLUDED.last4, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		name, ciphertext, nonce, keyVersion, last4, nullIfEmpty(updatedBy))
	return err
}

func (s *PostgresStore) DeleteCredential(ctx context.Context, name string) error {
	_, err := s.settingsDB(ctx).Exec(ctx, `DELETE FROM credentials WHERE name = $1`, name)
	return err
}

// ListCredentialMeta never selects ciphertext or nonce.
func (s *PostgresStore) ListCredentialMeta(ctx context.Context) ([]CredentialMeta, error) {
	rows, err := s.settingsDB(ctx).Query(ctx,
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
	_, err = s.settingsDB(ctx).Exec(ctx,
		`INSERT INTO audit_log (incident_id, event_type, detail, actor) VALUES (NULL,$1,$2,$3)`,
		eventType, raw, nullIfEmpty(actor))
	return err
}
