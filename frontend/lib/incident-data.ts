// Server-side loading shared by the Overview and Incidents pages: one place
// that decides what a failed call turns into, so the pages stay thin.

import { cache } from "react";
import { notFound, redirect } from "next/navigation";
import { ApiError } from "@/lib/api";
import { serverRequest } from "@/lib/api-server";
import { resolveActiveCluster } from "@/lib/cluster-context";
import type { Cluster } from "@/lib/types";

export type Loaded<T> = { data: T } | { error: ApiError };

// The layout and the page both need the list; cache() shares one call per render.
const getClusters = cache(() => serverRequest<Cluster[] | null>("/clusters"));

// A 401 means the session ended after the layout checked it, so go to sign-in.
// Other API failures come back as a value so the page can draw an inline alert
// instead of crashing. Anything that is not an ApiError (Next's own control-flow
// signals included) keeps propagating.
async function settle<T>(request: Promise<T>, options: { missing?: boolean } = {}): Promise<Loaded<T>> {
  try {
    return { data: await request };
  } catch (error) {
    if (!(error instanceof ApiError)) throw error;
    if (error.status === 401) redirect("/sign-in");
    // A path the client refuses to send (a mangled id) is as missing as a 404.
    if (options.missing && (error.status === 404 || error.code === "invalid_path")) notFound();
    return { error };
  }
}

export function loadOrRedirect<T>(path: string, options: { missing?: boolean } = {}): Promise<Loaded<T>> {
  return settle(serverRequest<T>(path), options);
}

export async function loadActiveCluster(param: string | undefined): Promise<{ cluster: Cluster | null } | { error: ApiError }> {
  const loaded = await settle(getClusters());
  if ("error" in loaded) return loaded;
  return { cluster: resolveActiveCluster(param, loaded.data ?? []) };
}

// Date.now() for pages; a function here keeps the impure call out of render code.
export function serverNow(): number {
  return Date.now();
}
