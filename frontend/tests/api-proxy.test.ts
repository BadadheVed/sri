/** @jest-environment node */
import { DELETE, GET, PATCH, POST, PUT } from "../app/api/[...path]/route";

const BACKEND = "http://backend.test:9000";
const ORIGINAL_BACKEND_URL = process.env.BACKEND_URL;
const ORIGINAL_TRUST_FORWARDED_FOR = process.env.TRUST_FORWARDED_FOR;

const fetchMock = jest.fn();

function upstream(body: BodyInit | null, init: ResponseInit = {}): Response {
  return new Response(body, init);
}

beforeEach(() => {
  process.env.BACKEND_URL = BACKEND;
  delete process.env.TRUST_FORWARDED_FOR;
  fetchMock.mockReset();
  fetchMock.mockImplementation(async () =>
    upstream('{"ok":true}', { status: 200, headers: { "content-type": "application/json" } }),
  );
  global.fetch = fetchMock as unknown as typeof fetch;
});

afterEach(() => {
  jest.restoreAllMocks();
  if (ORIGINAL_BACKEND_URL === undefined) delete process.env.BACKEND_URL;
  else process.env.BACKEND_URL = ORIGINAL_BACKEND_URL;
  if (ORIGINAL_TRUST_FORWARDED_FOR === undefined) delete process.env.TRUST_FORWARDED_FOR;
  else process.env.TRUST_FORWARDED_FOR = ORIGINAL_TRUST_FORWARDED_FOR;
});

type Handler = typeof GET;

// Mirrors what Next hands a catch-all handler: the path after /api, split on
// "/" and percent-decoded. Tests that need a segment Next would never produce
// (a literal "..") pass `segments` explicitly.
function decodedSegments(url: string): string[] {
  const rest = new URL(url).pathname.replace(/^\/api\/?/, "");
  return rest === "" ? [] : rest.split("/").map((s) => decodeURIComponent(s));
}

async function call(
  handler: Handler,
  url: string,
  init: RequestInit & { segments?: string[] } = {},
): Promise<Response> {
  const { segments, ...requestInit } = init;
  const request = new Request(url, requestInit);
  return handler(request, { params: Promise.resolve({ path: segments ?? decodedSegments(url) }) });
}

function fetchedUrl(): URL {
  expect(fetchMock).toHaveBeenCalledTimes(1);
  return new URL(String(fetchMock.mock.calls[0][0]));
}

function fetchedInit(): RequestInit {
  return fetchMock.mock.calls[0][1] as RequestInit;
}

function fetchedHeaders(): Headers {
  return new Headers(fetchedInit().headers);
}

async function errorBody(res: Response): Promise<{ error: { code: string; message: string } }> {
  return res.json();
}

describe("target construction", () => {
  it("proxies to BACKEND_URL under /api and keeps the query string", async () => {
    const res = await call(GET, "http://localhost:3000/api/incidents?cluster=abc&limit=5");

    expect(res.status).toBe(200);
    const target = fetchedUrl();
    expect(target.origin).toBe(BACKEND);
    expect(target.pathname).toBe("/api/incidents");
    expect(target.search).toBe("?cluster=abc&limit=5");
  });

  it("joins nested segments", async () => {
    await call(POST, "http://localhost:3000/api/clusters/c-1/rotate-token", { method: "POST" });
    expect(fetchedUrl().pathname).toBe("/api/clusters/c-1/rotate-token");
  });

  it("defaults BACKEND_URL to localhost:8080 when it is unset", async () => {
    delete process.env.BACKEND_URL;
    await call(GET, "http://localhost:3000/api/auth/me");
    expect(fetchedUrl().origin).toBe("http://localhost:8080");
  });

  it.each([
    ["/internal/runtime-config", "/api/internal/runtime-config"],
    ["/ws/topology", "/api/ws/topology"],
    ["/slack/events", "/api/slack/events"],
  ])("never reaches the backend root: /api%s ends up at %s", async (tail, expected) => {
    await call(GET, `http://localhost:3000/api${tail}`);

    const target = fetchedUrl();
    expect(target.pathname).toBe(expected);
    expect(target.pathname.startsWith("/api/")).toBe(true);
  });

  it("cannot be steered out of /api with dot segments", async () => {
    const res = await call(GET, "http://localhost:3000/api/x", {
      segments: ["..", "internal", "runtime-config"],
    });

    expect(res.status).toBe(400);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("path validation", () => {
  it.each([
    ["a dot segment", "http://localhost:3000/api/x", ["."]],
    ["a double-dot segment", "http://localhost:3000/api/x", [".."]],
    ["a double-dot after a valid segment", "http://localhost:3000/api/x", ["auth", "..", "x"]],
    ["an empty segment", "http://localhost:3000/api/x", ["auth", "", "me"]],
    ["no segments", "http://localhost:3000/api/x", []],
    ["a space", "http://localhost:3000/api/x", ["a b"]],
    ["a tab", "http://localhost:3000/api/x", ["a\tb"]],
    ["a newline", "http://localhost:3000/api/x", ["a\nb"]],
    ["a NUL", "http://localhost:3000/api/x", ["a\u0000b"]],
    ["a decoded slash", "http://localhost:3000/api/x", ["a/b"]],
    ["a backslash", "http://localhost:3000/api/x", ["a\\b"]],
    ["a colon", "http://localhost:3000/api/x", ["a:b"]],
    ["an at sign", "http://localhost:3000/api/x", ["@evil.test"]],
    ["a question mark", "http://localhost:3000/api/x", ["a?b"]],
    ["a hash", "http://localhost:3000/api/x", ["a#b"]],
    ["a percent sign", "http://localhost:3000/api/x", ["a%b"]],
    ["a non-ASCII letter", "http://localhost:3000/api/x", ["café"]],
  ])("rejects %s", async (_label, url, segments) => {
    const res = await call(GET, url, { segments });

    expect(res.status).toBe(400);
    expect((await errorBody(res)).error.code).toBe("invalid_path");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it.each([
    "http://localhost:3000/api/a%2fb",
    "http://localhost:3000/api/a%2Fb",
    "http://localhost:3000/api/a%5cb",
    "http://localhost:3000/api/a%5Cb",
    "http://localhost:3000/api/a%2eb",
    "http://localhost:3000/api/a%2Eb",
    // A bare %2e%2e segment is collapsed by the URL parser before the handler
    // runs, so the dot-segment tests above cover it; this form survives.
    "http://localhost:3000/api/auth/%2e%2e%2finternal",
    "http://localhost:3000/api/a%252fb",
    "http://localhost:3000/api/a%00b",
  ])("rejects an encoded path %s", async (url) => {
    const res = await call(GET, url);

    expect(res.status).toBe(400);
    expect((await errorBody(res)).error.code).toBe("invalid_path");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("rejects an encoded separator in the raw path even when the decoded segments look harmless", async () => {
    const res = await call(GET, "http://localhost:3000/api/%2e%2e%2finternal/runtime-config", {
      segments: ["x"],
    });

    expect(res.status).toBe(400);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("accepts UUIDs, dots, dashes and tildes", async () => {
    const id = "6f1c2d3e-4b5a-4c6d-8e7f-0123456789ab";
    const res = await call(GET, `http://localhost:3000/api/incidents/${id}`);

    expect(res.status).toBe(200);
    expect(fetchedUrl().pathname).toBe(`/api/incidents/${id}`);
  });

  it("does not validate the query string, which is forwarded as sent", async () => {
    await call(GET, "http://localhost:3000/api/incidents?namespace=a%2Fb&status=x%20y");
    expect(fetchedUrl().search).toBe("?namespace=a%2Fb&status=x%20y");
  });
});

describe("BACKEND_URL validation", () => {
  it.each(["", "not a url", "ftp://backend.test", "javascript:alert(1)", "//backend.test"])(
    "answers 500 proxy_misconfigured for %p without calling fetch",
    async (value) => {
      process.env.BACKEND_URL = value;

      const res = await call(GET, "http://localhost:3000/api/auth/me");

      expect(res.status).toBe(500);
      expect((await errorBody(res)).error.code).toBe("proxy_misconfigured");
      expect(res.headers.get("cache-control")).toBe("no-store");
      expect(fetchMock).not.toHaveBeenCalled();
    },
  );

  it("is checked per request, so fixing the variable recovers without a restart", async () => {
    process.env.BACKEND_URL = "nope";
    expect((await call(GET, "http://localhost:3000/api/auth/me")).status).toBe(500);

    process.env.BACKEND_URL = BACKEND;
    expect((await call(GET, "http://localhost:3000/api/auth/me")).status).toBe(200);
  });

  it("accepts https", async () => {
    process.env.BACKEND_URL = "https://sage.internal";
    await call(GET, "http://localhost:3000/api/auth/me");
    expect(fetchedUrl().origin).toBe("https://sage.internal");
  });
});

describe("request headers", () => {
  it("forwards only the allowlisted headers", async () => {
    await call(POST, "http://localhost:3000/api/auth/login", {
      method: "POST",
      body: "{}",
      headers: {
        cookie: "sage_session=abc",
        "content-type": "application/json",
        accept: "application/json",
        origin: "http://localhost:3000",
        "user-agent": "jest",
        "accept-language": "en-IN",
        "x-forwarded-for": "203.0.113.9",
        authorization: "Bearer stolen",
        "proxy-authorization": "Basic abc",
        "proxy-connection": "keep-alive",
        connection: "keep-alive, x-secret",
        "keep-alive": "timeout=5",
        te: "trailers",
        trailer: "x-checksum",
        upgrade: "websocket",
        "x-forwarded-host": "evil.test",
        "x-forwarded-proto": "https",
        "x-middleware-subrequest": "1",
        "x-api-key": "k",
      },
    });

    const sent = fetchedHeaders();
    expect(sent.get("cookie")).toBe("sage_session=abc");
    expect(sent.get("content-type")).toBe("application/json");
    expect(sent.get("accept")).toBe("application/json");
    expect(sent.get("origin")).toBe("http://localhost:3000");
    expect(sent.get("user-agent")).toBe("jest");
    expect(sent.get("accept-language")).toBe("en-IN");

    for (const name of [
      "x-forwarded-for",
      "authorization",
      "proxy-authorization",
      "proxy-connection",
      "connection",
      "keep-alive",
      "te",
      "trailer",
      "upgrade",
      "x-forwarded-host",
      "x-forwarded-proto",
      "x-middleware-subrequest",
      "x-api-key",
    ]) {
      expect(sent.has(name)).toBe(false);
    }
  });

  describe("x-forwarded-for (TRUST_FORWARDED_FOR)", () => {
    // The backend keys its per-IP login limit on this header, so a client that
    // can choose it can dodge the limit. It is only passed on when the
    // operator says a trusted proxy in front of the frontend wrote it.
    const spoofed = { "x-forwarded-for": "203.0.113.9" };

    it("is dropped when TRUST_FORWARDED_FOR is unset", async () => {
      await call(POST, "http://localhost:3000/api/auth/login", { method: "POST", body: "{}", headers: spoofed });
      expect(fetchedHeaders().has("x-forwarded-for")).toBe(false);
    });

    it.each(["false", "", "1", "yes", "TRUE", " true"])("is dropped when TRUST_FORWARDED_FOR is %j", async (value) => {
      process.env.TRUST_FORWARDED_FOR = value;
      await call(GET, "http://localhost:3000/api/auth/me", { headers: spoofed });
      expect(fetchedHeaders().has("x-forwarded-for")).toBe(false);
    });

    it("is forwarded unchanged when TRUST_FORWARDED_FOR is true", async () => {
      process.env.TRUST_FORWARDED_FOR = "true";
      await call(POST, "http://localhost:3000/api/auth/login", {
        method: "POST",
        body: "{}",
        headers: { "x-forwarded-for": "198.51.100.7, 203.0.113.9" },
      });
      expect(fetchedHeaders().get("x-forwarded-for")).toBe("198.51.100.7, 203.0.113.9");
    });

    it("is read on each request, so changing it needs no restart", async () => {
      process.env.TRUST_FORWARDED_FOR = "true";
      await call(GET, "http://localhost:3000/api/auth/me", { headers: spoofed });
      expect(fetchedHeaders().get("x-forwarded-for")).toBe("203.0.113.9");

      fetchMock.mockClear();
      process.env.TRUST_FORWARDED_FOR = "false";
      await call(GET, "http://localhost:3000/api/auth/me", { headers: spoofed });
      expect(fetchedHeaders().has("x-forwarded-for")).toBe(false);
    });

    it("still forwards the other allowlisted headers when it is true", async () => {
      process.env.TRUST_FORWARDED_FOR = "true";
      await call(GET, "http://localhost:3000/api/auth/me", {
        headers: { ...spoofed, cookie: "sage_session=abc", authorization: "Bearer stolen" },
      });
      const sent = fetchedHeaders();
      expect(sent.get("cookie")).toBe("sage_session=abc");
      expect(sent.has("authorization")).toBe(false);
    });
  });

  it("never sets host from the incoming request", async () => {
    await call(GET, "http://localhost:3000/api/auth/me", { headers: { host: "evil.test" } });
    expect(fetchedHeaders().has("host")).toBe(false);
  });

  it("forwards origin unchanged because the backend CSRF check compares it", async () => {
    await call(POST, "http://localhost:3000/api/settings/remediation", {
      method: "POST",
      body: "{}",
      headers: { origin: "https://sage.example.com:8443", "content-type": "application/json" },
    });
    expect(fetchedHeaders().get("origin")).toBe("https://sage.example.com:8443");
  });

  it("sends no origin when the browser sent none", async () => {
    await call(GET, "http://localhost:3000/api/auth/me");
    expect(fetchedHeaders().has("origin")).toBe(false);
  });
});

describe("request body and fetch options", () => {
  it("passes the body bytes through unparsed for methods that carry one", async () => {
    const payload = '{"email":"a@b.test","password":"p"}';
    await call(POST, "http://localhost:3000/api/auth/login", {
      method: "POST",
      body: payload,
      headers: { "content-type": "application/json" },
    });

    const body = fetchedInit().body as ArrayBuffer;
    expect(new TextDecoder().decode(body)).toBe(payload);
    expect(fetchedInit().method).toBe("POST");
  });

  it.each([
    ["PUT", PUT],
    ["PATCH", PATCH],
  ])("forwards a %s body", async (method, handler) => {
    await call(handler, "http://localhost:3000/api/settings/remediation", {
      method,
      body: '{"mode":"manual"}',
      headers: { "content-type": "application/json" },
    });

    expect(fetchedInit().method).toBe(method);
    expect(new TextDecoder().decode(fetchedInit().body as ArrayBuffer)).toBe('{"mode":"manual"}');
  });

  it("sends no body for GET and DELETE, nor for an empty POST", async () => {
    await call(GET, "http://localhost:3000/api/clusters");
    expect(fetchedInit().body).toBeUndefined();

    fetchMock.mockClear();
    await call(DELETE, "http://localhost:3000/api/clusters/c-1", { method: "DELETE" });
    expect(fetchedInit().method).toBe("DELETE");
    expect(fetchedInit().body).toBeUndefined();

    fetchMock.mockClear();
    await call(POST, "http://localhost:3000/api/auth/logout", { method: "POST" });
    expect(fetchedInit().body).toBeUndefined();
  });

  it("does not follow redirects, never caches and sets a 15 second timeout", async () => {
    const timeout = jest.spyOn(AbortSignal, "timeout");

    await call(GET, "http://localhost:3000/api/auth/me");

    const init = fetchedInit();
    expect(init.redirect).toBe("manual");
    expect(init.cache).toBe("no-store");
    expect(init.signal).toBeInstanceOf(AbortSignal);
    expect(timeout).toHaveBeenCalledWith(15_000);
  });

  it("gives the chat 65 seconds, longer than the backend's 60, and everything else 15", async () => {
    const timeout = jest.spyOn(AbortSignal, "timeout");

    await call(POST, "http://localhost:3000/api/chat", { method: "POST", body: "{}" });
    expect(timeout).toHaveBeenLastCalledWith(65_000);

    await call(POST, "http://localhost:3000/api/chat/other", { method: "POST", body: "{}" });
    expect(timeout).toHaveBeenLastCalledWith(15_000);

    await call(GET, "http://localhost:3000/api/clusters");
    expect(timeout).toHaveBeenLastCalledWith(15_000);
  });

  it("refuses a body larger than 1 MiB before reading it", async () => {
    const res = await call(POST, "http://localhost:3000/api/auth/login", {
      method: "POST",
      body: "{}",
      headers: { "content-type": "application/json", "content-length": String(1024 * 1024 + 1) },
    });

    expect(res.status).toBe(413);
    expect((await errorBody(res)).error.code).toBe("payload_too_large");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("refuses a body larger than 1 MiB even without a content-length header", async () => {
    const res = await call(POST, "http://localhost:3000/api/auth/login", {
      method: "POST",
      body: "x".repeat(1024 * 1024 + 1),
    });

    expect(res.status).toBe(413);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("response", () => {
  it("returns the upstream status and body and forces no-store", async () => {
    fetchMock.mockResolvedValue(
      upstream('{"error":{"code":"unauthenticated","message":"Sign in."}}', {
        status: 401,
        headers: { "content-type": "application/json", "cache-control": "public, max-age=600" },
      }),
    );

    const res = await call(GET, "http://localhost:3000/api/auth/me");

    expect(res.status).toBe(401);
    expect(res.headers.get("content-type")).toBe("application/json");
    expect(res.headers.get("cache-control")).toBe("no-store");
    expect(await res.json()).toEqual({ error: { code: "unauthenticated", message: "Sign in." } });
  });

  it("keeps every Set-Cookie header separate, including ones with commas in Expires", async () => {
    const headers = new Headers({ "content-type": "application/json" });
    headers.append(
      "set-cookie",
      "__Host-sage_session=tok; Path=/; HttpOnly; Secure; SameSite=Lax; Expires=Wed, 21 Oct 2026 07:28:00 GMT",
    );
    headers.append("set-cookie", "sage_csrf=1; Path=/; SameSite=Lax");
    fetchMock.mockResolvedValue(upstream('{"user":{}}', { status: 201, headers }));

    const res = await call(POST, "http://localhost:3000/api/auth/signup", {
      method: "POST",
      body: "{}",
    });

    expect(res.status).toBe(201);
    expect(res.headers.getSetCookie()).toEqual([
      "__Host-sage_session=tok; Path=/; HttpOnly; Secure; SameSite=Lax; Expires=Wed, 21 Oct 2026 07:28:00 GMT",
      "sage_csrf=1; Path=/; SameSite=Lax",
    ]);
  });

  it("passes a 302 and its location through untouched without following it", async () => {
    fetchMock.mockResolvedValue(
      upstream(null, {
        status: 302,
        headers: { location: "https://github.com/login/oauth/authorize?client_id=x&state=y" },
      }),
    );

    const res = await call(GET, "http://localhost:3000/api/auth/oauth/github/start?next=%2Foverview");

    expect(fetchedInit().redirect).toBe("manual");
    expect(res.status).toBe(302);
    expect(res.headers.get("location")).toBe(
      "https://github.com/login/oauth/authorize?client_id=x&state=y",
    );
  });

  it("copies retry-after", async () => {
    fetchMock.mockResolvedValue(upstream("{}", { status: 429, headers: { "retry-after": "30" } }));

    const res = await call(POST, "http://localhost:3000/api/auth/login", { method: "POST" });

    expect(res.status).toBe(429);
    expect(res.headers.get("retry-after")).toBe("30");
  });

  it("answers 204 with no body", async () => {
    fetchMock.mockResolvedValue(upstream(null, { status: 204 }));

    const res = await call(POST, "http://localhost:3000/api/auth/logout", { method: "POST" });

    expect(res.status).toBe(204);
    expect(await res.text()).toBe("");
  });

  it("does not leak other upstream headers", async () => {
    fetchMock.mockResolvedValue(
      upstream("{}", {
        status: 200,
        headers: {
          "content-type": "application/json",
          server: "sage-backend/1.0",
          "x-powered-by": "go",
          "access-control-allow-origin": "*",
          "content-encoding": "gzip",
        },
      }),
    );

    const res = await call(GET, "http://localhost:3000/api/auth/providers");

    for (const name of ["server", "x-powered-by", "access-control-allow-origin", "content-encoding"]) {
      expect(res.headers.has(name)).toBe(false);
    }
  });
});

describe("upstream failures", () => {
  const unreachable = {
    error: {
      code: "backend_unreachable",
      message:
        "SAGE could not reach its backend. Check that it is running and that BACKEND_URL is correct.",
    },
  };

  it("answers 502 when fetch rejects", async () => {
    fetchMock.mockRejectedValue(new TypeError("fetch failed"));

    const res = await call(GET, "http://localhost:3000/api/auth/me");

    expect(res.status).toBe(502);
    expect(await res.json()).toEqual(unreachable);
    expect(res.headers.get("cache-control")).toBe("no-store");
  });

  it("answers 502 when the timeout fires", async () => {
    jest
      .spyOn(AbortSignal, "timeout")
      .mockReturnValue(AbortSignal.abort(new DOMException("The operation timed out.", "TimeoutError")));
    fetchMock.mockImplementation(async (_url: unknown, init: RequestInit) => {
      if (init.signal?.aborted) throw init.signal.reason;
      return upstream("{}");
    });

    const res = await call(GET, "http://localhost:3000/api/incidents");

    expect(res.status).toBe(502);
    expect(await res.json()).toEqual(unreachable);
  });

  it("does not put the backend address or the thrown error in the response", async () => {
    fetchMock.mockRejectedValue(new Error(`connect ECONNREFUSED ${BACKEND}`));

    const res = await call(GET, "http://localhost:3000/api/auth/me");

    expect(JSON.stringify(await res.json())).not.toContain("backend.test");
  });
});

describe("methods", () => {
  it.each([
    ["GET", GET],
    ["POST", POST],
    ["PUT", PUT],
    ["PATCH", PATCH],
    ["DELETE", DELETE],
  ])("%s forwards its own method", async (method, handler) => {
    await call(handler, "http://localhost:3000/api/clusters/c-1", { method });
    expect(fetchedInit().method).toBe(method);
  });
});
