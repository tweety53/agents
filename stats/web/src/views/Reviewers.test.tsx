// @vitest-environment jsdom
// Reviewers' Dynamics section: the two review-dynamics heatmaps on the view's
// own chips, their slot rows from GET /api/v1/slots.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { HeatCell, StatsViewParams, StatsViewSlug } from "../api";
import { DAY_MS } from "../format";
import { Reviewers } from "./Reviewers";

const { fetchStatsViewMock, fetchSlotsMock } = vi.hoisted(() => ({
  fetchStatsViewMock: vi.fn(),
  fetchSlotsMock: vi.fn(),
}));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return { ...actual, fetchStatsView: fetchStatsViewMock, fetchSlots: fetchSlotsMock };
});

const cell = (slot: string, over: Partial<HeatCell> = {}): HeatCell => ({
  slot,
  model: "opus",
  effort: "high",
  dispatches: 2,
  critical: 1,
  important: 0,
  minor: 0,
  ...over,
});

const envelope = (view: StatsViewSlug, rows: unknown) => ({ view, from: "", to: "", recorded: true, unmeasured: false, rows });

const dynamicsCalls = () =>
  fetchStatsViewMock.mock.calls.filter((c) => c[0] === "review-dynamics").map((c) => c[1] as StatsViewParams);

beforeEach(() => {
  fetchSlotsMock.mockReset().mockResolvedValue({ slots: ["primary", "security"] });
  fetchStatsViewMock.mockReset().mockImplementation((view: StatsViewSlug) =>
    Promise.resolve(
      view === "review-dynamics"
        ? envelope(view, { heat: [cell("primary", { dispatches: 4 }), cell("security"), cell("invented")], previousHeat: [cell("security", { critical: 2 })] })
        : { ...envelope(view, []), projects: [{ projectKey: "agents", dispatches: 3 }] },
    ),
  );
});

describe("Reviewers Dynamics", () => {
  it("draws the initial and rerun heatmaps with the served slots as rows", async () => {
    render(<Reviewers />);
    for (const name of ["initial reviews only", "re-runs only"]) {
      const heatmap = await screen.findByRole("group", { name });
      const rows = within(heatmap).getAllByRole("rowheader").map((h) => h.textContent);
      expect(rows).toEqual(["primary", "security"]);
      // security halved its weighted score per dispatch against the previous window.
      expect(within(heatmap).getByRole("row", { name: /^security/ })).toHaveTextContent("▼ 50%");
    }
    expect(fetchSlotsMock).toHaveBeenCalledTimes(1);
    expect(dynamicsCalls().map((p) => p.kind)).toEqual(["initial", "rerun"]);
  });

  it("follows the Period and Project chips", async () => {
    const user = userEvent.setup();
    render(<Reviewers />);
    const dynamics = screen.getByRole("region", { name: "Dynamics" });
    await within(dynamics).findAllByRole("table");
    const last = () => dynamicsCalls().slice(-2);
    const days = (p: StatsViewParams) => Math.round((p.to.getTime() - p.from.getTime()) / DAY_MS);
    expect(last().map(days)).toEqual([7, 7]);
    expect(last().map((p) => p.project)).toEqual([undefined, undefined]);

    await user.click(screen.getByRole("button", { name: "30d" }));
    await user.click(await screen.findByRole("button", { name: /^agents/ }));
    await waitFor(() => expect(last().map((p) => p.project)).toEqual(["agents", "agents"]));
    expect(last().map(days)).toEqual([30, 30]);
    expect(last().map((p) => p.kind)).toEqual(["initial", "rerun"]);
  });

  it("shows loading while the slots are pending", () => {
    fetchSlotsMock.mockReturnValue(new Promise(() => {}));
    render(<Reviewers />);
    const dynamics = screen.getByRole("region", { name: "Dynamics" });
    expect(within(dynamics).getByRole("status")).toHaveTextContent("Loading…");
    expect(within(dynamics).queryByRole("table")).not.toBeInTheDocument();
  });

  it("shows the failure when the slots cannot be fetched", async () => {
    fetchSlotsMock.mockRejectedValue(new Error("boom"));
    render(<Reviewers />);
    const dynamics = screen.getByRole("region", { name: "Dynamics" });
    expect(await within(dynamics).findByRole("alert")).toHaveTextContent("Failed to load: boom");
    expect(within(dynamics).queryByRole("table")).not.toBeInTheDocument();
  });
});
