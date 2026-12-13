import "@testing-library/jest-dom";
import { render, screen, within } from "@testing-library/react";
import { OverviewFigures, OverviewStates } from "@/components/incidents/OverviewPanels";
import type { Overview } from "@/lib/types";

function overview(overrides: Partial<Overview> = {}): Overview {
  return {
    counts_by_state: {
      diagnosing: 0,
      awaiting_approval: 2,
      denied: 0,
      executing: 1,
      resolved: 12,
      unresolved: 1,
      no_action: 3,
    },
    open: 3,
    mttr_seconds_median: 190,
    window: "7d",
    ...overrides,
  };
}

function figure(term: string): HTMLElement {
  return screen.getByText(term).closest("div") as HTMLElement;
}

describe("OverviewFigures", () => {
  it("shows open incidents, resolved in the window and the median time as a definition list", () => {
    render(<OverviewFigures overview={overview()} />);
    expect(figure("Open incidents")).toHaveTextContent("3");
    expect(figure("Resolved in the window")).toHaveTextContent("12");
    expect(figure("Median time to resolve")).toHaveTextContent("3 min 10 s");
    expect(screen.getAllByRole("term")).toHaveLength(3);
  });

  it("shows seconds under a minute", () => {
    render(<OverviewFigures overview={overview({ mttr_seconds_median: 14 })} />);
    expect(figure("Median time to resolve")).toHaveTextContent("14 s");
  });

  it("shows a dash and a hint when nothing resolved in the window", () => {
    render(<OverviewFigures overview={overview({ mttr_seconds_median: null })} />);
    const median = figure("Median time to resolve");
    expect(median).toHaveTextContent("—");
    expect(median).toHaveTextContent("No resolved incidents in this window.");
  });

  it("shows zeros as zeros, and no hint when there is a median", () => {
    render(
      <OverviewFigures
        overview={overview({ open: 0, counts_by_state: { ...overview().counts_by_state, resolved: 0 }, mttr_seconds_median: 0 })}
      />,
    );
    expect(figure("Open incidents")).toHaveTextContent("0");
    expect(figure("Resolved in the window")).toHaveTextContent("0");
    expect(figure("Median time to resolve")).toHaveTextContent("0 s");
    expect(screen.queryByText("No resolved incidents in this window.")).not.toBeInTheDocument();
  });
});

describe("OverviewStates", () => {
  it("lists every state with its count, zeros included, each linking to the filtered list", () => {
    render(<OverviewStates counts={overview().counts_by_state} cluster="c1" />);
    const items = screen.getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual([
      "Diagnosing0",
      "Awaiting approval2",
      "Denied0",
      "Executing1",
      "Resolved12",
      "Unresolved1",
      "No action3",
    ]);
    expect(within(items[1]).getByRole("link", { name: /Awaiting approval/ })).toHaveAttribute(
      "href",
      "/incidents?cluster=c1&state=awaiting_approval",
    );
    expect(within(items[6]).getByRole("link")).toHaveAttribute("href", "/incidents?cluster=c1&state=no_action");
  });

  it("omits the cluster parameter when there is no cluster", () => {
    render(<OverviewStates counts={overview().counts_by_state} />);
    expect(screen.getAllByRole("link")[0]).toHaveAttribute("href", "/incidents?state=diagnosing");
  });

  it("treats a missing count as zero", () => {
    const counts = { ...overview().counts_by_state } as Partial<Overview["counts_by_state"]>;
    delete counts.denied;
    render(<OverviewStates counts={counts as Overview["counts_by_state"]} />);
    expect(screen.getByText("Denied").closest("li")).toHaveTextContent("Denied0");
  });
});
