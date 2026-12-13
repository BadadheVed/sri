/** @jest-environment node */
import { ApiError } from "@/lib/api";
import { getMe, getProviders, serverRequest } from "@/lib/api-server";

const mockHeaders = jest.fn();
jest.mock("next/headers", () => ({ headers: () => mockHeaders() }));

const BACKEND = "http://backend.test:9000";

// Resolves with the ApiError a call rejects with; fails if it resolves.
async function rejection(call: Promise<unknown>): Promise<ApiError> {
  try {
    await call;
  } catch (error) {
    return error as ApiError;
  }
  throw new Error("expected the call to reject");
}
const ORIGINAL_BACKEND_URL = process.env.BACKEND_URL;
const fetchMock = jest.fn();

function json(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "content-type": "application/json" },
    ...init,
  });
}

beforeEach(() => {
  process.env.BACKEND_URL = BACKEND;
  mockHeaders.mockReset();
  mockHeaders.mockResolvedValue(new Headers({ cookie: "__Host-sage_session=tok%3D; theme=dark" }));
  fetchMock.mockReset();
  global.fetch = fetchMock as unknown as typeof fetch;
});

afterEach(() => {
  if (ORIGINAL_BACKEND_URL === undefined) delete process.env.BACKEND_URL;
  else process.env.BACKEND_URL = ORIGINAL_BACKEND_URL;
});

describe("serverRequest", () => {
  it("calls the backend /api path with the incoming cookie header, uncached", async () => {
    fetchMock.mockResolvedValue(json({ ok: true }));

    await expect(serverRequest<{ ok: boolean }>("/clusters")).resolves.toEqual({ ok: true });

    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toBe(`${BACKEND}/api/clusters`);
    expect(init.cache).toBe("no-store");
    expect(init.signal).toBeInstanceOf(AbortSignal);
    const sent = new Headers(init.headers);
    // Forwarded verbatim: re-serialising parsed cookies would re-encode values.
    expect(sent.get("cookie")).toBe("__Host-sage_session=tok%3D; theme=dark");
    expect(sent.get("accept")).toBe("application/json");
  });

  it("sends no cookie header when the visitor has none", async () => {
    mockHeaders.mockResolvedValue(new Headers());
    fetchMock.mockResolvedValue(json({}));

    await serverRequest("/auth/providers");

    expect(new Headers(fetchMock.mock.calls[0][1].headers).has("cookie")).toBe(false);
  });

  it("throws an ApiError built from the error body", async () => {
    fetchMock.mockResolvedValue(
      json({ error: { code: "forbidden", message: "Admins only." } }, { status: 403 }),
    );

    const err = await rejection(serverRequest("/settings/credentials"));

    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(403);
    expect(err.code).toBe("forbidden");
  });

  it("turns a network failure into a 502 backend_unreachable ApiError", async () => {
    fetchMock.mockRejectedValue(new TypeError("fetch failed"));

    const err = await rejection(serverRequest("/clusters"));

    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(502);
    expect(err.code).toBe("backend_unreachable");
    expect(err.message).toBe(
      "SAGE could not reach its backend. Check that it is running and that BACKEND_URL is correct.",
    );
  });

  it("throws a 500 proxy_misconfigured ApiError for a bad BACKEND_URL without calling fetch", async () => {
    process.env.BACKEND_URL = "ftp://nope";

    const err = await rejection(serverRequest("/clusters"));

    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(500);
    expect(err.code).toBe("proxy_misconfigured");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("resolves to undefined on 204", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    await expect(serverRequest("/anything")).resolves.toBeUndefined();
  });
});

describe("serverRequest path safety", () => {
  // Later screens interpolate route params, which Next decodes, into this
  // path. A "../" must never move the call out of /api and into the backend's
  // /internal surface, which carries the visitor's cookie.
  it.each([
    ["dot segments climbing out of /api", "/incidents/../../internal/runtime-config"],
    ["a leading double-dot", "/../internal/runtime-config"],
    ["a double-dot in the middle", "/clusters/../auth/me"],
    ["a single dot", "/clusters/./c-1"],
    ["an encoded double-dot", "/a/%2e%2e/internal/x"],
    ["an encoded slash", "/incidents/a%2fb"],
    ["an empty segment", "//internal/runtime-config"],
    ["a trailing empty segment", "/incidents/"],
    ["a backslash", "/incidents/a\\b"],
    ["a space", "/incidents/a b"],
    ["an absolute URL", "http://evil.test/x"],
    ["a missing leading slash", "incidents"],
    ["an empty path", ""],
    ["a bare slash", "/"],
  ])("rejects %s without calling fetch", async (_label, path) => {
    const err = await rejection(serverRequest(path));

    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(400);
    expect(err.code).toBe("invalid_path");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("builds the URL from a valid path and keeps the query", async () => {
    fetchMock.mockResolvedValue(json({ items: [] }));
    const id = "6f1c2d3e-4b5a-4c6d-8e7f-0123456789ab";

    await serverRequest(`/incidents/${id}?state=resolved&limit=5`);

    const url = new URL(String(fetchMock.mock.calls[0][0]));
    expect(url.origin).toBe(BACKEND);
    expect(url.pathname).toBe(`/api/incidents/${id}`);
    expect(url.search).toBe("?state=resolved&limit=5");
  });

  it("does not treat the query string as path, even if it contains dot segments", async () => {
    fetchMock.mockResolvedValue(json({ items: [] }));

    await serverRequest("/incidents?namespace=../internal");

    const url = new URL(String(fetchMock.mock.calls[0][0]));
    expect(url.pathname).toBe("/api/incidents");
    expect(url.search).toBe("?namespace=../internal");
  });

  it("stays under /api for every path the app uses", async () => {
    // A fresh Response per call: a body can only be read once.
    fetchMock.mockImplementation(async () => json({}));

    for (const path of ["/auth/me", "/auth/providers", "/clusters", "/clusters/c-1", "/overview?window=24h"]) {
      fetchMock.mockClear();
      await serverRequest(path);
      expect(new URL(String(fetchMock.mock.calls[0][0])).pathname.startsWith("/api/")).toBe(true);
    }
  });
});

describe("getMe", () => {
  it("returns the signed-in user", async () => {
    const user = { id: "u1", email: "a@b.test", name: "Ada", role: "admin" };
    fetchMock.mockResolvedValue(json(user));

    await expect(getMe()).resolves.toEqual(user);
    expect(String(fetchMock.mock.calls[0][0])).toBe(`${BACKEND}/api/auth/me`);
  });

  it("returns null on 401", async () => {
    fetchMock.mockResolvedValue(
      json({ error: { code: "unauthenticated", message: "Sign in." } }, { status: 401 }),
    );
    await expect(getMe()).resolves.toBeNull();
  });

  it("throws on any other error so a backend outage is not shown as signed out", async () => {
    fetchMock.mockResolvedValue(new Response("boom", { status: 500, statusText: "Internal Server Error" }));
    await expect(getMe()).rejects.toMatchObject({ status: 500 });

    fetchMock.mockRejectedValue(new TypeError("fetch failed"));
    await expect(getMe()).rejects.toMatchObject({ status: 502, code: "backend_unreachable" });
  });
});

describe("getProviders", () => {
  it("returns the provider flags", async () => {
    const providers = { password: true, github: false, google: true, signup_open: false, needs_setup: true };
    fetchMock.mockResolvedValue(json(providers));

    await expect(getProviders()).resolves.toEqual(providers);
    expect(String(fetchMock.mock.calls[0][0])).toBe(`${BACKEND}/api/auth/providers`);
  });
});
