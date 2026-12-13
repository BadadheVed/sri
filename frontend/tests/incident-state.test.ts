import {
  INCIDENT_STATES,
  buildTimeline,
  failureModeWords,
  formatAbsoluteTime,
  formatClockTime,
  formatDuration,
  formatMttr,
  formatRelativeTime,
  humaniseEventName,
  incidentDisplay,
  incidentStateInfo,
  incidentsHref,
  parseIncidentQuery,
  parseWindow,
  humaniseOutcome,
} from "@/lib/incident-state";
import type { IncidentDetail } from "@/lib/types";

describe("incidentDisplay", () => {
  const held = {
    id: "a1",
    action_type: "rollback_deployment",
    status: "pending",
    requires_approval: true,
    approval_reason: null,
    outcome: null,
    executed_at: null,
    verified_at: null,
    created_at: "2026-11-12T10:00:13Z",
  };
  const approved = { action_id: "a1", decision: "approved", decided_by: "ada@example.com", decided_at: "2026-11-12T10:00:20Z" };

  it("says approved, running while an approved fix has not finished", () => {
    const display = incidentDisplay(incident({ state: "executing", actions: [held], approvals: [approved] }));
    expect(display).toEqual({
      label: "Approved, running",
      tone: "info",
      note:
        "Approved on Slack; SAGE is running the fix. If this stays here for more than a few minutes, the backend may have restarted before running it; check the audit log and trigger it again.",
    });
  });

  it("keeps Executing when the fix has run", () => {
    const executed = { ...held, status: "executed", executed_at: "2026-11-12T10:00:30Z" };
    expect(incidentDisplay(incident({ state: "executing", actions: [executed], approvals: [approved] })).label).toBe("Executing");
  });

  it("keeps Executing for an auto-approved fix that needs no approval", () => {
    const auto = { ...held, requires_approval: false };
    expect(incidentDisplay(incident({ state: "executing", actions: [auto], approvals: [] })))
      .toEqual({ label: "Executing", tone: "info", note: null });
  });

  it("keeps Executing when no approved decision exists for the latest action", () => {
    expect(incidentDisplay(incident({ state: "executing", actions: [held], approvals: [] })).label).toBe("Executing");
  });

  it("judges the latest action by created_at, not array order", () => {
    const older = { ...held, id: "a0", created_at: "2026-11-12T09:00:00Z" };
    const newer = { ...held, id: "a2", requires_approval: false, created_at: "2026-11-12T10:00:00Z" };
    expect(
      incidentDisplay(incident({ state: "executing", actions: [newer, older], approvals: [{ ...approved, action_id: "a0" }] })).label,
    ).toBe("Executing");
  });

  it("leaves every other state as incidentStateInfo has it", () => {
    expect(incidentDisplay(incident({ state: "resolved", actions: [held], approvals: [approved] }))).toEqual({
      label: "Resolved",
      tone: "good",
      note: null,
    });
  });
});

describe("incidentStateInfo", () => {
  it.each([
    ["diagnosing", "Diagnosing", "info"],
    ["awaiting_approval", "Awaiting approval", "warn"],
    ["denied", "Denied", "neutral"],
    ["executing", "Executing", "info"],
    ["resolved", "Resolved", "good"],
    ["unresolved", "Unresolved", "bad"],
    ["no_action", "No action", "neutral"],
  ])("%s is %s with tone %s", (state, label, tone) => {
    expect(incidentStateInfo(state)).toEqual({ label, tone });
  });

  it("falls back to a humanised, neutral chip for a state it does not know", () => {
    expect(incidentStateInfo("rolling_back")).toEqual({ label: "Rolling back", tone: "neutral" });
  });

  it("lists every contract state once, in display order", () => {
    expect(INCIDENT_STATES).toEqual([
      "diagnosing",
      "awaiting_approval",
      "denied",
      "executing",
      "resolved",
      "unresolved",
      "no_action",
    ]);
  });
});

describe("formatDuration", () => {
  it.each([
    [0, "0 s"],
    [14, "14 s"],
    [14.6, "15 s"],
    [59, "59 s"],
    [60, "1 min"],
    [190, "3 min 10 s"],
    [3599, "59 min 59 s"],
    [3600, "1 h"],
    [3900, "1 h 5 min"],
    [86399, "23 h 59 min"],
    [86400, "1 d"],
    [90000, "1 d 1 h"],
  ])("%s seconds reads %s", (seconds, text) => {
    expect(formatDuration(seconds)).toBe(text);
  });

  it("shows a dash for values that are not a duration", () => {
    expect(formatDuration(-1)).toBe("—");
    expect(formatDuration(Number.NaN)).toBe("—");
  });
});

describe("formatMttr", () => {
  it("formats seconds and shows a dash for null", () => {
    expect(formatMttr(14)).toBe("14 s");
    expect(formatMttr(190)).toBe("3 min 10 s");
    expect(formatMttr(null)).toBe("—");
  });
});

describe("formatRelativeTime", () => {
  const now = Date.parse("2026-11-12T12:00:00Z");
  const ago = (seconds: number) => new Date(now - seconds * 1000).toISOString();

  it.each([
    [0, "just now"],
    [9, "just now"],
    [10, "10 s ago"],
    [59, "59 s ago"],
    [60, "1 min ago"],
    [3599, "59 min ago"],
    [3600, "1 h ago"],
    [86399, "23 h ago"],
    [86400, "1 d ago"],
    [86400 * 45, "45 d ago"],
  ])("%s seconds ago reads %s", (seconds, text) => {
    expect(formatRelativeTime(ago(seconds), now)).toBe(text);
  });

  it("reads a time slightly in the future (clock skew) as just now", () => {
    expect(formatRelativeTime(ago(-30), now)).toBe("just now");
  });

  it("reads a time further in the future as the absolute time, not as just now", () => {
    expect(formatRelativeTime(ago(-31), now)).toBe("2026-11-12 12:00:31 UTC");
    expect(formatRelativeTime(ago(-3 * 3600), now)).toBe("2026-11-12 15:00:00 UTC");
  });

  it("falls back to the date beyond 90 days and a dash for garbage", () => {
    expect(formatRelativeTime(ago(86400 * 120), now)).toBe("2026-07-15");
    expect(formatRelativeTime("not a date", now)).toBe("—");
  });
});

describe("formatAbsoluteTime", () => {
  it("is a fixed UTC string so server and browser agree", () => {
    expect(formatAbsoluteTime("2026-11-12T14:03:09Z")).toBe("2026-11-12 14:03:09 UTC");
    expect(formatAbsoluteTime("nope")).toBe("—");
  });
});

describe("humaniseEventName", () => {
  it.each([
    ["remediation_verified", "Verified"],
    ["action_disabled", "Blocked: action disabled in Settings"],
    ["remediation_suppressed", "Suppressed: automatic fix limit reached"],
    ["diagnosis_no_action", "Diagnosis recommended no action"],
    ["dispatch_failed", "Could not dispatch for diagnosis"],
    ["diagnosis_orphaned", "Diagnosis arrived after a restart"],
    ["action_not_applicable", "Refused: this fix does not fit this incident, nothing was run"],
    ["approval_granted", "Approval granted on Slack"],
    ["approval_choice_rejected", "Approve click refused: no valid pull secret was picked, nothing was run"],
    ["approval_no_choices", "No pull secret to offer, so nothing was asked or run"],
    ["failed_pod_evidence", "Read the pod's status and saved it to the audit log"],
  ])("%s reads %s", (name, text) => {
    expect(humaniseEventName(name)).toBe(text);
  });

  it("humanises an unknown snake_case name", () => {
    expect(humaniseEventName("slack_posted")).toBe("Slack posted");
    expect(humaniseEventName("x")).toBe("X");
    expect(humaniseEventName("")).toBe("Event");
  });
});

describe("humaniseOutcome", () => {
  it.each([
    ["contained", "Contained, not fixed"],
    ["not_executed", "Not executed: SAGE stopped before or while running it; check the cluster"],
    ["unverified", "Could not be confirmed: it may or may not have run"],
    ["resolved", "resolved"],
    ["Deployment rolled back and healthy", "Deployment rolled back and healthy"],
  ])("%s reads %s", (outcome, text) => {
    expect(humaniseOutcome(outcome)).toBe(text);
  });
});

describe("parseWindow", () => {
  it("accepts the three windows and defaults to 7d", () => {
    expect(parseWindow("24h")).toBe("24h");
    expect(parseWindow("30d")).toBe("30d");
    expect(parseWindow("7d")).toBe("7d");
    expect(parseWindow("1y")).toBe("7d");
    expect(parseWindow(undefined)).toBe("7d");
    expect(parseWindow(["24h", "30d"])).toBe("7d");
  });
});

describe("parseIncidentQuery", () => {
  it("keeps valid values", () => {
    expect(parseIncidentQuery({ state: "resolved", namespace: " demo ", limit: "100", cluster: "c1" })).toEqual({
      state: "resolved",
      namespace: "demo",
      limit: 100,
      cluster: "c1",
    });
  });

  it("drops unknown states, blank namespaces and repeated values", () => {
    expect(parseIncidentQuery({ state: "bogus", namespace: "  ", cluster: ["a", "b"] })).toEqual({
      state: undefined,
      namespace: undefined,
      limit: 50,
      cluster: undefined,
    });
  });

  it("clamps the limit to 50..200 and defaults to 50", () => {
    expect(parseIncidentQuery({ limit: "5" }).limit).toBe(50);
    expect(parseIncidentQuery({ limit: "9999" }).limit).toBe(200);
    expect(parseIncidentQuery({ limit: "abc" }).limit).toBe(50);
    expect(parseIncidentQuery({}).limit).toBe(50);
  });
});

describe("incidentsHref", () => {
  it("builds a query from the set values only, in a stable order", () => {
    expect(incidentsHref("/incidents", { cluster: "c1", state: "resolved", namespace: "demo", limit: 100 })).toBe(
      "/incidents?cluster=c1&state=resolved&namespace=demo&limit=100",
    );
    expect(incidentsHref("/incidents", {})).toBe("/incidents");
    expect(incidentsHref("/incidents", { namespace: "a b&c" })).toBe("/incidents?namespace=a+b%26c");
  });
});

function incident(overrides: Partial<IncidentDetail> = {}): IncidentDetail {
  return {
    id: "i1",
    namespace: "demo",
    kind: "Deployment",
    name: "web",
    failure_mode: "image_pull_backoff",
    state: "resolved",
    first_seen: "2026-11-12T10:00:00Z",
    last_seen: "2026-11-12T10:00:20Z",
    action_type: "rollback_deployment",
    requires_approval: false,
    outcome: "",
    actions: [],
    approvals: [],
    audit_events: [],
    ...overrides,
  };
}

describe("buildTimeline", () => {
  it("is empty for an incident with no records", () => {
    expect(buildTimeline(incident())).toEqual([]);
  });

  it("merges actions, approvals and audit events in ascending time order", () => {
    const entries = buildTimeline(
      incident({
        actions: [
          {
            id: "a1",
            action_type: "rollback_deployment",
            status: "executed",
            approval_reason: null,
            outcome: null,
            requires_approval: true,
            executed_at: "2026-11-12T10:00:14Z",
            verified_at: null,
            created_at: "2026-11-12T10:00:13Z",
          },
        ],
        approvals: [{ action_id: "a1", decided_by: "ada@example.com", decision: "approved", decided_at: "2026-11-12T10:00:13.500Z" }],
        audit_events: [
          { event_type: "remediation_verified", detail: null, actor: null, created_at: "2026-11-12T10:00:20Z" },
          { event_type: "slack_posted", detail: { ts: "1" }, actor: "sage", created_at: "2026-11-12T10:00:12Z" },
        ],
      }),
    );

    expect(entries.map((e) => e.text)).toEqual([
      "Slack posted",
      "Proposed fix: rollback deployment (needs approval)",
      "Approved fix: rollback deployment",
      "Ran fix: rollback deployment",
      "Verified",
    ]);
    expect(entries[2]).toMatchObject({ actor: "ada@example.com", at: "2026-11-12T10:00:13.500Z" });
    expect(entries[0].actor).toBe("sage");
    expect(entries[4].actor).toBeNull();
  });

  it("reads a denial, and an unknown decision, in words", () => {
    const entries = buildTimeline(
      incident({
        approvals: [
          { action_id: "gone", decided_by: null, decision: "denied", decided_at: "2026-11-12T10:00:05Z" },
          { action_id: "gone", decided_by: null, decision: "deferred", decided_at: "2026-11-12T10:00:06Z" },
        ],
      }),
    );
    expect(entries.map((e) => e.text)).toEqual(["Denied the fix", "Deferred the fix"]);
  });

  it("uses the action verified time when no audit event says it, and not twice when one does", () => {
    const action = {
      id: "a1",
      action_type: "restart_pod",
      status: "verified",
      approval_reason: "Manual mode",
      outcome: "ok",
      requires_approval: false,
      executed_at: null,
      verified_at: "2026-11-12T10:00:19Z",
      created_at: "2026-11-12T10:00:10Z",
    };
    const alone = buildTimeline(incident({ actions: [action] }));
    expect(alone.map((e) => e.text)).toEqual(["Proposed fix: restart pod", "Verified fix: restart pod"]);
    expect(alone[0].note).toBe("Manual mode");

    const withAudit = buildTimeline(
      incident({
        actions: [action],
        audit_events: [{ event_type: "remediation_verified", detail: null, actor: null, created_at: "2026-11-12T10:00:19Z" }],
      }),
    );
    expect(withAudit.map((e) => e.text)).toEqual(["Proposed fix: restart pod", "Verified"]);
  });

  it("keeps a verified line for each action when the audit log has fewer verified events than actions", () => {
    const base = {
      status: "verified",
      approval_reason: null,
      outcome: "ok",
      requires_approval: false,
      executed_at: null,
    };
    const timeline = buildTimeline(
      incident({
        actions: [
          { ...base, id: "a1", action_type: "restart_pod", created_at: "2026-11-12T10:00:10Z", verified_at: "2026-11-12T10:00:19Z" },
          { ...base, id: "a2", action_type: "rollback_deployment", created_at: "2026-11-12T10:05:00Z", verified_at: "2026-11-12T10:05:30Z" },
        ],
        audit_events: [{ event_type: "remediation_verified", detail: null, actor: null, created_at: "2026-11-12T10:00:20Z" }],
      }),
    );
    expect(timeline.map((e) => e.text)).toEqual([
      "Proposed fix: restart pod",
      "Verified",
      "Proposed fix: rollback deployment",
      "Verified fix: rollback deployment",
    ]);
  });

  it("does not let an audit event from another moment hide an action's own verified line", () => {
    const timeline = buildTimeline(
      incident({
        actions: [
          {
            id: "a1",
            action_type: "restart_pod",
            status: "verified",
            approval_reason: null,
            outcome: "ok",
            requires_approval: false,
            executed_at: null,
            created_at: "2026-11-12T10:00:10Z",
            verified_at: "2026-11-12T10:30:00Z",
          },
        ],
        audit_events: [{ event_type: "remediation_verified", detail: null, actor: null, created_at: "2026-11-12T10:00:20Z" }],
      }),
    );
    expect(timeline.map((e) => e.text)).toEqual(["Proposed fix: restart pod", "Verified", "Verified fix: restart pod"]);
  });

  it("skips approvals without a decision time and keeps order stable on ties", () => {
    const entries = buildTimeline(
      incident({
        approvals: [{ action_id: "a1", decided_by: null, decision: "approved", decided_at: null }],
        audit_events: [
          { event_type: "dispatch_failed", detail: null, actor: null, created_at: "2026-11-12T10:00:00Z" },
          { event_type: "diagnosis_orphaned", detail: null, actor: null, created_at: "2026-11-12T10:00:00Z" },
        ],
      }),
    );
    expect(entries.map((e) => e.text)).toEqual(["Could not dispatch for diagnosis", "Diagnosis arrived after a restart"]);
  });
});

describe("failureModeWords and formatClockTime", () => {
  it("words a failure mode and dashes an empty one", () => {
    expect(failureModeWords("image_pull_backoff")).toBe("Image pull backoff");
    expect(failureModeWords("")).toBe("—");
    expect(failureModeWords("oom_killed")).toBe("OOM killed");
    expect(failureModeWords("pod_oom")).toBe("Pod OOM");
  });

  it("shows the UTC clock time", () => {
    expect(formatClockTime("2026-11-12T10:00:13.900Z")).toBe("10:00:13");
    expect(formatClockTime("nope")).toBe("—");
  });
});
