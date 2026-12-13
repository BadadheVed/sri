// The active cluster travels in the URL as ?cluster=<id>, so a link, a reload
// and the back button all keep it. These helpers are pure so the shell and the
// screens resolve and build it the same way.

import type { Cluster } from "@/lib/types";

// The cluster the URL names, else the in-cluster one (the cluster SAGE itself
// runs in, and the only one with data today), else the first, else none. An
// id that no longer exists therefore never leaves the shell without a cluster.
export function resolveActiveCluster(param: string | null | undefined, clusters: Cluster[]): Cluster | null {
  const named = param ? clusters.find((cluster) => cluster.id === param) : undefined;
  return named ?? clusters.find((cluster) => cluster.mode === "in_cluster") ?? clusters[0] ?? null;
}

// Returns href with ?cluster=<id> set (replacing any existing one in place) or
// removed when clusterId is null. Other parameters and the hash are kept.
export function withCluster(href: string, clusterId: string | null): string {
  const hashStart = href.indexOf("#");
  const hash = hashStart === -1 ? "" : href.slice(hashStart);
  const beforeHash = hashStart === -1 ? href : href.slice(0, hashStart);

  const queryStart = beforeHash.indexOf("?");
  const path = queryStart === -1 ? beforeHash : beforeHash.slice(0, queryStart);
  const params = new URLSearchParams(queryStart === -1 ? "" : beforeHash.slice(queryStart + 1));

  if (clusterId === null) params.delete("cluster");
  else params.set("cluster", clusterId);

  const query = params.toString();
  return `${path}${query ? `?${query}` : ""}${hash}`;
}
