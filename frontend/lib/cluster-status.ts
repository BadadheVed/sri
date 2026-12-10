// Cluster words and checks the list, the wizard, the detail page and the
// cluster switcher all share. Pure, so each is testable on its own. Relative
// and absolute times live in lib/incident-state.ts.

import type { ChipTone } from "@/lib/tone";
import type { Cluster, ClusterEnvironment, ClusterMode, ClusterStatus } from "@/lib/types";

const STATUS_TONE: Record<ClusterStatus, { label: string; tone: ChipTone }> = {
  connected: { label: "Connected", tone: "good" },
  // "pending" has no label of its own: it depends on who is expected to report.
  pending: { label: "Waiting for agent", tone: "neutral" },
  degraded: { label: "Degraded", tone: "warn" },
  disconnected: { label: "Disconnected", tone: "bad" },
};

function capitalise(word: string): string {
  const text = word.replace(/_+/g, " ").trim();
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// Words first: the tone only backs them up. Only an agent cluster waits for an
// agent; the in-cluster one is started by SAGE itself.
export function clusterStatusInfo(cluster: Pick<Cluster, "status" | "mode">): { label: string; tone: ChipTone } {
  if (cluster.status === "pending" && cluster.mode === "in_cluster") return { label: "Starting", tone: "neutral" };
  // The backend may add a status before this file learns about it.
  return STATUS_TONE[cluster.status] ?? { label: capitalise(String(cluster.status)) || "Unknown", tone: "neutral" };
}

export const ENVIRONMENT_OPTIONS: { value: ClusterEnvironment; label: string }[] = [
  { value: "production", label: "Production" },
  { value: "staging", label: "Staging" },
  { value: "development", label: "Development" },
];

export function environmentLabel(environment: ClusterEnvironment): string {
  return ENVIRONMENT_OPTIONS.find((option) => option.value === environment)?.label ?? capitalise(environment);
}

export function modeLabel(mode: ClusterMode): string {
  return mode === "in_cluster" ? "In-cluster" : "Agent";
}

export const NAME_MIN_LENGTH = 2;
export const NAME_MAX_LENGTH = 63;
// The same pattern the Go handler uses. ASCII only on purpose: a name cannot
// impersonate another with look-alike characters, and needs no escaping.
const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9 ._-]*$/;

// Returns the message to show under the field, or null when the name is fine.
// The name is not trimmed: the server stores exactly what it validated, so
// stray whitespace is reported instead of silently dropped.
export function validateClusterName(name: string): string | null {
  if (name === "") return "Enter a name for the cluster.";
  if (name !== name.trim()) return "Remove the spaces at the start and end of the name.";
  if (name.length < NAME_MIN_LENGTH || name.length > NAME_MAX_LENGTH) return "Use 2 to 63 characters.";
  if (!NAME_PATTERN.test(name)) {
    return "Start with a letter or digit, then use only letters, digits, spaces, dots, dashes or underscores.";
  }
  return null;
}

// What the backend address field can say. An error stops the command from being
// built; a warning does not. The address lands inside double quotes in a curl
// command, so a value that starts with a dash (a curl option) is refused, and
// anything that is not http(s) is not an address the agent can call.
export function validateBackendUrl(value: string): { error?: string; warning?: string } {
  const text = value.trim();
  if (text === "") return {};
  if (text.startsWith("-")) return { error: "The address cannot start with a dash." };
  if (!/^https?:\/\//i.test(text)) return { error: "Start the address with https:// (or http:// for a local test)." };
  if (!/^https:\/\//i.test(text)) {
    return {
      warning: "This address is not https://, so the agent token would travel unencrypted. Use https:// unless this is a local test.",
    };
  }
  return {};
}

// "—" rather than a 0 nobody measured: a cluster that dropped out before it
// ever reported has no version and a zero count, which means "unknown".
export function nodeCountText(cluster: Pick<Cluster, "status" | "k8s_version" | "node_count">): string {
  if (cluster.node_count === null) return "—";
  if (
    cluster.node_count === 0 &&
    cluster.k8s_version === "" &&
    (cluster.status === "degraded" || cluster.status === "disconnected")
  ) {
    return "—";
  }
  return String(cluster.node_count);
}

// Said where a screen has no data for the active cluster. Only a remote
// cluster is waiting for the agent; blaming it for the in-cluster one would be wrong.
export function noDataSentence(cluster: Pick<Cluster, "mode">, what: string): string {
  if (cluster.mode === "in_cluster") return "SAGE has no data for this cluster yet.";
  return `SAGE has no ${what} data for this cluster yet. Remote clusters need the cluster agent, which is not built yet.`;
}

export const DEFAULT_BACKEND_URL = "https://sage.example.com";

// The person types the address, and the command goes into their shell inside
// double quotes, so the four characters that stay special there are escaped.
function shellEscapeInDoubleQuotes(text: string): string {
  return text.replace(/[\\"$`]/g, "\\$&");
}

// A heartbeat the agent token can authenticate. The agent calls the backend
// directly, not the Next proxy, so the address is the backend's, not this page's.
export function buildHeartbeatCommand(backendUrl: string, token: string): string {
  const base = backendUrl.trim().replace(/\/+$/, "") || DEFAULT_BACKEND_URL;
  return [
    `curl -sS -X POST "${shellEscapeInDoubleQuotes(base)}/api/agent/v1/heartbeat" \\`,
    `  -H "Authorization: Bearer ${shellEscapeInDoubleQuotes(token)}" \\`,
    `  -H "Content-Type: application/json" \\`,
    `  -d '{"k8s_version":"v1.30.0","node_count":3}'`,
  ].join("\n");
}
