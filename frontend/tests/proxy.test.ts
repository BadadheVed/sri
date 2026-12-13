/** @jest-environment node */
import { NextRequest } from "next/server";
import { config, proxy } from "../proxy";

function request(path: string, cookie?: string): NextRequest {
  return new NextRequest(`http://localhost:3000${path}`, {
    headers: cookie ? { cookie } : {},
  });
}

// Next evaluates config.matcher before calling proxy(). These patterns only
// use literal paths and ":path*", so a small translation is enough to check
// which routes the proxy runs on.
function matches(path: string): boolean {
  const matcher = config.matcher as string[];
  return matcher.some((pattern) => {
    const source = pattern.replace(/\/:path\*$/, "(?:/.*)?");
    return new RegExp(`^${source}$`).test(path);
  });
}

describe("proxy", () => {
  it("redirects to sign-in with the original path and query in next", () => {
    const res = proxy(request("/incidents/abc?tab=audit"));

    expect(res.status).toBe(307);
    const location = new URL(res.headers.get("location") as string);
    expect(location.pathname).toBe("/sign-in");
    expect(location.searchParams.get("next")).toBe("/incidents/abc?tab=audit");
    expect(location.search).toBe("?next=%2Fincidents%2Fabc%3Ftab%3Daudit");
  });

  it("redirects when the cookie is present but empty", () => {
    const res = proxy(request("/overview", "sage_session="));
    expect(res.headers.get("location")).toContain("/sign-in");
  });

  it("redirects when only unrelated cookies are present", () => {
    const res = proxy(request("/overview", "theme=dark"));
    expect(res.headers.get("location")).toContain("/sign-in?next=%2Foverview");
  });

  it.each(["__Host-sage_session=tok", "sage_session=tok"])("lets a request with %s through", (cookie) => {
    const res = proxy(request("/clusters", cookie));

    expect(res.headers.get("location")).toBeNull();
    expect(res.headers.get("x-middleware-next")).toBe("1");
  });

  it.each(["/sign-in", "/sign-up"])(
    "never redirects %s, so a stale cookie cannot cause a loop even if the matcher changes",
    (path) => {
      for (const cookie of [undefined, "sage_session=", "theme=dark"]) {
        const res = proxy(request(path, cookie));
        expect(res.headers.get("location")).toBeNull();
        expect(res.headers.get("x-middleware-next")).toBe("1");
      }
    },
  );

  it("keeps the host and port of the original request in the redirect", () => {
    const res = proxy(request("/clusters?x=1"));
    const location = new URL(res.headers.get("location") as string);
    expect(location.origin).toBe("http://localhost:3000");
  });

  it("checks cookie presence only, not its value", () => {
    const res = proxy(request("/settings/permissions", "sage_session=not-a-real-token"));
    expect(res.headers.get("x-middleware-next")).toBe("1");
  });
});

describe("proxy on the default page /", () => {
  function destination(res: Response): URL {
    expect(res.status).toBe(307);
    return new URL(res.headers.get("location") as string);
  }

  it("sends a visitor with no cookie straight to sign-in, with no next to come back to", () => {
    const location = destination(proxy(request("/")));
    expect(location.pathname).toBe("/sign-in");
    expect(location.search).toBe("");
  });

  it.each(["__Host-sage_session=tok", "sage_session=tok"])(
    "sends a visitor with %s straight to the dashboard",
    (cookie) => {
      const location = destination(proxy(request("/", cookie)));
      expect(location.pathname).toBe("/overview");
      expect(location.search).toBe("");
    },
  );

  it.each(["sage_session=", "__Host-sage_session=", "theme=dark"])(
    "does not count %s as a session",
    (cookie) => {
      expect(destination(proxy(request("/", cookie))).pathname).toBe("/sign-in");
    },
  );

  it("drops the query string instead of carrying it to either destination", () => {
    expect(destination(proxy(request("/?utm=x"))).search).toBe("");
    expect(destination(proxy(request("/?utm=x", "sage_session=tok"))).search).toBe("");
  });

  it("keeps the host and port of the original request", () => {
    expect(destination(proxy(request("/", "sage_session=tok"))).origin).toBe("http://localhost:3000");
    expect(destination(proxy(request("/"))).origin).toBe("http://localhost:3000");
  });

  it("never sends / anywhere that leads back to /, so it cannot loop", () => {
    // The sign-in page is exempt from the proxy, and "/overview" is only
    // redirected to /sign-in, never to /.
    for (const cookie of [undefined, "sage_session=tok", "sage_session="]) {
      const first = destination(proxy(request("/", cookie)));
      expect(first.pathname).not.toBe("/");
      const second = proxy(request(first.pathname, cookie));
      const next = second.headers.get("location");
      expect(next === null || new URL(next).pathname !== "/").toBe(true);
    }
  });
});

describe("config.matcher", () => {
  it.each([
    "/",
    "/overview",
    "/incidents",
    "/incidents/abc",
    "/topology",
    "/chat",
    "/clusters",
    "/clusters/c-1/settings",
    "/settings",
    "/settings/credentials",
  ])("runs on %s", (path) => {
    expect(matches(path)).toBe(true);
  });

  it.each([
    "/sign-in",
    "/sign-up",
    "/api/auth/me",
    "/api/incidents",
    "/_next/static/chunk.js",
    "/overviewx",
    "/favicon.ico",
  ])("does not run on %s, so an expired cookie cannot cause a redirect loop", (path) => {
    expect(matches(path)).toBe(false);
  });
});
