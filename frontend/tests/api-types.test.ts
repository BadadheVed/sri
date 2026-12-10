/** @jest-environment node */
import type {
  Cluster,
  CredentialsSettings,
  IncidentFilter,
  IncidentSummary,
  Overview,
  PermissionsUpdate,
  RemediationSettings,
  RemediationUpdate,
  SecretStatus,
} from "@/lib/types";

// These fixtures are written straight from contract.md. ts-jest type-checks
// this file, so a type that drifts from the wire contract fails here at
// compile time instead of surfacing as a runtime surprise in a screen.

describe("types match contract.md", () => {
  it("Cluster has created_at, a string k8s_version and a required data_available", () => {
    const cluster: Cluster = {
      id: "c-1",
      name: "kind-sage",
      environment: "development",
      mode: "in_cluster",
      status: "connected",
      k8s_version: "",
      node_count: null,
      last_seen: null,
      created_at: "2026-11-11T10:00:00Z",
      data_available: true,
    };
    expect(cluster.created_at).toBeDefined();
  });

  it("IncidentSummary has no status and sends empty strings for 'none'", () => {
    const incident: IncidentSummary = {
      id: "i-1",
      namespace: "failtest",
      kind: "Pod",
      name: "web-1",
      failure_mode: "",
      state: "diagnosing",
      first_seen: "2026-11-11T10:00:00Z",
      last_seen: "2026-11-11T10:00:05Z",
      action_type: "",
      requires_approval: null,
      outcome: "",
    };
    // @ts-expect-error status is not part of the wire contract
    const withStatus: IncidentSummary = { ...incident, status: "detected" };
    expect(withStatus.state).toBe("diagnosing");
  });

  it("IncidentFilter filters by state and namespace, not cluster or status", () => {
    const filter: IncidentFilter = { state: "resolved", namespace: "failtest", limit: 50 };
    // @ts-expect-error cluster is not a filter in the contract
    const withCluster: IncidentFilter = { cluster: "c-1" };
    // @ts-expect-error status was renamed to state
    const withStatus: IncidentFilter = { status: "resolved" };
    expect([filter, withCluster, withStatus]).toHaveLength(3);
  });

  it("Overview.window is one of the three allowed windows", () => {
    const overview: Overview = {
      counts_by_state: {
        diagnosing: 0,
        awaiting_approval: 0,
        denied: 0,
        executing: 0,
        resolved: 3,
        unresolved: 0,
        no_action: 0,
      },
      open: 0,
      mttr_seconds_median: null,
      window: "30d",
    };
    // @ts-expect-error only 24h, 7d and 30d exist
    const bad: Overview = { ...overview, window: "90d" };
    expect(bad.open).toBe(0);
  });

  it("RemediationSettings.source is stored or default; the update has no source", () => {
    const current: RemediationSettings = { mode: "manual", max_auto_remediations: 5, source: "default" };
    const update: RemediationUpdate = { mode: "auto", max_auto_remediations: 3 };
    // @ts-expect-error source is read-only and must not be part of an update
    const withSource: RemediationUpdate = { ...update, source: "stored" };
    // @ts-expect-error only "stored" or "default"
    const bad: RemediationSettings = { ...current, source: "env" };
    expect([withSource, bad]).toHaveLength(2);
  });

  it("PermissionsUpdate uses enabled_actions and enabled_read_tools", () => {
    const update: PermissionsUpdate = { enabled_actions: ["restart_pod"], enabled_read_tools: [] };
    // @ts-expect-error the old key names are gone
    const old: PermissionsUpdate = { actions: [], read_tools: [] };
    expect([update, old]).toHaveLength(2);
  });

  it("credentials carry storage_enabled and fully populated secret statuses", () => {
    const secret: SecretStatus = { set: true, last4: "abcd", source: "stored" };
    const none: SecretStatus = { set: false, last4: "", source: "none" };
    // @ts-expect-error source is stored, env or none
    const bad: SecretStatus = { set: true, last4: "", source: "vault" };
    const credentials: CredentialsSettings = {
      storage_enabled: true,
      llm: { provider: "anthropic", model: "m", key: secret },
      slack: { channel: "#sre", bot_token: none, signing_secret: none },
      langfuse: { host: "https://lf.test", public_key: "pk", secret_key: none },
    };
    expect([bad, credentials]).toHaveLength(2);
  });
});
