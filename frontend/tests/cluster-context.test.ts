import { resolveActiveCluster, withCluster } from "@/lib/cluster-context";
import type { Cluster } from "@/lib/types";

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

const home = cluster({ id: "home", mode: "in_cluster", data_available: true });
const staging = cluster({ id: "staging", environment: "staging" });
const edge = cluster({ id: "edge", environment: "development" });

describe("resolveActiveCluster", () => {
  test("returns the cluster whose id equals the parameter", () => {
    expect(resolveActiveCluster("staging", [home, staging, edge])).toBe(staging);
  });

  test("an unknown id falls back to the in-cluster cluster", () => {
    expect(resolveActiveCluster("gone", [staging, home, edge])).toBe(home);
  });

  test("a missing, null or empty parameter prefers the in-cluster cluster, wherever it sits in the list", () => {
    const list = [staging, edge, home];
    expect(resolveActiveCluster(undefined, list)).toBe(home);
    expect(resolveActiveCluster(null, list)).toBe(home);
    expect(resolveActiveCluster("", list)).toBe(home);
  });

  test("a known id wins over the in-cluster preference", () => {
    expect(resolveActiveCluster("edge", [home, edge])).toBe(edge);
  });

  test("without an in-cluster cluster it falls back to the first", () => {
    expect(resolveActiveCluster("gone", [staging, edge])).toBe(staging);
    expect(resolveActiveCluster(null, [edge, staging])).toBe(edge);
  });

  test("an empty list resolves to null", () => {
    expect(resolveActiveCluster("home", [])).toBeNull();
    expect(resolveActiveCluster(null, [])).toBeNull();
  });
});

describe("withCluster", () => {
  test("appends the parameter to a bare path", () => {
    expect(withCluster("/overview", "c1")).toBe("/overview?cluster=c1");
  });

  test("replaces an existing cluster parameter in place", () => {
    expect(withCluster("/overview?cluster=old", "c1")).toBe("/overview?cluster=c1");
    expect(withCluster("/incidents?cluster=old&state=resolved", "c1")).toBe("/incidents?cluster=c1&state=resolved");
  });

  test("keeps other parameters and puts the new one after them", () => {
    expect(withCluster("/incidents?state=awaiting_approval&namespace=default", "c1")).toBe(
      "/incidents?state=awaiting_approval&namespace=default&cluster=c1",
    );
  });

  test("keeps the hash after the query", () => {
    expect(withCluster("/settings#permissions", "c1")).toBe("/settings?cluster=c1#permissions");
    expect(withCluster("/incidents?state=denied#top", "c1")).toBe("/incidents?state=denied&cluster=c1#top");
    expect(withCluster("/incidents?cluster=old#top", "c1")).toBe("/incidents?cluster=c1#top");
  });

  test("collapses repeated cluster parameters into one", () => {
    expect(withCluster("/overview?cluster=a&cluster=b", "c1")).toBe("/overview?cluster=c1");
  });

  test("encodes an id that is not URL safe", () => {
    expect(withCluster("/overview", "a b&c=d")).toBe("/overview?cluster=a+b%26c%3Dd");
  });

  test("a null cluster removes the parameter and leaves the rest alone", () => {
    expect(withCluster("/overview?cluster=old", null)).toBe("/overview");
    expect(withCluster("/incidents?cluster=old&state=denied#top", null)).toBe("/incidents?state=denied#top");
    expect(withCluster("/clusters", null)).toBe("/clusters");
  });

  test("a bare question mark does not leave a dangling one behind", () => {
    expect(withCluster("/overview?", "c1")).toBe("/overview?cluster=c1");
    expect(withCluster("/overview?", null)).toBe("/overview");
  });
});
