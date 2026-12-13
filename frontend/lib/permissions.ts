// Pure helpers for the permissions screen: the effective behaviour of an
// action, the difference between two selections and the live summary sentence.

import type { EffectiveAction, RemediationMode } from "@/lib/types";

// Actions that only the rules run, and only in auto mode (the backend catalog
// flag NeedsEvictedPod; a drift test reads actions.go). In manual mode they
// neither run nor ask a person, so "held for approval" would be false for them.
export const AUTO_ONLY_ACTIONS: ReadonlySet<string> = new Set(["cleanup_failed_pod"]);

// Mirrors the server rule: an action that is off never runs, and an enabled
// one runs by itself only in auto mode. Manual mode holds it for approval,
// except an auto-only action, which the server reports as "disabled" there.
export function effectiveState(mode: RemediationMode, enabled: boolean, autoOnly = false): EffectiveAction {
  if (!enabled) return "disabled";
  if (mode === "auto") return "auto";
  return autoOnly ? "disabled" : "approval";
}

// What each mode does, in one place: the Mode page shows these and the
// Permissions page's chips and sentences say the same thing per action.
export const MODE_DESCRIPTIONS: Record<RemediationMode, string> = {
  manual:
    "SAGE diagnoses a failure and asks on Slack before every enabled fix; approving there runs it. The one exception is cleanup_failed_pod, which does nothing in manual mode.",
  auto: "SAGE runs the enabled fixes as soon as it diagnoses them, except the ones that always ask on Slack first (loosen_probes, suspend_cronjob, set_image_pull_secret).",
};

// What switching to auto changes for the enabled actions: the ones that run by
// themselves, and the approval-only ones that still ask on Slack.
export function autoSwitchPlan(enabled: string[], alwaysAsk: string[]): { runs: string[]; asks: string[] } {
  const asks = new Set(alwaysAsk);
  return { runs: enabled.filter((name) => !asks.has(name)), asks: enabled.filter((name) => asks.has(name)) };
}

export function diffSelection(baseline: string[], current: string[]): { added: string[]; removed: string[] } {
  const before = new Set(baseline);
  const after = new Set(current);
  return {
    added: current.filter((name) => !before.has(name)),
    removed: baseline.filter((name) => !after.has(name)),
  };
}

// `allActions` fixes the order of the names, so the sentence does not shuffle
// as the person ticks boxes. `alwaysAsk` names the actions that ask a person
// even in auto mode, so they are not listed as running by themselves. `autoOnly`
// names the actions that do nothing at all in manual mode.
export function permissionSentence(
  mode: RemediationMode,
  enabled: string[],
  allActions: string[],
  alwaysAsk: string[] = [],
  autoOnly: string[] = [],
): string {
  if (mode === "manual") {
    const idle = allActions.filter((name) => enabled.includes(name) && autoOnly.includes(name));
    if (idle.length === 0) return "In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.";
    return `In manual mode SAGE holds every enabled fix for approval, except ${idle.join(", ")}, which does nothing in manual mode (it runs only in auto mode); disabled ones are skipped.`;
  }
  const on = new Set(enabled);
  const asks = new Set(alwaysAsk);
  const runs = allActions.filter((name) => on.has(name) && !asks.has(name));
  const ask = allActions.filter((name) => on.has(name) && asks.has(name));
  const held = allActions.filter((name) => !on.has(name));
  let sentence = runs.length > 0 ? `In auto mode SAGE will run: ${runs.join(", ")}.` : "In auto mode SAGE will run no fixes.";
  if (ask.length > 0) sentence += ` Always asks on Slack first: ${ask.join(", ")}.`;
  if (held.length > 0) sentence += ` It will hold or skip: ${held.join(", ")}.`;
  return sentence;
}

// Plain descriptions for the tools the backend knows today. A name the API
// returns that is not listed here is shown without one.
export const READ_TOOL_DESCRIPTIONS: Record<string, string> = {
  get_pod_logs: "Read recent container logs",
  get_pod_events: "Read Kubernetes events for a pod",
  describe_pod: "Read a pod's spec and status",
  describe_deployment: "Read a deployment's spec and rollout status",
  describe_cronjob: "Read a CronJob's schedule and how its last runs went",
  list_pull_secret_candidates: "List the names of image pull secrets a namespace already uses (never their contents)",
  cluster_overview: "See the state of the whole cluster",
  list_namespaces: "List namespaces and how many pods each runs",
  list_pods: "List pods and why any are unhealthy",
  list_deployments: "List deployments and whether their replicas are ready",
  list_nodes: "List nodes, whether they are ready and any resource pressure",
};

// Extra plain-language lines shown under a description: what the thing never
// does. Only the newer actions and tools need one.
export const ACTION_NOTES: Record<string, string> = {
  suspend_cronjob:
    "It only stops new Jobs from starting and fixes nothing: the cause stays, and you unsuspend the CronJob yourself. It refuses unless the 3 newest Jobs all failed, so the CronJob must keep at least 3 failed Jobs.",
  set_image_pull_secret:
    "Only for an image pull that failed on registry login. You choose the Secret's name in Slack from names pods and service accounts already use. SAGE never reads Secrets and never creates one.",
  cleanup_failed_pod:
    "Runs by itself, in auto mode only. In manual mode it does nothing and does not ask. It never touches a running pod, and the pod's failure reason is saved to the audit log first.",
};

export const READ_TOOL_NOTES: Record<string, string> = {
  describe_cronjob: "Also available to the cluster chat.",
  list_pull_secret_candidates: "Names only: it never reads a Secret. Not available to the cluster chat.",
};

// Fallback only: the API sends each action's label (from the backend action
// catalog), and the page prefers that. These cover a backend that sends none.
export const ACTION_DESCRIPTIONS: Record<string, string> = {
  restart_pod: "Restart one crash-looping pod so its controller recreates it",
  scale_deployment: "Change a deployment's replica count",
  patch_resources: "Raise CPU or memory limits",
  rollback_deployment: "Return a deployment to its previous revision",
  rollout_restart: "Restart all pods of a deployment, one batch at a time",
  loosen_probes: "Relax a deployment's health-check timing (always asks first)",
  suspend_cronjob: "Pause a CronJob whose last 3 runs all failed, so it starts no new ones (always asks first)",
  set_image_pull_secret: "Add an existing image pull secret, which you pick in Slack, to a deployment (always asks first)",
  cleanup_failed_pod: "Remove a pod left behind in Failed state after eviction (never a running pod, never one without a controller)",
};

export const FLOOR_DESCRIPTIONS: Record<string, string> = {
  delete_pvc: "Delete a persistent volume claim",
  scale_to_zero: "Scale a workload to zero replicas",
  delete_node: "Remove a node from the cluster",
};
