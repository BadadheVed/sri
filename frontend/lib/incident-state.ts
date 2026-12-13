// Pure helpers for the Overview and Incidents screens: how a state is worded
// and toned, how times and durations read, how an incident's records merge
// into one timeline, and how the query string is read and built. No React and
// no fetching, so every rule here is covered by plain unit tests. The Clusters
// screens reuse the time formatters.

import type { ChipTone } from "@/lib/tone";
import type { IncidentAction, IncidentDetail, IncidentState, OverviewWindow } from "@/lib/types";

const DASH = "—";

// Display order: the order a failure moves through the system, then the ways
// it can end.
export const INCIDENT_STATES: IncidentState[] = [
  "diagnosing",
  "awaiting_approval",
  "denied",
  "executing",
  "resolved",
  "unresolved",
  "no_action",
];

const STATE_INFO: Record<IncidentState, { label: string; tone: ChipTone }> = {
  diagnosing: { label: "Diagnosing", tone: "info" },
  awaiting_approval: { label: "Awaiting approval", tone: "warn" },
  denied: { label: "Denied", tone: "neutral" },
  executing: { label: "Executing", tone: "info" },
  resolved: { label: "Resolved", tone: "good" },
  unresolved: { label: "Unresolved", tone: "bad" },
  no_action: { label: "No action", tone: "neutral" },
};

// Words that stay capitalised in running text ("oom_killed" is "OOM killed").
const ACRONYMS = new Set(["oom", "dns", "cpu", "pvc", "hpa", "tls"]);

// Sentence case from snake_case: "rolling_back" becomes "Rolling back".
function humanise(name: string): string {
  const words = name
    .split(/_+/)
    .filter(Boolean)
    .map((word) => (ACRONYMS.has(word.toLowerCase()) ? word.toUpperCase() : word));
  const text = words.join(" ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// Takes a plain string, not IncidentState, because the backend may add a state
// before this file learns about it; that must still render as words.
export function incidentStateInfo(state: string): { label: string; tone: ChipTone } {
  return STATE_INFO[state as IncidentState] ?? { label: humanise(state) || "Unknown", tone: "neutral" };
}

export interface IncidentDisplay {
  label: string;
  tone: ChipTone;
  /** A sentence under the header, or null. */
  note: string | null;
}

const APPROVED_RUNNING_NOTE =
  "Approved on Slack; SAGE is running the fix. If this stays here for more than a few minutes, the backend may have restarted before running it; check the audit log and trigger it again.";

// The detail page can say more than the state does, because it has the actions
// and approvals. "executing" also covers a fix that was approved on Slack and has
// not finished: the backend claims the approval, then runs and verifies the fix,
// which takes seconds to minutes. Only if the backend died between the claim and
// the run does it stay here, hence the hint to check the audit log. The list row
// has no approvals, so only the detail page calls this.
export function incidentDisplay(incident: IncidentDetail): IncidentDisplay {
  const plain: IncidentDisplay = { ...incidentStateInfo(incident.state), note: null };
  if (incident.state !== "executing") return plain;
  // The latest action is the one with the newest created_at, as the backend picks it.
  let latest: IncidentAction | undefined;
  for (const action of incident.actions ?? []) {
    if (!latest || Date.parse(action.created_at) >= Date.parse(latest.created_at)) latest = action;
  }
  if (!latest || !latest.requires_approval || latest.executed_at) return plain;
  const approvedId = latest.id;
  const approved = (incident.approvals ?? []).some((a) => a.action_id === approvedId && a.decision === "approved");
  if (!approved) return plain;
  return { label: "Approved, running", tone: "info", note: APPROVED_RUNNING_NOTE };
}

// "14 s", "3 min 10 s", "1 h 5 min", "1 d 1 h". The two largest units are
// enough; a zero second unit is left out.
export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return DASH;
  const total = Math.round(seconds);
  const units: [string, number][] = [
    ["d", 86400],
    ["h", 3600],
    ["min", 60],
    ["s", 1],
  ];
  const first = units.findIndex(([, size]) => total >= size);
  if (first === -1) return "0 s";
  const parts: string[] = [];
  let rest = total;
  for (const [label, size] of units.slice(first, first + 2)) {
    const count = Math.floor(rest / size);
    rest -= count * size;
    if (count > 0) parts.push(`${count} ${label}`);
  }
  return parts.join(" ");
}

export function formatMttr(seconds: number | null): string {
  return seconds === null ? DASH : formatDuration(seconds);
}

const FUTURE_SKEW_SECONDS = 30;

// `now` is a parameter so the result is testable; pages pass Date.now().
export function formatRelativeTime(iso: string, now: number): string {
  const then = Date.parse(iso);
  if (Number.isNaN(then)) return DASH;
  const seconds = Math.floor((now - then) / 1000);
  // A stamp a little ahead of this server's clock is clock skew, which reads as
  // "just now". One further ahead is not "now" at all, so it shows its own time.
  if (seconds < -FUTURE_SKEW_SECONDS) return formatAbsoluteTime(iso);
  if (seconds < 10) return "just now";
  if (seconds < 60) return `${seconds} s ago`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min ago`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)} h ago`;
  if (seconds < 86400 * 90) return `${Math.floor(seconds / 86400)} d ago`;
  return new Date(then).toISOString().slice(0, 10);
}

// Always UTC, so the server render and the browser agree and an operator in
// another time zone reads the same stamp as the backend log.
export function formatAbsoluteTime(iso: string): string {
  const then = Date.parse(iso);
  if (Number.isNaN(then)) return DASH;
  return `${new Date(then).toISOString().slice(0, 19).replace("T", " ")} UTC`;
}

// "image_pull_backoff" reads "Image pull backoff"; no failure mode is a dash.
export function failureModeWords(mode: string): string {
  return humanise(mode) || DASH;
}

// "10:00:13" (UTC), for a timeline whose date is already clear from the page.
export function formatClockTime(iso: string): string {
  const then = Date.parse(iso);
  return Number.isNaN(then) ? DASH : new Date(then).toISOString().slice(11, 19);
}

// Audit event types that have a hand-written label. Any other name falls back
// to its words ("approval_denied" reads "Approval denied"); a drift test lists
// the ones the backend writes that rely on that on purpose.
export const EVENT_NAMES: Record<string, string> = {
  remediation_verified: "Verified",
  action_not_applicable: "Refused: this fix does not fit this incident, nothing was run",
  approval_granted: "Approval granted on Slack",
  approval_choice_rejected: "Approve click refused: no valid pull secret was picked, nothing was run",
  approval_no_choices: "No pull secret to offer, so nothing was asked or run",
  failed_pod_evidence: "Read the pod's status and saved it to the audit log",
  action_disabled: "Blocked: action disabled in Settings",
  remediation_suppressed: "Suppressed: automatic fix limit reached",
  diagnosis_no_action: "Diagnosis recommended no action",
  dispatch_failed: "Could not dispatch for diagnosis",
  diagnosis_orphaned: "Diagnosis arrived after a restart",
};

// What an action's outcome means, for the values the backend writes that are
// not obvious on their own. Any other value (resolved, unresolved) is shown as is.
export const OUTCOME_NAMES: Record<string, string> = {
  contained: "Contained, not fixed",
  not_executed: "Not executed: SAGE stopped before or while running it; check the cluster",
  unverified: "Could not be confirmed: it may or may not have run",
};

export function humaniseOutcome(outcome: string): string {
  return OUTCOME_NAMES[outcome] ?? outcome;
}

export function humaniseEventName(eventType: string): string {
  return EVENT_NAMES[eventType] ?? (humanise(eventType) || "Event");
}

export interface TimelineEntry {
  key: string;
  /** RFC 3339 time the step happened. */
  at: string;
  text: string;
  actor: string | null;
  /** A second, muted line. */
  note: string | null;
}

// How far apart an action's verified time and the audit event for it may be
// and still be the same moment.
const VERIFIED_MATCH_MS = 5000;

function actionWords(actionType: string): string {
  return actionType.replace(/_+/g, " ").trim();
}

function decisionWord(decision: string): string {
  const d = decision.toLowerCase();
  if (d === "approved" || d === "approve") return "Approved";
  if (d === "denied" || d === "deny" || d === "rejected" || d === "reject") return "Denied";
  return humanise(decision) || "Decided";
}

// Merges the three record kinds into one ascending list. Records written at
// the same instant keep the order actions, approvals, audit events. Nullable
// fields are tolerated because the contract does not pin them down.
export function buildTimeline(incident: IncidentDetail): TimelineEntry[] {
  const actions = incident.actions ?? [];
  const approvals = incident.approvals ?? [];
  const auditEvents = incident.audit_events ?? [];
  const entries: TimelineEntry[] = [];
  const typeById = new Map(actions.map((a) => [a.id, a.action_type]));
  // The audit log already says "Verified"; a second line for the same moment
  // from the action row would read as two verifications. An audit event hides
  // at most one action's line, and only when they are within a few seconds of
  // each other, so a second action's verification still gets its own entry.
  const unclaimedAudit = auditEvents
    .filter((e) => e.event_type === "remediation_verified")
    .map((e) => Date.parse(e.created_at))
    .filter((t) => !Number.isNaN(t));
  const claimAuditVerified = (verifiedAt: string): boolean => {
    const at = Date.parse(verifiedAt);
    const index = unclaimedAudit.findIndex((t) => Math.abs(t - at) <= VERIFIED_MATCH_MS);
    if (index === -1) return false;
    unclaimedAudit.splice(index, 1);
    return true;
  };

  for (const action of actions) {
    const words = actionWords(action.action_type);
    entries.push({
      key: `action-${action.id}-created`,
      at: action.created_at,
      text: `Proposed fix: ${words}${action.requires_approval ? " (needs approval)" : ""}`,
      actor: null,
      note: action.approval_reason || null,
    });
    if (action.executed_at) {
      entries.push({ key: `action-${action.id}-executed`, at: action.executed_at, text: `Ran fix: ${words}`, actor: null, note: null });
    }
    if (action.verified_at && !claimAuditVerified(action.verified_at)) {
      entries.push({ key: `action-${action.id}-verified`, at: action.verified_at, text: `Verified fix: ${words}`, actor: null, note: null });
    }
  }

  approvals.forEach((approval, index) => {
    if (!approval.decided_at) return;
    const type = typeById.get(approval.action_id);
    entries.push({
      key: `approval-${approval.action_id}-${index}`,
      at: approval.decided_at,
      text: `${decisionWord(approval.decision)} ${type ? `fix: ${actionWords(type)}` : "the fix"}`,
      actor: approval.decided_by ?? null,
      note: null,
    });
  });

  auditEvents.forEach((event, index) => {
    entries.push({
      key: `audit-${index}-${event.event_type}`,
      at: event.created_at,
      text: humaniseEventName(event.event_type),
      actor: event.actor ?? null,
      note: null,
    });
  });

  const time = (entry: TimelineEntry) => {
    const parsed = Date.parse(entry.at);
    return Number.isNaN(parsed) ? Number.POSITIVE_INFINITY : parsed;
  };
  // Array.prototype.sort is stable, which keeps ties in insertion order.
  return entries.sort((a, b) => time(a) - time(b));
}

export function parseWindow(value: string | string[] | undefined): OverviewWindow {
  return value === "24h" || value === "30d" ? value : "7d";
}

export const DEFAULT_LIMIT = 50;
export const MAX_LIMIT = 200;

export interface IncidentQuery {
  cluster: string | undefined;
  state: IncidentState | undefined;
  namespace: string | undefined;
  limit: number;
}

function single(value: string | string[] | undefined): string | undefined {
  return typeof value === "string" ? value : undefined;
}

// Reads the page's searchParams. Anything unusable (a repeated key, an unknown
// state, a blank namespace, a limit outside 50..200) falls back to the default
// instead of reaching the backend.
export function parseIncidentQuery(params: Record<string, string | string[] | undefined>): IncidentQuery {
  const state = single(params.state);
  const namespace = single(params.namespace)?.trim();
  const limit = Number.parseInt(single(params.limit) ?? "", 10);
  return {
    cluster: single(params.cluster) || undefined,
    state: INCIDENT_STATES.find((s) => s === state),
    namespace: namespace || undefined,
    limit: Number.isNaN(limit) ? DEFAULT_LIMIT : Math.min(MAX_LIMIT, Math.max(DEFAULT_LIMIT, limit)),
  };
}

// Keeps the filters in links between the list and a detail page.
export function incidentsHref(
  path: string,
  query: { cluster?: string; state?: string; namespace?: string; limit?: number },
): string {
  const params = new URLSearchParams();
  if (query.cluster) params.set("cluster", query.cluster);
  if (query.state) params.set("state", query.state);
  if (query.namespace) params.set("namespace", query.namespace);
  if (query.limit !== undefined) params.set("limit", String(query.limit));
  const search = params.toString();
  return search ? `${path}?${search}` : path;
}
