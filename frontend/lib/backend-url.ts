// The one place that reads BACKEND_URL. It is a runtime server variable on
// purpose (never NEXT_PUBLIC_): the browser only ever talks to this origin.

export const DEFAULT_BACKEND_URL = "http://localhost:8080";

export const BACKEND_TIMEOUT_MS = 15_000;

// A chat answer can take a minute (the backend gives it 60 s, tool calls
// included), so POST /api/chat waits a little longer than that rather than
// being cut off at 15 s with a misleading "backend unreachable".
export const CHAT_TIMEOUT_MS = 65_000;

// Read on every call so a fixed variable takes effect without a rebuild and a
// bad one fails the request instead of crashing at import time. An empty
// string counts as set-but-wrong, not as unset, so a typo in a deployment
// does not silently fall back to localhost.
export function resolveBackendUrl(): URL | null {
  const raw = process.env.BACKEND_URL ?? DEFAULT_BACKEND_URL;
  try {
    const url = new URL(raw);
    return url.protocol === "http:" || url.protocol === "https:" ? url : null;
  } catch {
    return null;
  }
}

// One path segment sent to the backend: letters, digits and . _ ~ - only, and
// never "." or "..". Anything else, including "%", is refused so an encoded
// slash or dot cannot change which backend path is addressed.
const SAFE_SEGMENT = /^[A-Za-z0-9._~-]+$/;

export function isSafePathSegment(segment: string): boolean {
  return segment !== "." && segment !== ".." && SAFE_SEGMENT.test(segment);
}

export const BACKEND_UNREACHABLE_MESSAGE =
  "SAGE could not reach its backend. Check that it is running and that BACKEND_URL is correct.";

export const PROXY_MISCONFIGURED_MESSAGE = "BACKEND_URL must be an http or https URL. Fix it and restart the frontend.";
