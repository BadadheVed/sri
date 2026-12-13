// Same-origin proxy from the browser to the Go backend. Keeping the browser
// on one origin means no CORS, and the backend's HttpOnly session cookie
// passes straight through. Security-critical: whatever this forwards is
// reachable by anyone who can reach the frontend, so it forwards almost
// nothing by default.

import {
  BACKEND_TIMEOUT_MS,
  CHAT_TIMEOUT_MS,
  BACKEND_UNREACHABLE_MESSAGE,
  isSafePathSegment,
  PROXY_MISCONFIGURED_MESSAGE,
  resolveBackendUrl,
} from "@/lib/backend-url";

// Request headers that may reach the backend. An allowlist rather than a
// blocklist: authorization, host and the hop-by-hop headers (connection,
// keep-alive, transfer-encoding, upgrade, te, trailer, proxy-*) are dropped
// because they are not listed. origin is forwarded unchanged; the backend's
// CSRF check compares it to its allowed origins. x-forwarded-for is not here:
// see forwardedRequestHeaders.
const FORWARDED_REQUEST_HEADERS = ["cookie", "content-type", "accept", "origin", "user-agent", "accept-language"];

// The backend keys its per-IP login limit on x-forwarded-for, so a client that
// can set it freely can dodge that limit. It is passed on only when the
// operator says a proxy in front of this server overwrites or appends the real
// client address (TRUST_FORWARDED_FOR=true, exactly). Read on every request,
// like BACKEND_URL, so changing it needs no rebuild.
function forwardedRequestHeaders(): string[] {
  return process.env.TRUST_FORWARDED_FOR === "true"
    ? [...FORWARDED_REQUEST_HEADERS, "x-forwarded-for"]
    : FORWARDED_REQUEST_HEADERS;
}

// Response headers copied back. Set-Cookie is handled separately because a
// response can carry several and they must stay separate.
const COPIED_RESPONSE_HEADERS = ["content-type", "location", "retry-after"];

const BODY_METHODS = new Set(["POST", "PUT", "PATCH"]);

// The backend limits bodies to 64 KiB; this only stops the proxy buffering an
// arbitrarily large upload before the backend can refuse it.
const MAX_BODY_BYTES = 1024 * 1024;

type RouteContext = { params: Promise<{ path: string[] }> };

class BodyTooLarge extends Error {}

function errorResponse(status: number, code: string, message: string): Response {
  return Response.json({ error: { code, message } }, { status, headers: { "Cache-Control": "no-store" } });
}

function safeSegments(request: Request, segments: string[]): string[] | null {
  // Next decodes params, so the raw URL is checked too: an encoded separator
  // or dot is rejected even if the decoded segment would have looked harmless.
  if (new URL(request.url).pathname.includes("%")) return null;
  if (segments.length === 0) return null;
  return segments.every(isSafePathSegment) ? segments : null;
}

// Reads the body without parsing it, stopping as soon as it passes the limit
// rather than buffering everything first. Undefined means there is no body.
async function readBody(request: Request): Promise<ArrayBuffer | undefined> {
  if (!request.body) return undefined;
  const reader = request.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > MAX_BODY_BYTES) {
      await reader.cancel();
      throw new BodyTooLarge();
    }
    chunks.push(value);
  }
  if (size === 0) return undefined;
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) {
    bytes.set(chunk, offset);
    offset += chunk.byteLength;
  }
  return bytes.buffer;
}

async function forward(request: Request, { params }: RouteContext): Promise<Response> {
  const segments = safeSegments(request, (await params).path ?? []);
  if (!segments) {
    return errorResponse(400, "invalid_path", "The request path is not valid.");
  }

  const base = resolveBackendUrl();
  if (!base) return errorResponse(500, "proxy_misconfigured", PROXY_MISCONFIGURED_MESSAGE);

  // The prefix is fixed, so /internal, /slack and /ws on the backend cannot be
  // addressed from here: "/api/internal/x" arrives as "/api/internal/x".
  const target = new URL(`/api/${segments.join("/")}`, base);
  target.search = new URL(request.url).search;

  const headers = new Headers();
  for (const name of forwardedRequestHeaders()) {
    const value = request.headers.get(name);
    if (value !== null) headers.set(name, value);
  }

  let body: ArrayBuffer | undefined;
  if (BODY_METHODS.has(request.method)) {
    const declared = Number(request.headers.get("content-length"));
    if (declared > MAX_BODY_BYTES) {
      return errorResponse(413, "payload_too_large", "The request body is too large.");
    }
    try {
      body = await readBody(request);
    } catch (error) {
      if (error instanceof BodyTooLarge) {
        return errorResponse(413, "payload_too_large", "The request body is too large.");
      }
      throw error;
    }
  }

  let upstream: Response;
  try {
    upstream = await fetch(target, {
      method: request.method,
      headers,
      body,
      // OAuth start answers 302; the browser must follow it, not this proxy.
      redirect: "manual",
      cache: "no-store",
      // The timeout also bounds streaming the response body back, which is
      // fine for JSON. Revisit it if a long-lived streaming endpoint is ever proxied.
      signal: AbortSignal.timeout(segments.join("/") === "chat" ? CHAT_TIMEOUT_MS : BACKEND_TIMEOUT_MS),
    });
  } catch {
    // The thrown error can name the backend address, so it is not echoed.
    return errorResponse(502, "backend_unreachable", BACKEND_UNREACHABLE_MESSAGE);
  }

  const responseHeaders = new Headers({ "Cache-Control": "no-store" });
  for (const name of COPIED_RESPONSE_HEADERS) {
    const value = upstream.headers.get(name);
    if (value !== null) responseHeaders.set(name, value);
  }
  for (const cookie of upstream.headers.getSetCookie()) {
    responseHeaders.append("Set-Cookie", cookie);
  }

  const hasNoBody = upstream.status === 204 || upstream.status === 205 || upstream.status === 304;
  return new Response(hasNoBody ? null : upstream.body, {
    status: upstream.status,
    headers: responseHeaders,
  });
}

export const GET = forward;
export const POST = forward;
export const PUT = forward;
export const PATCH = forward;
export const DELETE = forward;
