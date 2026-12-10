package store_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/store"
)

// Password hashes, agent token hashes and credential ciphertext must never
// reach a JSON response by accident, so the types themselves refuse to emit them.
func TestStoreTypes_SecretFieldsAreNeverMarshalled(t *testing.T) {
	now := time.Now()
	nodes := 3
	secrets := []struct{ field, value string }{
		{"PasswordHash", "bcrypt-hash-SECRET-1"},
		{"AgentTokenHash", "agent-token-hash-SECRET-2"},
		{"Ciphertext", "ciphertext-SECRET-3"},
		{"Nonce", "nonce-SECRET-4"},
	}

	values := map[string]any{
		"User": store.User{
			ID: "u1", Email: "a@example.com", DisplayName: "Ada", Role: "admin",
			PasswordHash: secrets[0].value, CreatedAt: now,
		},
		"Cluster": store.Cluster{
			ID: "c1", Name: "prod", Environment: "production", Mode: "agent", Status: "connected",
			NodeCount: &nodes, LastSeen: &now, CreatedAt: now, AgentTokenHash: []byte(secrets[1].value),
		},
		"Credential": store.Credential{
			CredentialMeta: store.CredentialMeta{Name: "slack_bot_token", Last4: "abcd", KeyVersion: 1, UpdatedAt: now},
			Ciphertext:     []byte(secrets[2].value),
			Nonce:          []byte(secrets[3].value),
		},
	}

	for typeName, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal %s: %v", typeName, err)
		}
		out := string(raw)
		for _, s := range secrets {
			// []byte marshals as base64, so check both spellings of the value
			// as well as the field name.
			for _, needle := range []string{s.value, base64.StdEncoding.EncodeToString([]byte(s.value)), `"` + s.field + `"`} {
				if strings.Contains(out, needle) {
					t.Errorf("%s JSON contains %q (%s): %s", typeName, needle, s.field, out)
				}
			}
		}
	}
}
