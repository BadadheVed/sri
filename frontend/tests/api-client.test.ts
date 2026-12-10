/** @jest-environment node */
import { ApiError, auth, chat, clusters, incidents, overview, settings, topologyTicket } from "@/lib/api";

const fetchMock = jest.fn();

function json(body: unknown, init: ResponseInit = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { "content-type": "application/json" },
    ...init,
  });
}

// Each call gets a fresh Response: a body can only be read once.
function reply(make: () => Response): void {
  fetchMock.mockImplementation(async () => make());
}

function lastCall(): { url: string; init: RequestInit } {
  const [url, init] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1];
  return { url: String(url), init: init as RequestInit };
}

beforeEach(() => {
  fetchMock.mockReset();
  global.fetch = fetchMock as unknown as typeof fetch;
});

describe("request plumbing", () => {
  it("calls the same-origin /api path with cookies and parses JSON", async () => {
    reply(() => json({ id: "u1", email: "a@b.test", name: "Ada", role: "admin" }));

    const me = await auth.me();

    expect(me).toEqual({ id: "u1", email: "a@b.test", name: "Ada", role: "admin" });
    const { url, init } = lastCall();
    expect(url).toBe("/api/auth/me");
    expect(init.method).toBe("GET");
    expect(init.credentials).toBe("same-origin");
    expect(init.body).toBeUndefined();
    expect(new Headers(init.headers).has("content-type")).toBe(false);
  });

  it("resolves to undefined on 204", async () => {
    reply(() => new Response(null, { status: 204 }));
    await expect(auth.logout()).resolves.toBeUndefined();
    expect(lastCall().init.method).toBe("POST");
  });

  it("serialises a JSON body and sets the content type", async () => {
    reply(() => json({ user: { id: "u1" } }, { status: 201 }));

    await auth.signup({ email: "a@b.test", password: "correct horse", name: "Ada", setup_token: "tok" });

    const { url, init } = lastCall();
    expect(url).toBe("/api/auth/signup");
    expect(init.method).toBe("POST");
    expect(new Headers(init.headers).get("content-type")).toBe("application/json");
    expect(JSON.parse(init.body as string)).toEqual({
      email: "a@b.test",
      password: "correct horse",
      name: "Ada",
      setup_token: "tok",
    });
  });

  it("login posts the credentials", async () => {
    reply(() => json({ user: { id: "u1" } }));
    await auth.login({ email: "a@b.test", password: "pw" });
    expect(lastCall().url).toBe("/api/auth/login");
    expect(JSON.parse(lastCall().init.body as string)).toEqual({ email: "a@b.test", password: "pw" });
  });
});

describe("errors", () => {
  it("throws an ApiError built from the error body", async () => {
    reply(() =>
      json({ error: { code: "account_exists", message: "An account with this email exists." } }, { status: 409 }),
    );

    const err = await auth.signup({ email: "a@b.test", password: "x", name: "A" }).catch((e) => e);

    expect(err).toBeInstanceOf(ApiError);
    expect(err).toBeInstanceOf(Error);
    expect(err.status).toBe(409);
    expect(err.code).toBe("account_exists");
    expect(err.message).toBe("An account with this email exists.");
    expect(err.name).toBe("ApiError");
  });

  it("falls back to code unknown and the status text for a non-JSON body", async () => {
    reply(() =>
      new Response("<html>Bad gateway</html>", { status: 502, statusText: "Bad Gateway" }),
    );

    const err = await clusters.list().catch((e) => e);

    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(502);
    expect(err.code).toBe("unknown");
    expect(err.message).toBe("Bad Gateway");
  });

  it("falls back for JSON that is not an error body", async () => {
    reply(() => json({ detail: "nope" }, { status: 500, statusText: "Internal Server Error" }));

    const err = await clusters.list().catch((e) => e);

    expect(err.code).toBe("unknown");
    expect(err.message).toBe("Internal Server Error");
  });

  it("falls back for an empty error body with no status text", async () => {
    reply(() => new Response(null, { status: 503 }));

    const err = await clusters.list().catch((e) => e);

    expect(err.status).toBe(503);
    expect(err.code).toBe("unknown");
    expect(err.message).toBe("Request failed with status 503");
  });

  it("keeps the proxy's backend_unreachable error usable by callers", async () => {
    reply(() =>
      json({ error: { code: "backend_unreachable", message: "SAGE could not reach its backend." } }, { status: 502 }),
    );

    const err = await overview().catch((e) => e);

    expect(err.status).toBe(502);
    expect(err.code).toBe("backend_unreachable");
  });
});

describe("query strings", () => {
  it("builds incident filters (state, namespace, limit) and skips undefined values", async () => {
    reply(() => json({ items: [] }));

    await incidents.list({ state: "awaiting_approval", namespace: "fail test", limit: 20 });
    expect(lastCall().url).toBe("/api/incidents?state=awaiting_approval&namespace=fail+test&limit=20");

    await incidents.list({ state: undefined, namespace: "failtest" });
    expect(lastCall().url).toBe("/api/incidents?namespace=failtest");
  });

  it("unwraps the {items} envelope and treats a null list as empty", async () => {
    const item = { id: "i-1", state: "resolved" };
    reply(() => json({ items: [item] }));
    await expect(incidents.list()).resolves.toEqual([item]);

    reply(() => json({ items: null }));
    await expect(incidents.list()).resolves.toEqual([]);
  });

  it("sends no question mark when there are no params", async () => {
    reply(() => json({ items: [] }));

    await incidents.list();
    expect(lastCall().url).toBe("/api/incidents");

    await incidents.list({});
    expect(lastCall().url).toBe("/api/incidents");
  });

  it("passes the window to overview only when given", async () => {
    reply(() => json({ counts_by_state: {}, open: 0, mttr_seconds_median: null, window: "7d" }));

    await overview();
    expect(lastCall().url).toBe("/api/overview");

    await overview("24h");
    expect(lastCall().url).toBe("/api/overview?window=24h");
  });
});

describe("clusters", () => {
  it("lists, treating a null body as an empty list", async () => {
    reply(() => json(null));
    await expect(clusters.list()).resolves.toEqual([]);
    expect(lastCall().url).toBe("/api/clusters");
  });

  it("gets one cluster and encodes the id", async () => {
    reply(() => json({ id: "c-1" }));
    await clusters.get("c-1");
    expect(lastCall().url).toBe("/api/clusters/c-1");

    await clusters.get("a/b");
    expect(lastCall().url).toBe("/api/clusters/a%2Fb");
  });

  it("creates with a JSON body and returns the one-time token", async () => {
    reply(() => json({ cluster: { id: "c-2" }, agent_token: "tok" }, { status: 201 }));

    const created = await clusters.create({ name: "prod-eu", environment: "production" });

    expect(created.agent_token).toBe("tok");
    expect(lastCall().init.method).toBe("POST");
    expect(JSON.parse(lastCall().init.body as string)).toEqual({ name: "prod-eu", environment: "production" });
  });

  it("rotates a token and removes a cluster", async () => {
    fetchMock.mockResolvedValueOnce(json({ agent_token: "new" }));
    const rotated = await clusters.rotateToken("c-2");
    expect(lastCall().url).toBe("/api/clusters/c-2/rotate-token");
    expect(lastCall().init.method).toBe("POST");
    expect(rotated.agent_token).toBe("new");

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }));
    await expect(clusters.remove("c-2")).resolves.toBeUndefined();
    expect(lastCall().url).toBe("/api/clusters/c-2");
    expect(lastCall().init.method).toBe("DELETE");
  });
});

describe("incidents and providers", () => {
  it("gets one incident by id", async () => {
    reply(() => json({ id: "i-1" }));
    await incidents.get("i-1");
    expect(lastCall().url).toBe("/api/incidents/i-1");
  });

  it("reads the sign-in providers", async () => {
    reply(() =>
      json({ password: true, github: false, google: false, signup_open: false, needs_setup: true }),
    );
    const providers = await auth.providers();
    expect(providers.needs_setup).toBe(true);
    expect(lastCall().url).toBe("/api/auth/providers");
  });

  it("requests a topology ticket with POST", async () => {
    reply(() => json({ ticket: "t", expires_at: "2026-11-11T10:00:00Z" }));
    const ticket = await topologyTicket();
    expect(ticket.ticket).toBe("t");
    expect(lastCall().url).toBe("/api/topology/ticket");
    expect(lastCall().init.method).toBe("POST");
  });

  it("passes an abort signal through to fetch", async () => {
    reply(() => json({ ticket: "t", expires_at: "2026-11-11T10:00:00Z" }));
    const controller = new AbortController();
    await topologyTicket(controller.signal);
    expect(lastCall().init.signal).toBe(controller.signal);
  });
});

describe("settings", () => {
  it("reads and writes remediation", async () => {
    reply(() => json({ mode: "manual", max_auto_remediations: 5, source: "default" }));

    await settings.getRemediation();
    expect(lastCall().url).toBe("/api/settings/remediation");
    expect(lastCall().init.method).toBe("GET");

    await settings.putRemediation({ mode: "auto", max_auto_remediations: 3 });
    expect(lastCall().init.method).toBe("PUT");
    expect(JSON.parse(lastCall().init.body as string)).toEqual({ mode: "auto", max_auto_remediations: 3 });
  });

  it("does not send the read-only source field when a GET result is passed back", async () => {
    reply(() => json({ mode: "manual", max_auto_remediations: 5, source: "default" }));
    const current = await settings.getRemediation();

    await settings.putRemediation({ ...current, mode: "auto" });

    // The backend decodes bodies strictly, so an unknown field would be a 400.
    expect(JSON.parse(lastCall().init.body as string)).toEqual({ mode: "auto", max_auto_remediations: 5 });
  });

  it("reads and writes permissions as lists of enabled names", async () => {
    reply(() => json({ actions: [], read_tools: [], safety_floor: [] }));

    await settings.getPermissions();
    expect(lastCall().url).toBe("/api/settings/permissions");

    await settings.putPermissions({
      enabled_actions: ["restart_pod"],
      enabled_read_tools: ["get_pod_logs"],
    });
    expect(lastCall().init.method).toBe("PUT");
    expect(JSON.parse(lastCall().init.body as string)).toEqual({
      enabled_actions: ["restart_pod"],
      enabled_read_tools: ["get_pod_logs"],
    });
  });

  it("encodes the three secret states: replace, unchanged, clear", async () => {
    reply(() => json({}));

    await settings.putCredentials({
      llm: { provider: "anthropic", key: "sk-new-value-123456" },
      slack: { bot_token: null, signing_secret: undefined, channel: "#sre" },
      langfuse: { secret_key: "" },
    });

    expect(lastCall().url).toBe("/api/settings/credentials");
    expect(lastCall().init.method).toBe("PUT");
    const body = lastCall().init.body as string;
    expect(JSON.parse(body)).toEqual({
      llm: { provider: "anthropic", key: "sk-new-value-123456" },
      slack: { bot_token: null, channel: "#sre" },
      langfuse: { secret_key: "" },
    });
    expect(body).not.toContain("signing_secret");
  });

  it("reads credentials", async () => {
    reply(() => json({ llm: { provider: "anthropic", model: "m", key: { set: true, last4: "abcd" } } }));
    await settings.getCredentials();
    expect(lastCall().url).toBe("/api/settings/credentials");
  });
});

describe("chat", () => {
  it("posts the conversation to /api/chat and returns the reply with its tool names", async () => {
    reply(() => json({ reply: "All good", tool_calls: [{ name: "cluster_overview" }] }));
    const controller = new AbortController();

    const answer = await chat([{ role: "user", content: "How is my cluster?" }], controller.signal);

    expect(answer).toEqual({ reply: "All good", tool_calls: [{ name: "cluster_overview" }] });
    const { url, init } = lastCall();
    expect(url).toBe("/api/chat");
    expect(init.method).toBe("POST");
    expect(init.signal).toBe(controller.signal);
    expect(JSON.parse(init.body as string)).toEqual({ messages: [{ role: "user", content: "How is my cluster?" }] });
  });

  it("throws an ApiError carrying the backend's code", async () => {
    reply(() => json({ error: { code: "tools_disabled", message: "x" } }, { status: 409 }));
    await expect(chat([{ role: "user", content: "hi" }])).rejects.toMatchObject({ status: 409, code: "tools_disabled" });
  });
});
