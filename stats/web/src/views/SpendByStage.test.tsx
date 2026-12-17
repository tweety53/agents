// @vitest-environment jsdom
// Spend by stage: the stage leaderboard table over GET
// /api/v1/stats/stage-leaderboard, the roles table over
// /api/v1/stats/role-costs below it, and the Period and Project chips both share.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import type { RoleCostsResult, StageLeaderboardRow, StatsViewParams } from "../api";
import { SpendByStage } from "./SpendByStage";

const { fetchStatsViewMock } = vi.hoisted(() => ({ fetchStatsViewMock: vi.fn() }));
vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  fetchStatsView: fetchStatsViewMock,
}));

const DATA: RoleCostsResult = {
  roles: [
    { role: "implementer", group: "Implementation", dispatches: 4, priced: 3, failed: 1, costUSD: 6, agentSeconds: 7200, medianSeconds: 600,
      pairs: [{ pair: "opus · low", costUSD: 4.5, dispatches: 2 }, { pair: "sonnet · low", costUSD: 1.5, dispatches: 1 }, { pair: "opus · default", costUSD: 0, dispatches: 1 }] },
    { role: "fixer", group: "Implementation", dispatches: 1, priced: 1, failed: 0, costUSD: 1, agentSeconds: 60, medianSeconds: 60,
      pairs: [{ pair: "opus · low", costUSD: 1, dispatches: 1 }] },
    { role: "panel-reviewer", group: "Review", dispatches: 2, priced: 2, failed: 0, costUSD: 3, agentSeconds: 600, medianSeconds: 300,
      pairs: [{ pair: "opus · medium", costUSD: 3, dispatches: 2 }] },
  ],
  weeks: [{ week: "2026-11-18", roles: { implementer: 6, fixer: 1, "panel-reviewer": 3 } }],
};

const stage = (command: string, name: string, totalCostUsd: number): StageLeaderboardRow => ({
  command,
  stage: name,
  totalCostUsd,
  runCount: 2,
  medianCostUsd: totalCostUsd / 2,
  p90CostUsd: totalCostUsd,
  mainSharePct: 50,
  meanCostUsd: totalCostUsd / 2,
  mainCostUsd: totalCostUsd / 2,
});

// Eleven costed stages, costliest first: one more than the top ten holds.
const STAGES = [
  stage("/flow", "flow.implement", 30),
  stage("/flow-fast", "flow.plan", 20),
  ...Array.from({ length: 9 }, (_, i) => stage("/flow", `flow.extra-${i}`, 9 - i)),
];

let roles: RoleCostsResult = DATA;

const serve = (view: string, p: StatsViewParams) =>
  view === "role-costs"
    ? Promise.resolve(roles)
    : Promise.resolve({ view, recorded: true, unmeasured: false, rows: STAGES, projects: p.projects ? [{ projectKey: "agents-a740d89c", totalCostUsd: 95 }] : undefined });

beforeEach(() => {
  roles = DATA;
  fetchStatsViewMock.mockReset();
  fetchStatsViewMock.mockImplementation(serve);
});

const cells = (r: HTMLElement) => within(r).getAllByRole("cell").map((c) => c.textContent);

const requests = (view: string) => fetchStatsViewMock.mock.calls.filter((c) => c[0] === view).map((c) => c[1] as StatsViewParams);
const days = (p: StatsViewParams) => Math.round((p.to.getTime() - p.from.getTime()) / 86400000);
const chip = (group: string, name: string | RegExp) => within(screen.getByRole("group", { name: group })).getByRole("button", { name });
const stageRows = () =>
  within(screen.getAllByRole("table")[0])
    .getAllByRole("row")
    .slice(1)
    .map((r) => cells(r)[1]);
const rolesTable = () => screen.findByRole("table", { name: "Spend and agent time per role" });

it("opens on the 7d chip and requests its 7-day window for both tables", async () => {
  render(<SpendByStage />);
  await rolesTable();
  expect(days(requests("role-costs")[0])).toBe(7);
  expect(requests("stage-leaderboard").map(days)).toEqual([7, 7]);
  expect(chip("Period", "7d")).toHaveAttribute("aria-pressed", "true");
});

it("renders the stage table above the roles table, under one set of chips", async () => {
  render(<SpendByStage />);
  await screen.findByText("Other 1 stages");
  await rolesTable();
  expect(screen.getByRole("heading", { name: "Spend by stage" })).toBeInTheDocument();
  expect(screen.getAllByRole("table").map((t) => t.getAttribute("aria-label"))).toEqual([null, "Spend and agent time per role"]);
  expect(screen.getAllByRole("group", { name: "Period" })).toHaveLength(1);
  expect(screen.getAllByRole("group", { name: "Project" })).toHaveLength(1);
});

it("shows the top ten stages and folds the rest into an Other row", async () => {
  render(<SpendByStage />);
  await screen.findByText("Other 1 stages");
  expect(stageRows()).toHaveLength(11);
  expect(stageRows().at(-1)).toBe("Other 1 stages");
  expect(screen.getByText("Biggest riser")).toBeInTheDocument();
  expect(screen.getByText("Top 3 stages")).toBeInTheDocument();
});

it("refetches both tables with the same window and project when Period or Project changes", async () => {
  render(<SpendByStage />);
  await screen.findByText("Other 1 stages");
  const last = (view: string) => requests(view).filter((p) => view === "role-costs" || p.projects).at(-1)!;
  const shared = (view: string) => [last(view).from.getTime(), last(view).to.getTime(), last(view).project];

  await userEvent.click(chip("Period", "30d"));
  expect(days(last("role-costs"))).toBe(30);
  expect(shared("stage-leaderboard")).toEqual(shared("role-costs"));

  await userEvent.click(await within(screen.getByRole("group", { name: "Project" })).findByRole("button", { name: /^agents/ }));
  expect(last("role-costs").project).toBe("agents-a740d89c");
  expect(shared("stage-leaderboard")).toEqual(shared("role-costs"));
});

it("narrows only the stage table by Command, leaving the roles request and table as they were", async () => {
  render(<SpendByStage />);
  await screen.findByText("Other 1 stages");
  const roleRows = () => within(screen.getByRole("table", { name: "Spend and agent time per role" })).getAllByRole("row").map((r) => r.textContent);
  await rolesTable();
  const before = { requests: requests("role-costs").length, rows: roleRows() };

  await userEvent.click(chip("Command", /^\/flow-fast/));
  expect(stageRows()).toHaveLength(1);
  expect(requests("role-costs")).toHaveLength(before.requests);
  expect(roleRows()).toEqual(before.rows);
});

it("drops the weekly stage · role table", async () => {
  render(<SpendByStage />);
  await rolesTable();
  expect(screen.queryByRole("table", { name: "Spend per week by stage" })).toBeNull();
  expect(screen.queryByRole("group", { name: /^Week of/ })).toBeNull();
});

it("groups roles under a stage row carrying the stage's totals", async () => {
  render(<SpendByStage />);
  const table = await screen.findByRole("table", { name: "Spend and agent time per role" });
  const rows = within(table).getAllByRole("row").slice(1).filter((r) => !r.hidden);
  expect(rows.map(cells)).toEqual([
    ["Implementation", "5", "$7.00", "70%", "2h 01m", "", "", "", ""],
    ["Writes the codeimplementer", "4", "$6.00", "60%", "2h 00m", "10m", "$2.00", "25%", "opus low · 75%+2"],
    ["Fixes findings and defectsfixer", "1", "$1.00", "10%", "0h 01m", "1m", "$1.00", "0%", "opus low · 100%"],
    ["Review", "2", "$3.00", "30%", "0h 10m", "", "", "", ""],
    ["Reviews the branchpanel-reviewer", "2", "$3.00", "30%", "0h 10m", "5m", "$1.50", "0%", "opus medium · 100%"],
  ]);
});

it("opens every pair of a role under its mix on click, unpriced runs on one line", async () => {
  render(<SpendByStage />);
  const table = await screen.findByRole("table", { name: "Spend and agent time per role" });
  const row = within(table).getByRole("row", { name: /Writes the code/ });
  expect(screen.queryByTestId("role-pairs")).toBeNull();
  await userEvent.click(row);
  const list = screen.getByTestId("role-pairs");
  expect(within(list).getAllByTestId("role-pair").map((p) => p.textContent)).toEqual(["opuslow$4.50×2", "sonnetlow$1.50×1"]);
  expect(list).toHaveTextContent("+ 1 unpriced run (opus · default ×1)");
  await userEvent.click(row);
  expect(screen.queryByTestId("role-pairs")).toBeNull();
});

it("shows a priced amount under a cent as <$0.01, never $0.00", async () => {
  roles = {
    roles: [{ role: "pair-judge", group: "Pair choice", dispatches: 1, priced: 1, failed: 0, costUSD: 0.004, agentSeconds: 3, medianSeconds: 3,
      pairs: [{ pair: "sonnet · low", costUSD: 0.004, dispatches: 1 }] }],
    weeks: [{ week: "2026-11-18", roles: { "pair-judge": 0.004 } }],
  };
  render(<SpendByStage />);
  const table = await screen.findByRole("table", { name: "Spend and agent time per role" });
  const row = within(table).getByRole("row", { name: /pair-judge/ });
  expect(cells(row).slice(1, 3)).toEqual(["1", "<$0.01"]);
});
