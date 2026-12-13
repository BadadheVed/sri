// The backend API contract, in one place. Field names are the JSON keys the Go
// handlers send, so they stay snake_case. Timestamps are RFC 3339 strings.

export type Role = "admin" | "viewer";

export interface User {
  id: string;
  email: string;
  name: string;
  role: Role;
}

export interface Providers {
  password: boolean;
  github: boolean;
  google: boolean;
  signup_open: boolean;
  needs_setup: boolean;
}

export type ClusterEnvironment = "production" | "staging" | "development";
export type ClusterMode = "in_cluster" | "agent";
export type ClusterStatus = "pending" | "connected" | "degraded" | "disconnected";

export interface Cluster {
  id: string;
  name: string;
  environment: ClusterEnvironment;
  mode: ClusterMode;
  status: ClusterStatus;
  // "" until the cluster has reported a version.
  k8s_version: string;
  node_count: number | null;
  last_seen: string | null;
  created_at: string;
  // True only for the in-cluster cluster: incidents and topology exist only
  // for it today.
  data_available: boolean;
}

export interface CreatedCluster {
  cluster: Cluster;
  // Shown once. The backend stores only its hash.
  agent_token: string;
}

// Rotating returns only the new token; the cluster itself is unchanged.
export interface RotatedToken {
  agent_token: string;
}

export interface NewCluster {
  name: string;
  environment: ClusterEnvironment;
}

export type IncidentState =
  | "diagnosing"
  | "awaiting_approval"
  | "denied"
  | "executing"
  | "resolved"
  | "unresolved"
  | "no_action";

export interface IncidentSummary {
  id: string;
  namespace: string;
  kind: string;
  name: string;
  // "" when none.
  failure_mode: string;
  state: IncidentState;
  first_seen: string;
  last_seen: string;
  // The latest remediation action; "" and null when the incident has none.
  action_type: string;
  requires_approval: boolean | null;
  outcome: string;
}

export interface IncidentAction {
  id: string;
  action_type: string;
  status: string;
  requires_approval: boolean;
  approval_reason: string | null;
  outcome: string | null;
  executed_at: string | null;
  verified_at: string | null;
  created_at: string;
}

export interface IncidentApproval {
  action_id: string;
  decision: string;
  decided_by: string | null;
  decided_at: string | null;
}

export interface AuditEvent {
  event_type: string;
  detail: Record<string, unknown> | null;
  actor: string | null;
  created_at: string;
}

export interface IncidentDetail extends IncidentSummary {
  actions: IncidentAction[];
  approvals: IncidentApproval[];
  audit_events: AuditEvent[];
}

export interface IncidentFilter {
  state?: IncidentState;
  namespace?: string;
  // Default 50, maximum 200.
  limit?: number;
}

export type OverviewWindow = "24h" | "7d" | "30d";

export interface Overview {
  // Every state has a key, zero-filled.
  counts_by_state: Record<IncidentState, number>;
  open: number;
  // Median of first_seen to verified_at over resolved incidents; null when none.
  mttr_seconds_median: number | null;
  window: OverviewWindow;
}

export type RemediationMode = "auto" | "manual";

export interface RemediationUpdate {
  mode: RemediationMode;
  // 1 to 20.
  max_auto_remediations: number;
}

export interface RemediationSettings extends RemediationUpdate {
  // Read-only: whether the value was saved or is the built-in default.
  source: "stored" | "default";
}

export type EffectiveAction = "auto" | "approval" | "disabled";

export interface PermissionsSettings {
  // label: plain-language sentence from the backend's action catalog.
  // approval_only: asks a person on Slack even in auto mode (absent from an older backend).
  actions: { name: string; label?: string; enabled: boolean; effective: EffectiveAction; approval_only?: boolean }[];
  read_tools: { name: string; enabled: boolean }[];
  // Actions that always need a person. Read-only.
  safety_floor: string[];
  // false when the backend has no runtime config token, so the AI service never
  // reads the read-tool switches and uses every tool. Absent from an older
  // backend: treat a missing value as true so no false warning is shown.
  read_tools_enforced?: boolean;
}

// The PUT body lists the names that are switched on; everything else is off.
export interface PermissionsUpdate {
  enabled_actions: string[];
  enabled_read_tools: string[];
}

export interface SecretStatus {
  set: boolean;
  // "" unless the stored value is at least 12 characters.
  last4: string;
  source: "stored" | "env" | "none";
}

export interface CredentialsSettings {
  // False when the server has no encryption key; credential writes then fail
  // with 503 credentials_disabled.
  storage_enabled: boolean;
  llm: { provider: string; model: string; key: SecretStatus };
  slack: { channel: string; bot_token: SecretStatus; signing_secret: SecretStatus };
  langfuse: { host: string; public_key: string; secret_key: SecretStatus };
}

// A secret field in an update: a string replaces the stored value, ""
// or undefined leaves it unchanged, null clears it.
export type SecretUpdate = string | null | undefined;

export interface CredentialsUpdate {
  llm?: { provider?: string; model?: string; key?: SecretUpdate };
  slack?: { channel?: string; bot_token?: SecretUpdate; signing_secret?: SecretUpdate };
  langfuse?: { host?: string; public_key?: string; secret_key?: SecretUpdate };
}

export interface TopologyTicket {
  ticket: string;
  expires_at: string;
}

// One turn of the cluster chat. The browser keeps the conversation and sends
// all of it with each question; nothing is stored on the server.
export interface ChatMessage {
  role: "user" | "assistant";
  content: string;
}

// tool_calls are the names of the read tools the answer used, not their arguments.
export interface ChatReply {
  reply: string;
  tool_calls: { name: string }[];
}

export interface ApiErrorBody {
  error: { code: string; message: string };
}

export interface SignUpInput {
  email: string;
  password: string;
  name: string;
  setup_token?: string;
}

export interface LoginInput {
  email: string;
  password: string;
}
