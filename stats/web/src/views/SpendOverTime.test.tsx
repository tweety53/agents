// @vitest-environment jsdom
// Spend over time: the chips each Grain/Split shows, the hash query they
// live in, and the requests each mode sends.
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import type { StatsViewParams, StatsViewSlug } from "../api";
import { weekWindow } from "../format";
import { SpendOverTime } from "./SpendOverTime";

const { fetchStatsViewMock, quotaGetMock } = vi.hoisted(() => ({ fetchStatsViewMock: vi.fn(), quotaGetMock: vi.fn() }));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return { ...actual, fetchStatsView: fetchStatsViewMock, getQuotaSnapshots: quotaGetMock };
});

// Friday 2026-06-19, local noon: the default 7 days run Sat 06-13 .. Fri 06-19.
const NOW = new Date(2026, 5, 19, 12);
const DAY = 86400000;
const PROJECTS = [
  { projectKey: "zeta-1234abcd", totalCostUsd: 9 },
  { projectKey: "alpha-0000aaaa", totalCostUsd: 1 },
];
const week = weekWindow(1, NOW.getTime()).weeks[0];
const trendRows = [
  { week, command: "/flow", projectKey: "zeta-1234abcd", costUsd: 3 },
  { week, command: "/flow", projectKey: "alpha-0000aaaa", costUsd: 5 },
  { week, command: "/flow", projectKey: "alpha-0000aaaa", costUsd: 7 },
  { week, command: "/flow-fast", projectKey: "zeta-1234abcd", costUsd: 2 },
];

// One row per 24h from `from` to `to`, a day costing its day-of-month in dollars (planning $1 of it).
// Nothing is recorded before 06-01, and 06-10 is an empty day inside the recorded span (both cost 0).
// A project spends a tenth of the account's dollars.
const dailyRows = (p: StatsViewParams) => {
  const rows = [];
  for (let t = p.from.getTime(); t < p.to.getTime(); t += DAY) {
    const d = new Date(t);
    const all = d < new Date(2026, 5, 1) || (d.getMonth() === 5 && d.getDate() === 10) ? 0 : d.getDate();
    const cost = p.project ? all / 10 : all;
    rows.push({ week: d.toISOString(), overallUsd: cost, planningUsd: cost ? 1 : 0, implementationUsd: cost ? cost - 1 : 0, reviewUsd: null, selfReviewUsd: null, visualVerifyUsd: null, otherUsd: null });
  }
  return rows;
};

const at = (day: number, h: number, pct: number) => ({ takenAt: new Date(2026, 5, day, h).toISOString(), pct });

beforeEach(() => {
  vi.useFakeTimers({ now: NOW, toFake: ["Date"] });
  onTestFinished(() => {
    vi.useRealTimers();
    window.location.hash = "";
  });
  quotaGetMock.mockReset().mockResolvedValue([]);
  fetchStatsViewMock.mockReset().mockImplementation((view: StatsViewSlug, p: StatsViewParams) =>
    Promise.resolve({
      view,
      recorded: true,
      unmeasured: false,
      projects: view === "weekly-costs" ? PROJECTS : undefined,
      rows: view === "daily-costs" ? dailyRows(p) : view === "trend" ? trendRows : [],
    }),
  );
});

const open = (hash: string) => {
  window.location.hash = hash;
  return render(<SpendOverTime />);
};
const group = (name: string) => within(screen.getByRole("group", { name }));
const chip = (g: string, name: string | RegExp) => group(g).getByRole("button", { name });
const press = (g: string, name: string | RegExp) => userEvent.click(chip(g, name));
const pressed = (g: string, name: string | RegExp) => expect(chip(g, name)).toHaveAttribute("aria-pressed", "true");
const groups = () => screen.queryAllByRole("group").map((g) => g.getAttribute("aria-label"));
const query = () => Object.fromEntries(new URLSearchParams(window.location.hash.split("?")[1]));
const requests = (view: StatsViewSlug) => fetchStatsViewMock.mock.calls.filter((c) => c[0] === view).map((c) => c[1] as StatsViewParams);

describe("hash query", () => {
  it.each([
    ["#/spend", "Week", "Phase"],
    ["#/spend?grain=day&split=change", "Day", "Phase"],
    ["#/spend?grain=day&split=model-effort", "Day", "Phase"],
    ["#/spend?grain=week", "Week", "Phase"],
    ["#/spend?grain=foo&split=bar", "Week", "Phase"],
    ["#/spend?grain=week&split=model-effort", "Week", "Model · effort"],
    ["#/spend?split=change", "Week", "Per change"],
  ])("%s opens %s / %s", (hash, grain, split) => {
    open(hash);
    expect(screen.getByRole("heading", { name: "Spend over time" })).toBeInTheDocument();
    pressed("Grain", grain);
    pressed("Split by", split);
  });

  it("is written on every grain and split switch", async () => {
    open("#/spend");
    await press("Split by", "Model · effort");
    expect(query()).toMatchObject({ grain: "week", split: "model-effort" });
    await press("Split by", "Per change");
    expect(query()).toMatchObject({ grain: "week", split: "change" });
    await press("Grain", "Day");
    expect(query()).toMatchObject({ grain: "day", split: "phase" });
    expect(window.location.hash.startsWith("#/spend?")).toBe(true);
  });

  it("is read again when the hash changes under the open view", async () => {
    open("#/spend?grain=day");
    await act(async () => {
      window.location.hash = "#/spend";
      window.dispatchEvent(new HashChangeEvent("hashchange"));
    });
    pressed("Grain", "Week");
  });

  it("reads period= and command= on load and writes them on change", async () => {
    open("#/spend?grain=week&split=change&period=26w&command=%2Fflow-fast&project=zeta-1234abcd");
    pressed("Period", "26w");
    await screen.findByRole("table");
    pressed("Command", /^\/flow-fast/);
    pressed("Project", /^zeta/);
    await press("Period", "12w");
    await screen.findByRole("table");
    await press("Command", /^\/flow\d/);
    expect(query()).toMatchObject({ period: "12w", command: "/flow" });
    expect(query()).not.toHaveProperty("project");
    await press("Project", /^alpha/);
    expect(query()).toMatchObject({ project: "alpha-0000aaaa" });
  });
});

describe("chips per mode", () => {
  it("disables Model · effort and Per change at Day, and Day resets Split to Phase", async () => {
    open("#/spend?split=change");
    await press("Grain", "Day");
    pressed("Split by", "Phase");
    expect(chip("Split by", "Per change")).toBeDisabled();
    expect(chip("Split by", "Model · effort")).toBeDisabled();
    await press("Grain", "Week");
    pressed("Split by", "Phase");
    expect(chip("Split by", "Per change")).toBeEnabled();
  });

  it("shows each mode's own chip set", async () => {
    open("#/spend?grain=day");
    expect(groups()).toEqual(["Grain", "Split by", "Project", "Range"]);
    await press("Grain", "Week");
    expect(groups()).toEqual(["Grain", "Period", "Split by", "Project"]);
    await press("Split by", "Model · effort");
    expect(groups()).toEqual(["Grain", "Period", "Split by", "Project"]);
    await press("Split by", "Per change");
    expect(groups()).toEqual(["Grain", "Period", "Split by", "Command", "Project"]);
  });

  it("keeps Project and Period across Grain switches", async () => {
    open("#/spend");
    await press("Period", "26w");
    await userEvent.click(await screen.findByRole("button", { name: /^alpha/ }));
    await press("Grain", "Day");
    pressed("Project", /^alpha/);
    await press("Grain", "Week");
    pressed("Project", /^alpha/);
    pressed("Period", "26w");
  });

  it("keeps Command when Per change is left and re-entered", async () => {
    open("#/spend?split=change");
    await screen.findByRole("table");
    await press("Command", /^\/flow-fast/);
    await press("Split by", "Phase");
    await press("Split by", "Per change");
    pressed("Command", /^\/flow-fast/);
  });
});

describe("requests", () => {
  it("Period sets the trend window at Per change", async () => {
    open("#/spend?split=change");
    await screen.findByRole("table");
    expect(requests("trend").at(-1)!.from).toEqual(weekWindow(8, NOW.getTime()).from);
    await press("Period", "26w");
    await waitFor(() => expect(requests("trend").at(-1)!.from).toEqual(weekWindow(26, NOW.getTime()).from));
    expect(requests("trend").at(-1)!.to).toEqual(NOW);
  });

  it("Week sends the selected project to weekly-costs and weekly-model-effort-costs", async () => {
    open("#/spend?split=model-effort&project=alpha-0000aaaa");
    await waitFor(() => expect(requests("weekly-model-effort-costs")).not.toHaveLength(0));
    for (const view of ["weekly-costs", "weekly-model-effort-costs"] as const) {
      expect(requests(view).map((p) => p.project)).toEqual(["alpha-0000aaaa"]);
    }
    expect(requests("weekly-costs")[0].projects).toBe(true);
  });

  it("Per change filters the trend rows client-side", async () => {
    open("#/spend?split=change");
    await screen.findByRole("table");
    expect(screen.getByText("Changes finished").nextSibling).toHaveTextContent("3");
    await press("Project", /^alpha/);
    expect(screen.getByText("Changes finished").nextSibling).toHaveTextContent("2");
    expect(requests("trend").every((p) => p.project === undefined)).toBe(true);
  });

  it("Day sends the project to daily-costs and keeps the quota figures account-wide", async () => {
    // 06-18 ends at 95; on 06-19 the quota reads 100: 5% used, $19 of account spend.
    quotaGetMock.mockResolvedValue([at(18, 22, 95), at(19, 6, 100)]);
    open("#/spend?grain=day");
    const lastBar = async () => (await screen.findAllByTestId("dc-bar")).at(-1)!;
    expect(await within(await lastBar()).findByText("$3.80/%")).toBeInTheDocument();
    await press("Project", /^alpha/);
    await waitFor(() => expect(screen.getByRole("img", { name: /^Daily costs/ }).getAttribute("aria-label")).toContain("06-19 $1.90"));
    expect(await within(await lastBar()).findByText("$3.80/%")).toBeInTheDocument();
    expect(within(await lastBar()).getByText("+5%")).toBeInTheDocument();
    // The quota request takes a window only, the same one with a project as without.
    expect(quotaGetMock.mock.calls.every((c) => c.length === 2)).toBe(true);
    expect(new Set(quotaGetMock.mock.calls.map((c) => c.join())).size).toBe(1);
    // Both the window's days and the weekday average are the project's.
    const scoped = requests("daily-costs").filter((p) => p.project === "alpha-0000aaaa");
    expect(new Set(scoped.map((p) => p.to.getTime() - p.from.getTime() > 15 * DAY))).toEqual(new Set([false, true]));
    expect(requests("weekly-costs").at(-1)!.project).toBe("alpha-0000aaaa");
  });
});

describe("day grain", () => {
  // The window fetches span at most 14 days; the all-time fetch spans months.
  const lastWindow = () => requests("daily-costs").filter((p) => p.to.getTime() - p.from.getTime() <= 15 * DAY).at(-1)!;
  const renderDaily = async () => {
    open("#/spend?grain=day");
    await screen.findAllByTestId("dc-bar");
    await screen.findAllByTestId("dc-wbar");
  };

  it("steps a window earlier and later, never past now", async () => {
    await renderDaily();
    const later = chip("Range", "Later");
    expect(later).toBeDisabled();
    const now = lastWindow();
    await press("Range", "Earlier");
    await waitFor(() => expect(lastWindow().to.getTime()).toBe(now.from.getTime()));
    expect(await screen.findAllByTestId("dc-bar")).toHaveLength(7);
    expect(later).toBeEnabled();
    await userEvent.click(later);
    await waitFor(() => expect(lastWindow().to.getTime()).toBe(now.to.getTime()));
  });

  it("counts a reset day's use before and after the reset", async () => {
    // 06-18 ends at 95; on 06-19 the quota peaks at 100, resets, and reads 10: (100 - 95) + 10.
    quotaGetMock.mockResolvedValue([at(18, 22, 95), at(19, 6, 100), at(19, 9, 10)]);
    await renderDaily();
    const last = (await screen.findAllByTestId("dc-bar")).at(-1)!;
    expect(await within(last).findByText("+15%")).toBeInTheDocument();
  });

  it("counts only the net rise over jitter dips", async () => {
    // 06-18 ends at 13; on 06-19 stale sessions dip 16 -> 13 -> 16 -> 17: only 17 - 13 counts.
    quotaGetMock.mockResolvedValue([at(18, 22, 13), at(19, 4, 16), at(19, 6, 13), at(19, 8, 16), at(19, 9, 17)]);
    await renderDaily();
    const last = (await screen.findAllByTestId("dc-bar")).at(-1)!;
    expect(await within(last).findByText("+4%")).toBeInTheDocument();
  });
});
