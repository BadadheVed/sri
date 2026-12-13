import "@testing-library/jest-dom";
import { render, screen, within } from "@testing-library/react";
import { IncidentList } from "@/components/incidents/IncidentList";
import { IncidentFilters } from "@/components/incidents/IncidentFilters";
import { IncidentTable } from "@/components/incidents/IncidentTable";
import { LoadError } from "@/components/incidents/LoadError";
import { NoDataNotice } from "@/components/incidents/NoDataNotice";
import { StateChip } from "@/components/incidents/StateChip";
import { WindowSelect } from "@/components/incidents/WindowSelect";
import type { IncidentSummary } from "@/lib/types";

const NOW = Date.parse("2026-11-12T12:00:00Z");

function incident(overrides: Partial<IncidentSummary> = {}): IncidentSummary {
  return {
    id: "inc-1",
    namespace: "demo",
    kind: "Deployment",
    name: "web",
    failure_mode: "image_pull_backoff",
    state: "resolved",
    first_seen: "2026-11-12T11:58:00Z",
    last_seen: "2026-11-12T11:59:00Z",
    action_type: "rollback_deployment",
    requires_approval: false,
    outcome: "",
    ...overrides,
  };
}

describe("StateChip", () => {
  it.each([
    ["resolved", "Resolved", "good"],
    ["unresolved", "Unresolved", "bad"],
    ["awaiting_approval", "Awaiting approval", "warn"],
    ["denied", "Denied", "neutral"],
    ["no_action", "No action", "neutral"],
    ["diagnosing", "Diagnosing", "info"],
    ["executing", "Executing", "info"],
  ])("%s shows the words %s with tone %s", (state, words, tone) => {
    render(<StateChip state={state} />);
    expect(screen.getByText(words)).toHaveAttribute("data-tone", tone);
  });

  it("shows an unknown state as words, neutral", () => {
    render(<StateChip state="rolling_back" />);
    expect(screen.getByText("Rolling back")).toHaveAttribute("data-tone", "neutral");
  });
});

describe("IncidentTable", () => {
  it("lists the target as a link to the detail page, keeping the filters", () => {
    render(
      <IncidentTable
        incidents={[incident()]}
        now={NOW}
        query={{ cluster: "c1", state: "resolved", namespace: "demo", limit: 100 }}
      />,
    );
    const link = screen.getByRole("link", { name: "demo/Deployment/web" });
    expect(link).toHaveAttribute("href", "/incidents/inc-1?cluster=c1&state=resolved&namespace=demo&limit=100");
  });

  it("names the five columns", () => {
    render(<IncidentTable incidents={[incident()]} now={NOW} query={{}} />);
    const headers = screen.getAllByRole("columnheader").map((h) => h.textContent);
    expect(headers).toEqual(["Target", "Failure", "State", "Action", "Seen"]);
  });

  it("shows the failure mode in words, the state chip, the action and the relative time", () => {
    render(<IncidentTable incidents={[incident()]} now={NOW} query={{}} />);
    const row = screen.getAllByRole("row")[1];
    expect(within(row).getByText("Image pull backoff")).toBeInTheDocument();
    expect(within(row).getByText("Resolved")).toBeInTheDocument();
    expect(within(row).getByText("rollback_deployment")).toBeInTheDocument();
    const time = within(row).getByText("1 min ago");
    expect(time.tagName).toBe("TIME");
    expect(time).toHaveAttribute("datetime", "2026-11-12T11:59:00Z");
    expect(time).toHaveAttribute("title", "2026-11-12 11:59:00 UTC");
    expect(within(row).queryByText("Needs approval")).not.toBeInTheDocument();
  });

  it("shows dashes for no failure mode and no action", () => {
    render(
      <IncidentTable
        incidents={[incident({ failure_mode: "", action_type: "", requires_approval: null, state: "diagnosing" })]}
        now={NOW}
        query={{}}
      />,
    );
    const row = screen.getAllByRole("row")[1];
    expect(within(row).getAllByText("—")).toHaveLength(2);
  });

  it("says when an action needs approval", () => {
    render(<IncidentTable incidents={[incident({ requires_approval: true, state: "awaiting_approval" })]} now={NOW} query={{}} />);
    expect(screen.getByText("Needs approval")).toBeInTheDocument();
  });

  it("scrolls horizontally in a labelled, focusable region", () => {
    render(<IncidentTable incidents={[incident()]} now={NOW} query={{}} />);
    expect(screen.getByRole("region", { name: "Incidents" })).toHaveAttribute("tabindex", "0");
  });

  it("encodes the id in the link", () => {
    render(<IncidentTable incidents={[incident({ id: "a/b c" })]} now={NOW} query={{}} />);
    expect(screen.getByRole("link")).toHaveAttribute("href", "/incidents/a%2Fb%20c");
  });
});

describe("IncidentFilters", () => {
  function submittedQuery(): string {
    const form = screen.getByRole("search") as HTMLFormElement;
    return new URLSearchParams(new FormData(form) as unknown as Record<string, string>).toString();
  }

  it("is a GET form to /incidents, so it works without JavaScript", () => {
    render(<IncidentFilters cluster="c1" />);
    const form = screen.getByRole("search");
    expect(form).toHaveAttribute("method", "get");
    expect(form).toHaveAttribute("action", "/incidents");
  });

  it("offers All plus every state", () => {
    render(<IncidentFilters />);
    const options = within(screen.getByLabelText("State")).getAllByRole("option").map((o) => o.textContent);
    expect(options).toEqual([
      "All states",
      "Diagnosing",
      "Awaiting approval",
      "Denied",
      "Executing",
      "Resolved",
      "Unresolved",
      "No action",
    ]);
  });

  it("submits state, namespace and the cluster it was given", () => {
    render(<IncidentFilters cluster="c1" state="resolved" namespace="demo" />);
    expect(submittedQuery()).toBe("cluster=c1&state=resolved&namespace=demo");
  });

  it("omits the cluster when there is none and sends empty filters as empty", () => {
    render(<IncidentFilters />);
    expect(submittedQuery()).toBe("state=&namespace=");
  });

  it("offers a clear link only while a filter is on, and keeps the cluster", () => {
    const { rerender } = render(<IncidentFilters cluster="c1" />);
    expect(screen.queryByRole("link", { name: "Clear filters" })).not.toBeInTheDocument();
    rerender(<IncidentFilters cluster="c1" state="denied" />);
    expect(screen.getByRole("link", { name: "Clear filters" })).toHaveAttribute("href", "/incidents?cluster=c1");
  });

  it("applies with a submit button", () => {
    render(<IncidentFilters />);
    expect(screen.getByRole("button", { name: "Apply filters" })).toHaveAttribute("type", "submit");
  });
});

describe("WindowSelect", () => {
  it("links to each window, keeping the cluster, and marks the current one", () => {
    render(<WindowSelect value="7d" cluster="c1" />);
    const nav = screen.getByRole("navigation", { name: "Time window" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((l) => l.textContent)).toEqual(["24 hours", "7 days", "30 days"]);
    expect(links.map((l) => l.getAttribute("href"))).toEqual([
      "/overview?cluster=c1&window=24h",
      "/overview?cluster=c1&window=7d",
      "/overview?cluster=c1&window=30d",
    ]);
    expect(links.map((l) => l.getAttribute("aria-current"))).toEqual([null, "true", null]);
  });

  it("drops the cluster parameter when there is none", () => {
    render(<WindowSelect value="24h" />);
    expect(screen.getByRole("link", { name: "30 days" })).toHaveAttribute("href", "/overview?window=30d");
  });
});

describe("NoDataNotice", () => {
  it("says remote clusters have no data yet and links to the cluster page", () => {
    render(<NoDataNotice cluster={{ id: "c2", name: "staging-eu" }} />);
    expect(
      screen.getByText(/SAGE has no incident data for this cluster yet\. Remote clusters need the cluster agent, which is not built yet\./),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open staging-eu" })).toHaveAttribute("href", "/clusters/c2");
  });
});

describe("NoDataNotice for the in-cluster cluster", () => {
  it("does not say the cluster agent is missing", () => {
    render(<NoDataNotice cluster={{ id: "home", name: "sage-kind", mode: "in_cluster" }} />);
    expect(screen.getByText("SAGE has no data for this cluster yet.")).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/cluster agent/);
  });
});

describe("LoadError", () => {
  it("says the backend is unreachable for gateway errors, with a reload link", () => {
    render(<LoadError status={502} reloadHref="/overview?window=7d" />);
    expect(screen.getByRole("alert")).toHaveTextContent("SAGE could not reach its backend.");
    expect(screen.getByRole("link", { name: "Reload this page" })).toHaveAttribute("href", "/overview?window=7d");
  });

  it("asks for the backend log for other failures", () => {
    render(<LoadError status={500} reloadHref="/incidents" />);
    expect(screen.getByRole("alert")).toHaveTextContent("check the backend log");
  });
});

describe("IncidentList", () => {
  const many = (n: number) => Array.from({ length: n }, (_, i) => incident({ id: `inc-${i}`, name: `web-${i}` }));

  it("explains an empty list differently from an empty filtered list", () => {
    const { rerender } = render(<IncidentList incidents={[]} now={NOW} query={{ limit: 50 }} />);
    expect(screen.getByText("No incidents yet. When a pod fails, it appears here within seconds.")).toBeInTheDocument();

    rerender(<IncidentList incidents={[]} now={NOW} query={{ cluster: "c1", state: "denied", limit: 50 }} />);
    expect(screen.getByText(/No incidents match these filters\./)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Clear filters" })).toHaveAttribute("href", "/incidents?cluster=c1");
  });

  it("says how many it shows and offers no more when the list is not full", () => {
    render(<IncidentList incidents={many(3)} now={NOW} query={{ limit: 50 }} />);
    expect(screen.getByText("Showing 3 most recent")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Show more" })).not.toBeInTheDocument();
  });

  it("raises the limit by 50 when the list is full, keeping filters", () => {
    render(<IncidentList incidents={many(50)} now={NOW} query={{ cluster: "c1", state: "resolved", limit: 50 }} />);
    expect(screen.getByRole("link", { name: "Show more" })).toHaveAttribute(
      "href",
      "/incidents?cluster=c1&state=resolved&limit=100",
    );
  });

  it("stops offering more at 200 and says so", () => {
    render(<IncidentList incidents={many(200)} now={NOW} query={{ limit: 200 }} />);
    expect(screen.queryByRole("link", { name: "Show more" })).not.toBeInTheDocument();
    expect(screen.getByText(/most the list shows/)).toBeInTheDocument();
  });

  it("carries a raised limit into the detail links so Back restores the list", () => {
    render(<IncidentList incidents={many(100)} now={NOW} query={{ limit: 100 }} />);
    expect(screen.getByRole("link", { name: "demo/Deployment/web-0" })).toHaveAttribute("href", "/incidents/inc-0?limit=100");
  });
});
