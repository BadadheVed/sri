// Backend calls for server components, layouts and route handlers. It reads
// the visitor's cookie from the incoming request, so it must only run on the
// server; client components use lib/api.ts. (The server-only package is not a
// dependency here, so this rule is a convention, not a build error.)

import { cache } from "react";
import { headers } from "next/headers";
import { ApiError, errorFromResponse, parseResponse } from "@/lib/api";
import {
  BACKEND_TIMEOUT_MS,
  BACKEND_UNREACHABLE_MESSAGE,
  isSafePathSegment,
  PROXY_MISCONFIGURED_MESSAGE,
  resolveBackendUrl,
} from "@/lib/backend-url";
import type { Cluster, Providers, User } from "@/lib/types";

// path is "/segment/segment" with an optional "?query". Screens interpolate
// route params into it, and Next decodes those, so "%2e%2e%2f" arrives here as
// "../". new URL() would resolve that and fetch BACKEND_URL/internal/... with
// the visitor's cookie, so every segment is checked the way the proxy checks
// them and the result must still sit under /api/.
function apiUrl(path: string, base: URL): URL | null {
  const queryStart = path.indexOf("?");
  const pathname = queryStart === -1 ? path : path.slice(0, queryStart);
  if (!pathname.startsWith("/")) return null;
  if (!pathname.slice(1).split("/").every(isSafePathSegment)) return null;

  const url = new URL(`/api${path}`, base);
  return url.pathname.startsWith("/api/") ? url : null;
}

export async function serverRequest<T>(path: string): Promise<T> {
  const base = resolveBackendUrl();
  if (!base) throw new ApiError(500, "proxy_misconfigured", PROXY_MISCONFIGURED_MESSAGE);

  const url = apiUrl(path, base);
  if (!url) throw new ApiError(400, "invalid_path", "The request path is not valid.");

  const requestHeaders: Record<string, string> = { Accept: "application/json" };
  // The raw header, not cookies().toString(), so values reach the backend
  // exactly as the browser sent them.
  const cookie = (await headers()).get("cookie");
  if (cookie) requestHeaders.Cookie = cookie;

  let res: Response;
  try {
    res = await fetch(url, {
      headers: requestHeaders,
      cache: "no-store",
      signal: AbortSignal.timeout(BACKEND_TIMEOUT_MS),
    });
  } catch {
    throw new ApiError(502, "backend_unreachable", BACKEND_UNREACHABLE_MESSAGE);
  }
  if (!res.ok) throw await errorFromResponse(res);
  return parseResponse<T>(res);
}

// cache() makes the layout and the page that both ask for the user share one
// backend call per render. A 401 means signed out; anything else is a real
// failure and must not be mistaken for a signed-out visitor.
export const getMe = cache(async (): Promise<User | null> => {
  try {
    return await serverRequest<User>("/auth/me");
  } catch (error) {
    if (error instanceof ApiError && error.status === 401) return null;
    throw error;
  }
});

export const getProviders = cache(() => serverRequest<Providers>("/auth/providers"));

// The shell and the page use the same cluster list for this server render.
export const getClusters = cache(() => serverRequest<Cluster[] | null>("/clusters"));
