-- Product UI persistence: users and sessions, connected clusters, runtime
-- settings and encrypted credentials. The Helm migration Job re-applies every
-- file on each upgrade, so everything here is IF NOT EXISTS.

CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    -- NULL for users who only ever sign in through an OAuth provider.
    password_hash TEXT,
    role TEXT NOT NULL CHECK (role IN ('admin', 'viewer')),
    disabled_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Email is case-insensitive: Alice@x.io and alice@x.io are the same account.
CREATE UNIQUE INDEX IF NOT EXISTS users_email_lower_key ON users (lower(email));

CREATE TABLE IF NOT EXISTS oauth_identities (
    provider TEXT NOT NULL,
    subject TEXT NOT NULL,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (provider, subject)
);

-- Only sha256(token) is stored, so a database read cannot be replayed as a
-- session cookie.
CREATE TABLE IF NOT EXISTS sessions (
    token_hash BYTEA PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    user_agent TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS sessions_user_id_idx ON sessions (user_id);

CREATE TABLE IF NOT EXISTS clusters (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    environment TEXT NOT NULL CHECK (environment IN ('production', 'staging', 'development')),
    mode TEXT NOT NULL CHECK (mode IN ('in_cluster', 'agent')),
    status TEXT NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'connected', 'degraded', 'disconnected')),
    k8s_version TEXT NOT NULL DEFAULT '',
    node_count INT,
    last_seen TIMESTAMPTZ,
    -- sha256 of the agent bearer token; NULL for the in-cluster row.
    agent_token_hash BYTEA,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX IF NOT EXISTS clusters_name_key ON clusters (name);
-- The expression is constant, so a second in_cluster row cannot be inserted.
CREATE UNIQUE INDEX IF NOT EXISTS clusters_single_in_cluster ON clusters (mode) WHERE mode = 'in_cluster';
CREATE UNIQUE INDEX IF NOT EXISTS clusters_agent_token_hash_key ON clusters (agent_token_hash) WHERE agent_token_hash IS NOT NULL;

-- updated_by is the acting user's id as plain text (like audit_log.actor), not
-- a foreign key, so removing a user never blocks or rewrites settings history.
CREATE TABLE IF NOT EXISTS app_settings (
    key TEXT PRIMARY KEY,
    value JSONB NOT NULL,
    updated_by TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS credentials (
    name TEXT PRIMARY KEY,
    ciphertext BYTEA NOT NULL,
    nonce BYTEA NOT NULL,
    key_version INT NOT NULL,
    last4 TEXT NOT NULL DEFAULT '',
    updated_by TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Settings changes are audited without an incident; actor says who made them.
ALTER TABLE audit_log ADD COLUMN IF NOT EXISTS actor TEXT;

-- Incident reads list newest first and join each incident to its actions,
-- approvals and audit events.
CREATE INDEX IF NOT EXISTS incidents_last_seen_idx ON incidents (last_seen DESC);
CREATE INDEX IF NOT EXISTS remediation_actions_incident_idx ON remediation_actions (incident_id, created_at DESC);
CREATE INDEX IF NOT EXISTS approvals_action_idx ON approvals (remediation_action_id);
CREATE INDEX IF NOT EXISTS audit_log_incident_idx ON audit_log (incident_id, created_at);
