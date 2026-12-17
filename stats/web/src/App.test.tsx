// @vitest-environment jsdom
// App.test.tsx covers the hash router's own contract: which view or run
// route a hash resolves to, and (task 2) the period the URL's query
// carries or falls back to. `fetchStatsView` and `getRun` are
// mocked at the module boundary -- the same pattern views.test.tsx and
// RunDetail.test.tsx already use -- so these tests assert this file's own
// routing logic, never the network layer.
import { render, screen, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import type { CostPerChangeRow, StatsResponse } from "./api";

const { fetchStatsViewMock, getRunMock } = vi.hoisted(() => ({
  fetchStatsViewMock: vi.fn(),
  getRunMock: vi.fn(),
}));

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return { ...actual, fetchStatsView: fetchStatsViewMock, getRun: getRunMock };
});

function aggregateEnvelope(rows: CostPerChangeRow[] = []): StatsResponse<CostPerChangeRow[]> {
  return {
    view: "cost-per-change",
    from: "2020-01-01T00:00:00Z",
    to: "2026-01-01T00:00:00Z",
    boundaryConvention: "a stage run is attributed to the period containing its start instant",
    recorded: true,
    unmeasured: false,
    rows,
  };
}

beforeEach(() => {
  fetchStatsViewMock.mockReset();
  fetchStatsViewMock.mockImplementation((view) => Promise.resolve({ ...aggregateEnvelope(), view }));
  getRunMock.mockReset();
  getRunMock.mockRejectedValue(new Error("no run"));
});

describe("route resolution ignores the query string (task 1)", () => {
  it("a static view route with a query resolves to that view", async () => {
    window.location.hash = "#/spend?from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z";
    render(<App />);
    expect(await screen.findByRole("heading", { name: "Spend over time" })).toBeInTheDocument();
    window.location.hash = "";
  });

  it("a run route with a query resolves to that run, and the change name does not carry the query", async () => {
    window.location.hash =
      "#/run/kan-16-stats-app/kan-16-stats-app?from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z";
    render(<App />);
    await screen.findByRole("heading", { name: "kan-16-stats-app" });
    expect(getRunMock).toHaveBeenCalledWith("kan-16-stats-app", "kan-16-stats-app", expect.anything());
    window.location.hash = "";
  });

  it("a static view route with no query resolves exactly as today", async () => {
    window.location.hash = "#/spend";
    render(<App />);
    expect(await screen.findByRole("heading", { name: "Spend over time" })).toBeInTheDocument();
    window.location.hash = "";
  });

  it("a run route with no query resolves exactly as today", async () => {
    window.location.hash = "#/run/kan-16-stats-app/kan-16-stats-app";
    render(<App />);
    await screen.findByRole("heading", { name: "kan-16-stats-app" });
    expect(getRunMock).toHaveBeenCalledWith("kan-16-stats-app", "kan-16-stats-app", expect.anything());
    window.location.hash = "";
  });
});

describe("the live state board carries its own filters", () => {
  it("renders no dashboard bar on #/state-board", async () => {
    window.location.hash = "#/state-board";
    render(<App />);
    expect(await screen.findByRole("heading", { name: "Live state board" })).toBeInTheDocument();
    expect(screen.queryByRole("toolbar", { name: "Dashboard controls" })).toBeNull();
    expect(screen.queryByLabelText("Period start")).toBeNull();
    window.location.hash = "";
  });
});

it("the nav lists the views in order", () => {
  window.location.hash = "";
  render(<App />);
  const nav = within(screen.getByRole("navigation", { name: "Statistics views" }));
  expect(nav.getAllByRole("link").map((a) => a.textContent)).toEqual([
    "Live state board",
    "Spend over time",
    "Spend by stage",
    "Reviewers",
    "Flow guards",
    "Self-review",
    "Agent roles",
  ]);
});

it.each([
  "weekly-costs",
  "daily-costs",
  "trend",
  "stage-leaderboard",
  "role-costs",
  "review-dynamics",
  "run-costs/p/c",
])("an old #/%s hash falls back to the default view, with no redirect", async (old) => {
  window.location.hash = `#/${old}`;
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Live state board" })).toBeInTheDocument();
  expect(window.location.hash).toBe(`#/${old}`);
  expect(getRunMock).not.toHaveBeenCalled();
  window.location.hash = "";
});

it("#/spend?grain=day renders Spend over time", async () => {
  window.location.hash = "#/spend?grain=day";
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Spend over time" })).toBeInTheDocument();
  expect(screen.getByRole("group", { name: "Range" })).toBeInTheDocument();
  window.location.hash = "";
});

it("#/spend-stages renders Spend by stage, not Spend over time", async () => {
  window.location.hash = "#/spend-stages";
  render(<App />);
  expect(await screen.findByRole("heading", { name: "Spend by stage" })).toBeInTheDocument();
  expect(screen.queryByRole("heading", { name: "Spend over time" })).toBeNull();
  window.location.hash = "";
});

it("#/run/<project>/<change> opens run detail", async () => {
  window.location.hash = "#/run/p/c";
  render(<App />);
  expect(await screen.findByRole("region", { name: "Run detail: p/c" })).toBeInTheDocument();
  window.location.hash = "";
});
