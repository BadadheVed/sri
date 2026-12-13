import "@testing-library/jest-dom";
import { render, screen, within } from "@testing-library/react";
import { IncidentFacts, IncidentHeader } from "@/components/incidents/IncidentFacts";
import { IncidentTimeline } from "@/components/incidents/IncidentTimeline";
import type { IncidentDetail } from "@/lib/types";

function incident(overrides: Partial<IncidentDetail> = {}): IncidentDetail {
  return {
    id: "inc-1",
    namespace: "demo",
    kind: "Deployment",
    name: "web",
    failure_mode: "image_pull_backoff",
    state: "resolved",
    first_seen: "2026-11-12T10:00:00Z",
    last_seen: "2026-11-12T10:03:10Z",
    action_type: "rollback_deployment",
    requires_approval: false,
    outcome: "Deployment rolled back and healthy",
    actions: [],
    approvals: [],
    audit_events: [],
    ...overrides,
  };
}

function fact(term: string): HTMLElement {
  return screen.getByText(term).closest("div") as HTMLElement;
}

describe("IncidentFacts", () => {
  it("shows first seen, last seen, first to last seen, action and outcome", () => {
    render(<IncidentFacts incident={incident()} />);
    expect(fact("First seen")).toHaveTextContent("2026-11-12 10:00:00 UTC");
    expect(fact("Last seen")).toHaveTextContent("2026-11-12 10:03:10 UTC");
    expect(fact("First to last seen")).toHaveTextContent("3 min 10 s");
    expect(fact("Action")).toHaveTextContent("rollback_deployment");
    expect(fact("Action")).toHaveTextContent("Runs without approval");
    expect(fact("Outcome")).toHaveTextContent("Deployment rolled back and healthy");
  });

  it("says when the action needs approval", () => {
    render(<IncidentFacts incident={incident({ requires_approval: true })} />);
    expect(fact("Action")).toHaveTextContent("Needs approval");
  });

  it.each([
    ["contained", "Contained, not fixed"],
    ["not_executed", "Not executed: SAGE stopped before or while running it; check the cluster"],
    ["unverified", "Could not be confirmed: it may or may not have run"],
  ])("reads the outcome %s as %s", (outcome, text) => {
    render(<IncidentFacts incident={incident({ outcome })} />);
    expect(fact("Outcome")).toHaveTextContent(text);
  });

  it("shows dashes when there is no action or outcome, and does not guess approval", () => {
    render(<IncidentFacts incident={incident({ action_type: "", requires_approval: null, outcome: "" })} />);
    expect(fact("Action")).toHaveTextContent("—");
    expect(fact("Action")).not.toHaveTextContent("approval");
    expect(fact("Outcome")).toHaveTextContent("—");
  });

  it("states what SAGE does not store yet", () => {
    render(<IncidentFacts incident={incident()} />);
    expect(screen.getByText("SAGE does not store the diagnosis confidence or the exact fix parameters yet.")).toBeInTheDocument();
  });
});

describe("IncidentTimeline", () => {
  it("is an ordered list of timed sentences, oldest first, with the actor when known", () => {
    render(
      <IncidentTimeline
        incident={incident({
          actions: [
            {
              id: "a1",
              action_type: "rollback_deployment",
              status: "executed",
              approval_reason: "Manual mode",
              outcome: null,
              requires_approval: true,
              executed_at: "2026-11-12T10:00:14Z",
              verified_at: null,
              created_at: "2026-11-12T10:00:13Z",
            },
          ],
          approvals: [{ action_id: "a1", decided_by: "ada@example.com", decision: "approved", decided_at: "2026-11-12T10:00:13.500Z" }],
          audit_events: [{ event_type: "remediation_verified", detail: null, actor: null, created_at: "2026-11-12T10:00:20Z" }],
        })}
      />,
    );

    const list = screen.getByRole("list");
    expect(list.tagName).toBe("OL");
    const items = within(list).getAllByRole("listitem");
    expect(items.map((li) => li.querySelector("time")?.getAttribute("datetime"))).toEqual([
      "2026-11-12T10:00:13Z",
      "2026-11-12T10:00:13.500Z",
      "2026-11-12T10:00:14Z",
      "2026-11-12T10:00:20Z",
    ]);
    expect(items[0]).toHaveTextContent("Proposed fix: rollback deployment (needs approval)");
    expect(items[0]).toHaveTextContent("Manual mode");
    expect(items[1]).toHaveTextContent("Approved fix: rollback deployment");
    expect(items[1]).toHaveTextContent("ada@example.com");
    expect(items[2]).toHaveTextContent("Ran fix: rollback deployment");
    expect(items[3]).toHaveTextContent("Verified");
    expect(items[0].querySelector("time")).toHaveTextContent("10:00:13");
    expect(items[0].querySelector("time")).toHaveAttribute("title", "2026-11-12 10:00:13 UTC");
  });

  it("shows an unknown audit event humanised, never raw JSON", () => {
    render(
      <IncidentTimeline
        incident={incident({
          audit_events: [{ event_type: "slack_posted", detail: { channel: "C123", ts: "1" }, actor: null, created_at: "2026-11-12T10:00:01Z" }],
        })}
      />,
    );
    expect(screen.getByText("Slack posted")).toBeInTheDocument();
    expect(screen.queryByText(/C123/)).not.toBeInTheDocument();
    expect(screen.queryByText(/\{/)).not.toBeInTheDocument();
  });

  it("says so when nothing has been recorded", () => {
    render(<IncidentTimeline incident={incident()} />);
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
    expect(screen.getByText("Nothing has been recorded for this incident yet.")).toBeInTheDocument();
  });
});

describe("IncidentHeader", () => {
  it("titles the page with the target, the name in mono, the state in words and the failure mode", () => {
    render(<IncidentHeader incident={incident()} backHref="/incidents?state=resolved" />);
    const title = screen.getByRole("heading", { level: 1 });
    expect(title).toHaveTextContent("demo/Deployment/web");
    expect(screen.getByText("web")).toHaveClass("font-mono");
    expect(screen.getByText("Resolved")).toBeInTheDocument();
    expect(screen.getByText("Image pull backoff")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to incidents" })).toHaveAttribute("href", "/incidents?state=resolved");
  });

  it("shows a dash when there is no failure mode", () => {
    render(<IncidentHeader incident={incident({ failure_mode: "" })} backHref="/incidents" />);
    expect(screen.getByText("—")).toBeInTheDocument();
  });

  it("says approved, running, with the note, while an approved fix has not finished", () => {
    const approvedNotRun = incident({
      state: "executing",
      actions: [
        {
          id: "a1",
          action_type: "rollback_deployment",
          status: "pending",
          approval_reason: "Manual mode",
          outcome: null,
          requires_approval: true,
          executed_at: null,
          verified_at: null,
          created_at: "2026-11-12T10:00:13Z",
        },
      ],
      approvals: [{ action_id: "a1", decision: "approved", decided_by: "ada@example.com", decided_at: "2026-11-12T10:00:20Z" }],
    });
    render(<IncidentHeader incident={approvedNotRun} backHref="/incidents" />);
    expect(screen.getByText("Approved, running")).toHaveAttribute("data-tone", "info");
    expect(screen.queryByText("Executing")).not.toBeInTheDocument();
    expect(screen.getByText("Approved on Slack; SAGE is running the fix. If this stays here for more than a few minutes, the backend may have restarted before running it; check the audit log and trigger it again.")).toBeInTheDocument();
  });
});
