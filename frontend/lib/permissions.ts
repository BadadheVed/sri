// Pure helpers for the permissions screen: the effective behaviour of an
// action, the difference between two selections and the live summary sentence.

import type { EffectiveAction, RemediationMode } from "@/lib/types";

// Mirrors the server rule: an action that is off never runs, and an enabled
// one runs by itself only in auto mode. Manual mode holds it for approval.
export function effectiveState(mode: RemediationMode, enabled: boolean): EffectiveAction {
  if (!enabled) return "disabled";
  return mode === "auto" ? "auto" : "approval";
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
// even in auto mode, so they are not listed as running by themselves.
export function permissionSentence(mode: RemediationMode, enabled: string[], allActions: string[], alwaysAsk: string[] = []): string {
  if (mode === "manual") return "In manual mode SAGE holds every enabled fix for approval; disabled ones are skipped.";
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
  cluster_overview: "See the state of the whole cluster",
  list_namespaces: "List namespaces and how many pods each runs",
  list_pods: "List pods and why any are unhealthy",
  list_deployments: "List deployments and whether their replicas are ready",
  list_nodes: "List nodes, whether they are ready and any resource pressure",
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
};

export const FLOOR_DESCRIPTIONS: Record<string, string> = {
  delete_pvc: "Delete a persistent volume claim",
  scale_to_zero: "Scale a workload to zero replicas",
  delete_node: "Remove a node from the cluster",
};
