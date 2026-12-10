import { ApiError } from "@/lib/api";
import { loadActiveCluster, loadOrRedirect } from "@/lib/incident-data";
import type { Cluster } from "@/lib/types";

const mockServerRequest = jest.fn();
jest.mock("@/lib/api-server", () => ({ serverRequest: (path: string) => mockServerRequest(path) }));

const mockRedirect = jest.fn((to: string): never => {
  throw new Error(`NEXT_REDIRECT ${to}`);
});
const mockNotFound = jest.fn((): never => {
  throw new Error("NEXT_NOT_FOUND");
});
jest.mock("next/navigation", () => ({
  redirect: (to: string) => mockRedirect(to),
  notFound: () => mockNotFound(),
}));

// cache() only de-duplicates inside a React server render; outside one it is a pass-through.
function cluster(overrides: Partial<Cluster> & Pick<Cluster, "id">): Cluster {
  return {
    name: overrides.id,
    environment: "production",
    mode: "agent",
    status: "connected",
    k8s_version: "",
    node_count: null,
    last_seen: null,
    created_at: "2026-01-01T00:00:00Z",
    data_available: false,
    ...overrides,
  };
}

beforeEach(() => {
  mockServerRequest.mockReset();
  mockRedirect.mockClear();
  mockNotFound.mockClear();
});

describe("loadOrRedirect", () => {
  it("returns the data", async () => {
    mockServerRequest.mockResolvedValue({ ok: 1 });
    await expect(loadOrRedirect("/x")).resolves.toEqual({ data: { ok: 1 } });
  });

  it("sends a 401 to sign-in", async () => {
    mockServerRequest.mockRejectedValue(new ApiError(401, "unauthorized", "no"));
    await expect(loadOrRedirect("/x")).rejects.toThrow("NEXT_REDIRECT /sign-in");
  });

  it("turns a 404 into notFound when asked to", async () => {
    mockServerRequest.mockRejectedValue(new ApiError(404, "not_found", "no"));
    await expect(loadOrRedirect("/x", { missing: true })).rejects.toThrow("NEXT_NOT_FOUND");
    await expect(loadOrRedirect("/x")).resolves.toEqual({ error: expect.objectContaining({ status: 404 }) });
  });

  it("treats a path the client refuses to send as missing too", async () => {
    mockServerRequest.mockRejectedValue(new ApiError(400, "invalid_path", "bad"));
    await expect(loadOrRedirect("/x", { missing: true })).rejects.toThrow("NEXT_NOT_FOUND");
  });

  it("returns other API failures as a value instead of throwing", async () => {
    mockServerRequest.mockRejectedValue(new ApiError(502, "backend_unreachable", "down"));
    await expect(loadOrRedirect("/x")).resolves.toEqual({ error: expect.objectContaining({ status: 502 }) });
  });

  it("rethrows anything that is not an ApiError (Next control-flow signals)", async () => {
    mockServerRequest.mockRejectedValue(new Error("DYNAMIC_SERVER_USAGE"));
    await expect(loadOrRedirect("/x")).rejects.toThrow("DYNAMIC_SERVER_USAGE");
  });
});

describe("loadActiveCluster", () => {
  it("picks the cluster the URL names, else the in-cluster one", async () => {
    const list = [cluster({ id: "c2" }), cluster({ id: "home", mode: "in_cluster", data_available: true })];
    mockServerRequest.mockResolvedValue(list);
    await expect(loadActiveCluster("c2")).resolves.toMatchObject({ cluster: { id: "c2" } });
    await expect(loadActiveCluster(undefined)).resolves.toMatchObject({ cluster: { id: "home" } });
  });

  it("treats a null list (a Go nil slice) as no clusters", async () => {
    mockServerRequest.mockResolvedValue(null);
    await expect(loadActiveCluster(undefined)).resolves.toEqual({ cluster: null });
  });

  it("reports a failed cluster list as an error value", async () => {
    mockServerRequest.mockRejectedValue(new ApiError(500, "internal", "boom"));
    await expect(loadActiveCluster(undefined)).resolves.toEqual({ error: expect.objectContaining({ status: 500 }) });
  });
});
