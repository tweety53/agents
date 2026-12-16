// @vitest-environment jsdom
// QueryState's loading, error, not-recorded and unmeasured branches, as
// separate cases so not-recorded and unmeasured cannot collapse into each
// other, and a ready, measured result renders neither banner.
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { QueryState } from "./QueryState";
import type { StatsResponse } from "../api";
import type { StatsViewState } from "../hooks/useStatsView";

function readyState(recorded: boolean, unmeasured: boolean): StatsViewState<unknown[]> {
  return {
    status: "ready",
    data: {
      view: "state-board",
      from: "2026-01-01T00:00:00Z",
      to: "2026-02-01T00:00:00Z",
      boundaryConvention: "a stage run is attributed to the period containing its start instant",
      recorded,
      unmeasured,
      rows: [],
    } satisfies StatsResponse<unknown[]>,
  };
}

describe("QueryState", () => {
  it("renders 'Loading…' under its title while the fetch is in flight", () => {
    render(<QueryState title="Runs" state={{ status: "loading" }} />);
    expect(screen.getByRole("heading", { name: "Runs" })).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Loading…");
  });

  it("renders the error message on a failed fetch", () => {
    render(<QueryState title="Runs" state={{ status: "error", message: "network down" }} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Failed to load: network down");
  });

  it("renders the not-recorded banner when the response says recorded: false", () => {
    render(<QueryState title="Runs" state={readyState(false, false)} />);
    expect(screen.getByTestId("not-recorded")).toHaveTextContent("No data was recorded for this period.");
    expect(screen.queryByTestId("unmeasured")).not.toBeInTheDocument();
  });

  it("renders the unmeasured banner when the response says recorded: true, unmeasured: true", () => {
    render(<QueryState title="Runs" state={readyState(true, true)} />);
    expect(screen.getByTestId("unmeasured")).toHaveTextContent("Runs were recorded for this period, but none carried measurements.");
    expect(screen.queryByTestId("not-recorded")).not.toBeInTheDocument();
  });

  it("renders neither banner once the data is recorded and measured", () => {
    render(<QueryState title="Runs" state={readyState(true, false)} />);
    expect(screen.queryByTestId("not-recorded")).not.toBeInTheDocument();
    expect(screen.queryByTestId("unmeasured")).not.toBeInTheDocument();
  });
});
