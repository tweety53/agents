// @vitest-environment jsdom
// Interaction and state-transition tests for the views; formatting and
// grouping logic is covered by the src/lib tests.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import type {
  SelfReviewRow,
  HealthViewSlug,
  StatsResponse,
  StatsViewSlug,
  SpendViewSlug,
  ViewName,
  WeeklyModelEffortViewSlug,
} from "../api";
import { App } from "../App";
import { AgentRoles } from "./AgentRoles";
import { FlowHealth, nested } from "./FlowHealth";
import { SelfReview } from "./SelfReview";
import { StateBoard } from "./StateBoard";

const { fetchStatsViewMock, fetchProjectsMock, fetchRolesMock, postRolesEditMock, reviewMock, pageMock, fetchGuardsMock } = vi.hoisted(() => ({
  reviewMock: vi.fn(() => Promise.resolve()),
  pageMock: vi.fn(),
  postRolesEditMock: vi.fn(),
  fetchStatsViewMock: vi.fn(),
  fetchProjectsMock: vi.fn(),
  fetchRolesMock: vi.fn(),
  fetchGuardsMock: vi.fn(),
}));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return {
    ...actual,
    fetchStatsView: fetchStatsViewMock,
    fetchProjects: fetchProjectsMock,
    fetchRoles: fetchRolesMock,
    fetchGuards: fetchGuardsMock,
    postRolesEdit: postRolesEditMock,
    reviewSelfReviewFinding: reviewMock,
    fetchSelfReviewPage: pageMock,
  };
});

const period = { from: new Date("2026-01-01T00:00:00Z"), to: new Date("2026-02-01T00:00:00Z") };

function envelope<Row>(view: StatsViewSlug, rows: Row, recorded = true, unmeasured = false): StatsResponse<Row> {
  return {
    view,
    from: period.from.toISOString(),
    to: period.to.toISOString(),
    boundaryConvention: "a stage run is attributed to the period containing its start instant",
    recorded,
    unmeasured,
    rows,
  };
}

// One guard-health row: runs, fired, cannot-answer, median and summed run time, last fired instant.
const gh = (guard: string, runs: number, fired: number, cannotAnswer: number, medianMs: number, totalMs: number, lastFiredAt: string | null) => ({
  guard,
  runs,
  fired,
  cannotAnswer,
  medianMs,
  totalMs,
  lastFiredAt,
});

const fixtures: Record<
  Exclude<ViewName, "spend" | "spend-stages" | "flow-health" | "agent-roles"> | "stage-leaderboard" | SpendViewSlug | HealthViewSlug | WeeklyModelEffortViewSlug,
  StatsResponse<unknown, unknown>
> = {
  "state-board": envelope("state-board", [
    {
      projectKey: "kan-16-stats-app",
      name: "kan-16-stats-app",
      state: "IN_PROGRESS",
      updatedAt: "2026-01-15T10:00:00Z",
      updatedBy: "alice",
      nextCommand: "/flow-fast",
      runCount: 7,
      fixRounds: 5,
      reviewerRuns: 14,
      selfReviewFixRounds: 1,
      selfReviewReviewerRuns: 2,
      costUsd: 12.5,
      cost24h: 0,
      cost7d: 1,
      cost30d: 2,
      wallClockMs: 5400000,
      errors: 3,
      currentStage: "flow.implement",
      currentStageStartedAt: "2026-01-15T11:30:00Z",
      doneTasks: 20,
      selfReviewTasks: [
        { n: 1, title: "Fix A", state: "done" },
        { n: 2, title: "Fix B", state: "pending" },
      ],
      subagents: [
        { role: "implementer", model: "opus", startedAt: "2026-01-15T11:50:00Z" },
        { role: "reviewer", model: "opus", startedAt: "2026-01-15T11:55:00Z" },
        { role: "implementer", model: "opus", startedAt: "2026-01-15T11:56:00Z", inline: true },
      ],
    },
    {
      projectKey: "kan-16-stats-app",
      name: "kan-29-never-observed",
      state: "STARTED",
      updatedAt: "2026-01-15T09:00:00Z",
      updatedBy: "bob",
      nextCommand: "/flow",
      runCount: 0,
      costUsd: 0,
      cost24h: 0,
      cost7d: 1,
      cost30d: 2,
      wallClockMs: 0,
      errors: 0,
      currentStage: "flow.plan",
      currentStageStartedAt: "2026-01-15T11:50:00Z",
    },
    {
      projectKey: "gymie-7c1f238a",
      name: "kan-5-old",
      state: "STARTED",
      tasks: [{ n: 6, title: "In-run fix 1 — visual-verify: divider missing", state: "in progress" }],
      subagents: [{ role: "implementer", taskId: "6", model: "opus", startedAt: "2026-01-15T11:58:00Z", inline: true }],
      lastStage: "flow.writing-plans",
      lastStageEndedAt: "2026-01-15T11:55:00Z",
      updatedAt: "2026-01-01T10:00:00Z",
      updatedBy: "erin",
      nextCommand: "/flow",
      runCount: 1,
      costUsd: 2,
      cost24h: 0,
      cost7d: 1,
      cost30d: 2,
      wallClockMs: 1000,
      errors: 0,
    },
    {
      projectKey: "kan-16-stats-app",
      name: "kan-31-replan-fold",
      state: "FINISHED",
      updatedAt: "2026-01-15T08:00:00Z",
      updatedBy: "carol",
      nextCommand: "/flow",
      runCount: 2,
      costUsd: 1.25,
      cost24h: 0,
      cost7d: 1,
      cost30d: 2,
      wallClockMs: 45000,
      errors: 11,
    },
    {
      projectKey: "kan-16-stats-app",
      name: "pipeline-fix-x-14",
      state: "FINISHED",
      updatedAt: "2026-01-15T07:00:00Z",
      updatedBy: "dave",
      nextCommand: "",
      runCount: 1,
      costUsd: 0.5,
      cost24h: 0,
      cost7d: 1,
      cost30d: 2,
      wallClockMs: 1000,
      errors: 0,
    },
    {
      projectKey: "kan-16-stats-app",
      name: "self-review-kan-31-replan-fold",
      state: "FINISHED",
      updatedAt: "2026-01-15T07:00:00Z",
      updatedBy: "dave",
      nextCommand: "",
      runCount: 0,
      costUsd: 0,
      cost24h: 0,
      cost7d: 0,
      cost30d: 0,
      wallClockMs: 0,
      errors: 0,
    },
  ]),
  trend: envelope("trend", []),
  "stage-leaderboard": envelope("stage-leaderboard", []),
  "weekly-costs": envelope("weekly-costs", []),
  "weekly-model-effort-costs": envelope("weekly-model-effort-costs", []),
  reviewers: envelope("reviewers", []),
  "daily-costs": envelope("daily-costs", []),
  "guard-health": envelope("guard-health", [
    gh("check-plan-shape", 6794, 3403, 37, 102, 3798824, "2026-11-04T10:00:00Z"),
    gh("check-references", 2246, 110, 0, 618, 2056971, "2026-11-04T09:00:00Z"),
    gh("check-no-bash", 35, 0, 0, 95, 3421, null),
  ]),
  "self-review": envelope("self-review", [
    { id: 1, recordedAt: "2026-01-12T10:00:00Z", project: "agents", change: "kan-1", angle: "flow-fix", note: "[theme: guard-false-pass] guard misses a case", disposition: "fixed", ref: "abc1234", severity: "important", detail: "## Why\nthe guard skips empty input", reviewStatus: "", reason: "", theme: "guard-false-pass", effort: "", commitUrl: "https://github.com/o/r/commit/abc1234" },
    { id: 2, recordedAt: "2026-01-11T10:00:00Z", project: "agents", change: "kan-1", angle: "flow-cost", note: "cheaper reviewer", disposition: "fixed", ref: "def5678", severity: "minor", detail: "", reviewStatus: "", commitUrl: "https://github.com/o/r/commit/def5678" },
    { id: 3, recordedAt: "2026-01-10T10:00:00Z", project: "agents", change: "kan-1", angle: "flow-speed", note: "[theme: guard-false-pass] cache the guard", disposition: "suggested", ref: "", severity: "minor", detail: "## Proposal\nCache the guard result.\n\n## What happened\nThe guard re-ran on every call.\n\n## Examples\n- task 3 — ran 40 times\n\n## Effort and risk\nEffort: S\nTouches: 1 file\nRisk: Low\nGuard: extends check-references\n\n## Done when\n- [ ] faster", reviewStatus: "to-review", reason: "", theme: "guard-false-pass", effort: "S", commitUrl: "" },
    { id: 4, recordedAt: "2026-01-09T10:00:00Z", project: "agents", change: "kan-2", angle: "flow-improvement", note: "split the brief", disposition: "suggested", ref: "", severity: "minor", detail: "## Why\nlong", reviewStatus: "declined", reason: "too noisy", theme: "", effort: "", commitUrl: "" },
    { id: 5, recordedAt: "2026-01-08T10:00:00Z", project: "agents", change: "kan-2", angle: "flow-improvement", note: "panel caught it early", disposition: "noted", ref: "", severity: "", detail: "", reviewStatus: "", commitUrl: "" },
  ]),
};

// The board filters by Updated relative to now; every case runs at one
// pinned instant so which fixture rows fall inside 24h/7d is fixed.
const BOARD_NOW = new Date("2026-01-15T12:00:00Z");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: BOARD_NOW });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  fetchStatsViewMock.mockReset();
  fetchStatsViewMock.mockImplementation((view: keyof typeof fixtures) => Promise.resolve(fixtures[view]));
  fetchProjectsMock.mockReset();
  fetchProjectsMock.mockResolvedValue([]);
});

describe("views render their fixture response's actual values", () => {
  it("state board filters by chips and state tiles", async () => {
    const user = userEvent.setup();
    render(<StateBoard />);
    const table = await screen.findByRole("table");
    const tile = (name: RegExp) => screen.getByRole("button", { name });
    const visible = (name: string) => within(table).queryByRole("link", { name }) !== null;
    const clear = () => user.click(screen.getByRole("button", { name: "Clear filters" }));
    // ...through past now: a change updated this instant is inside the half-open period.
    expect(fetchStatsViewMock.mock.calls[0][1].to.getTime()).toBeGreaterThan(BOARD_NOW.getTime());
    // Updated defaults to 7d: the fortnight-old change is hidden, and the
    // tiles count only what the other filters leave.
    expect(visible("kan-5-old")).toBe(false);
    expect(tile(/^Planning/)).toHaveTextContent("1");
    expect(screen.queryByRole("button", { name: "Clear filters" })).not.toBeInTheDocument();
    await user.click(within(screen.getByRole("group", { name: "Updated" })).getByRole("button", { name: "All" }));
    expect(tile(/^Planning/)).toHaveTextContent("2");
    expect(visible("kan-5-old")).toBe(true);
    // A Project chip narrows rows and tiles.
    await user.click(within(screen.getByRole("group", { name: "Project" })).getByRole("button", { name: /^gymie/ }));
    expect(tile(/^Planning/)).toHaveTextContent("1");
    expect(tile(/^Integrating & review/)).toHaveTextContent("0");
    expect(visible("kan-16-stats-app")).toBe(false);
    // Clear filters resets every filter, Updated back to 7d.
    await clear();
    expect(visible("kan-5-old")).toBe(false);
    expect(visible("kan-16-stats-app")).toBe(true);
    await user.type(screen.getByRole("searchbox", { name: "Search changes" }), "KAN-29");
    expect(visible("kan-29-never-observed")).toBe(true);
    expect(visible("kan-16-stats-app")).toBe(false);
    await clear();
    // A state tile filters by its state and opens its collapsed group.
    await user.click(tile(/^Finished/));
    expect(tile(/^Finished/)).toHaveAttribute("aria-pressed", "true");
    expect(visible("kan-31-replan-fold")).toBe(true);
    expect(visible("kan-16-stats-app")).toBe(false);
  });

  it("state board stops refetching while the tab is hidden", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now: BOARD_NOW });
    const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
    const { unmount } = render(<StateBoard />);
    await act(async () => {});
    const before = fetchStatsViewMock.mock.calls.length;
    await act(async () => vi.advanceTimersByTime(15000));
    expect(fetchStatsViewMock.mock.calls.length).toBe(before);
    // Showing the tab again refetches at once.
    hidden.mockReturnValue(false);
    vi.setSystemTime(BOARD_NOW.getTime() + 15000);
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    expect(fetchStatsViewMock.mock.calls.length).toBe(before + 1);
    // Unmounted, the board no longer listens for the tab coming back.
    const removed = vi.spyOn(document, "removeEventListener");
    unmount();
    expect(removed).toHaveBeenCalledWith("visibilitychange", expect.any(Function));
    removed.mockRestore();
    hidden.mockRestore();
  });

  it("state board polls only open changes, reading finished ones once per period chip", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now: BOARD_NOW });
    render(<StateBoard />);
    await act(async () => {});
    const periods = () => fetchStatsViewMock.mock.calls.map((c) => [(c[1] as { from: Date }).from.getTime(), (c[1] as { to: Date }).to.getTime()]);
    const DAY = 24 * 60 * 60 * 1000;
    // The open poll asks for an empty period -- the store adds every unfinished change -- and finished ones come from the 30d window.
    expect(periods()).toEqual(expect.arrayContaining([[BOARD_NOW.getTime() + DAY, BOARD_NOW.getTime() + DAY], [BOARD_NOW.getTime() - 30 * DAY, BOARD_NOW.getTime() + DAY]]));
    const before = periods().length;
    await act(async () => vi.advanceTimersByTime(5000));
    expect(periods().slice(before)).toEqual([[BOARD_NOW.getTime() + 5000 + DAY, BOARD_NOW.getTime() + 5000 + DAY]]);
    fireEvent.click(within(screen.getByRole("group", { name: "Updated" })).getByRole("button", { name: "All" }));
    await act(async () => {});
    expect(periods().at(-1)![0]).toBe(0);
  });

  it("state board rereads finished changes once a polled change leaves the open set", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now: BOARD_NOW });
    const rows = fixtures["state-board"].rows as { name: string; state: string }[];
    let open = rows.filter((r) => r.state !== "FINISHED");
    const isPoll = (p: { from: Date; to: Date }) => p.from.getTime() === p.to.getTime();
    fetchStatsViewMock.mockImplementation((_v: string, p: { from: Date; to: Date }) =>
      Promise.resolve({ ...fixtures["state-board"], rows: isPoll(p) ? open : rows }),
    );
    render(<StateBoard />);
    await act(async () => {});
    fireEvent.click(screen.getByRole("row", { name: /^▾Finished/ }));
    await act(async () => {});
    const reads = () => fetchStatsViewMock.mock.calls.filter((c) => !isPoll(c[1])).length;
    const first = reads();
    await act(async () => vi.advanceTimersByTime(5000));
    expect(reads()).toBe(first);
    open = open.slice(1);
    await act(async () => vi.advanceTimersByTime(5000));
    expect(reads()).toBe(first + 1);
  });

  // The server's lists over the fixture rows: `show`/`status` pick the list, newest first.
  const servePages = (rows: SelfReviewRow[]) =>
    pageMock.mockImplementation(async (q: { show: string; status?: string; limit: number; offset: number }) => {
      const list = rows.filter((r) => (q.show === "fixed" ? r.disposition === "fixed" : r.reviewStatus === q.status));
      const n = (s: string) => rows.filter((r) => r.reviewStatus === s).length;
      const themeCounts: Record<string, number> = {};
      for (const r of rows) if (r.theme) themeCounts[r.theme] = (themeCounts[r.theme] ?? 0) + 1;
      return { total: list.length, toReview: n("to-review"), approved: n("approved"), declined: n("declined"), fixed: rows.filter((r) => r.disposition === "fixed").length, themeCounts, limit: q.limit, offset: q.offset, rows: list.slice(q.offset, q.offset + q.limit) };
    });
  const fixtureRows = () => (fixtures["self-review"].rows as unknown as SelfReviewRow[]);

  it("self-review: opens on To review with the structured detail; approve sends the reason", async () => {
    servePages(fixtureRows());
    const user = userEvent.setup();
    render(<SelfReview />);

    // The open suggestion, theme split off its title, its sections laid out, the theme seen twice (one fixed row shares it).
    expect(await screen.findByRole("heading", { name: "cache the guard" })).toBeInTheDocument();
    expect(screen.getByText("Cache the guard result.")).toBeInTheDocument();
    expect(screen.getByText("The guard re-ran on every call.")).toBeInTheDocument();
    expect(screen.getByText("2× (theme)")).toBeInTheDocument();
    expect(screen.getByText("extends check-references")).toBeInTheDocument(); // a guard finding says new or an extension
    expect(pageMock).toHaveBeenCalledTimes(1); // the counts come with the page, no corpus fetches
    expect(screen.getByRole("button", { name: /Auto-fixed 2/ })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "abc1234" })).not.toBeInTheDocument();

    // The identifier an agent is given, and the copyable line that carries it.
    expect(screen.getByText("kan-1#3")).toBeInTheDocument();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    await user.click(screen.getByRole("button", { name: "Copy for agent" }));
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("kan-1#3"));
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("flow self-review finding-get 3"));
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("propose"));
    expect(writeText).toHaveBeenCalledWith(expect.stringContaining("only if cutting cannot"));
    expect(writeText).not.toHaveBeenCalledWith(expect.stringContaining("Implement"));

    await user.type(screen.getByLabelText("Reason"), "worth it");
    await user.click(screen.getByRole("button", { name: "Approve" }));
    expect(reviewMock).toHaveBeenCalledWith("agents", 3, "approved", "worth it");
  });
});

describe("interactive session card", () => {
  const minutesAgo = (m: number) => new Date(BOARD_NOW.getTime() - m * 60000).toISOString();
  const base = { updatedBy: "flow", nextCommand: "/flow", runCount: 1, cost24h: 0, cost7d: 0, cost30d: 0, wallClockMs: 0, errors: 0, updatedAt: minutesAgo(1) };
  const waiting = {
    ...base,
    projectKey: "gymie",
    name: "kan-1073-interactive-session-2026-10-30",
    state: "STARTED",
    command: "/flow-interactive",
    costUsd: 1.87,
    lastStage: "flow.verify",
    lastStageEndedAt: minutesAgo(6),
    tasks: [
      { n: 1, title: "Show the streak", state: "done", outcome: "landed", commit: "1111111" },
      { n: 2, title: "Widen the chart", state: "done", outcome: "landed", commit: "2222222" },
      { n: 3, title: "Hide the empty streak row", state: "done", outcome: "landed", commit: "3333333" },
    ],
  };
  const flow = {
    ...base,
    projectKey: "agents",
    name: "kan-1068-flow-plan-gate-summary",
    state: "STARTED",
    command: "/flow",
    costUsd: 9.4,
    currentStage: "flow.implement",
    currentStageStartedAt: minutesAgo(12),
    tasks: [
      { n: 1, title: "One", state: "done" },
      { n: 2, title: "Two", state: "done" },
      { n: 3, title: "Print the gate summary before the decision block", state: "pending" },
      { n: 4, title: "Four", state: "pending" },
    ],
  };

  it("an interactive session between requests reads waiting for the next request", async () => {
    fetchStatsViewMock.mockImplementation(() => Promise.resolve(envelope("state-board", [waiting])));
    render(<StateBoard />);
    const w = await screen.findByTestId("running-card");
    expect(w).toHaveTextContent("Waiting for the next request");
    expect(w).toHaveClass("awaiting");
  });

  it("a /flow change whose planning ended asks for /clear and the implementing run, and needs the operator", async () => {
    const planned = { ...flow, currentStage: undefined, currentStageStartedAt: undefined, lastStage: "flow.plan", lastStageEndedAt: minutesAgo(4), sessionSeenAt: minutesAgo(3) };
    fetchStatsViewMock.mockImplementation(() => Promise.resolve(envelope("state-board", [planned])));
    render(<StateBoard />);
    const c = await screen.findByTestId("running-card");
    expect(c).toHaveTextContent(`Planned — /clear, then /flow ${flow.name}`);
    expect(c).not.toHaveTextContent("Paused after");
    expect(c).toHaveClass("needs");
  });
});

describe("the state board is the only navigation path into a change's own dashboard", () => {
  it("links a row's change name to its run-detail route, round-tripping a URL-significant character in both segments", async () => {
    fetchStatsViewMock.mockImplementation((view: StatsViewSlug) =>
      Promise.resolve(
        envelope(view, [
          {
            projectKey: "kan/16",
            name: "kan-16 stats-app?v2",
            state: "IN_PROGRESS",
            updatedAt: "2026-01-15T10:00:00Z",
            updatedBy: "alice",
            nextCommand: "/flow-fast",
          },
        ]),
      ),
    );

    render(<StateBoard />);

    const link = await screen.findByRole("link", { name: "kan-16 stats-app?v2" });
    expect(link).toHaveAttribute(
      "href",
      `#/run/${encodeURIComponent("kan/16")}/${encodeURIComponent("kan-16 stats-app?v2")}`,
    );
  });
});

// Two projects whose keys differ only in the disambiguating hash suffix
// share a display name and must never merge into one filter.
describe("the Project filter narrows by key identity, not by display name", () => {
  const BASENAME = "agents";
  const KEY_ONE = `${BASENAME}-a740d89c`;
  const KEY_TWO = `${BASENAME}-b851e9ad`;

  function twoProjectsSharingABasename(): void {
    fetchStatsViewMock.mockImplementation((view: StatsViewSlug) =>
      Promise.resolve(
        envelope(view, [
          {
            projectKey: KEY_ONE,
            name: "kan-1",
            state: "IN_PROGRESS",
            updatedAt: "2026-01-15T10:00:00Z",
            updatedBy: "alice",
            nextCommand: "/flow-fast",
          },
          {
            projectKey: KEY_TWO,
            name: "kan-2",
            state: "STARTED",
            updatedAt: "2026-01-15T11:00:00Z",
            updatedBy: "bob",
            nextCommand: "/flow",
          },
        ]),
      ),
    );
  }

  it("offers one Project chip per project key, each narrowing to its own project", async () => {
    twoProjectsSharingABasename();
    const user = userEvent.setup();
    render(<StateBoard />);

    const table = within(await screen.findByRole("table"));
    const chips = within(screen.getByRole("group", { name: "Project" })).getAllByRole("button");
    // "All" plus one chip per key, each titled with its full key: two keys
    // sharing a display name never merge into one filter.
    expect(chips).toHaveLength(3);
    const one = chips.find((c) => c.title === KEY_ONE)!;
    const two = chips.find((c) => c.title === KEY_TWO)!;

    await user.click(one);
    expect(table.getByRole("link", { name: "kan-1" })).toBeInTheDocument();
    expect(table.queryByRole("link", { name: "kan-2" })).not.toBeInTheDocument();

    await user.click(two);
    expect(table.getByRole("link", { name: "kan-2" })).toBeInTheDocument();
    expect(table.queryByRole("link", { name: "kan-1" })).not.toBeInTheDocument();
  });
});

describe("routing", () => {
  it("the live state board is the default route", async () => {
    window.location.hash = "";
    render(<App />);
    expect(await screen.findByRole("cell", { name: "Integrating" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Live state board" })).toBeInTheDocument();
  });

  it("an unrecognised route also falls back to the state board", async () => {
    window.location.hash = "#/not-a-real-view";
    render(<App />);
    expect(await screen.findByRole("cell", { name: "Integrating" })).toBeInTheDocument();
    window.location.hash = "";
  });
});

describe("flow health", () => {
  const group = (name: string) => within(screen.getByRole("group", { name }));
  const meta = {
    groups: [{ title: "Checks", note: "gates that can refuse", guards: ["check-plan-shape", "check-references"] }],
    guards: { "check-plan-shape": { does: "Checks a plan", approved: true } },
  };
  beforeEach(() => {
    fetchGuardsMock.mockReset().mockResolvedValue({ groups: [], guards: {} });
    fetchStatsViewMock.mockReset().mockImplementation(() => Promise.resolve(fixtures["guard-health"]));
  });

  it("draws the served groups, and a guard absent from /guards lands in Other", async () => {
    fetchGuardsMock.mockResolvedValue(meta);
    render(<FlowHealth />);
    const checks = await screen.findByLabelText("Checks", { selector: ".lb-panel" });
    expect(checks).toHaveTextContent("gates that can refuse");
    expect(within(checks).getByRole("img", { name: "Checks a plan" })).toBeInTheDocument();
    expect(within(checks).getByText("approved")).toBeInTheDocument();
    const other = screen.getByLabelText("Other", { selector: ".lb-panel" });
    expect(within(other).getByText("check-no-bash")).toBeInTheDocument();
    expect(within(other).queryByRole("img")).not.toBeInTheDocument();
    expect(fetchGuardsMock).toHaveBeenCalledTimes(1);
  });

  it("shows the error state, not an ungrouped table, when /guards fails", async () => {
    fetchGuardsMock.mockRejectedValue(new Error("boom"));
    render(<FlowHealth />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Failed to load: boom");
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });

  it("flow health chips request the window and project, and Clear keeps the rank", async () => {
    const user = userEvent.setup();
    const rows = fixtures["guard-health"].rows;
    // Response order, not alphabetical: zeta before alpha.
    const projects = [
      { projectKey: "zeta-1234abcd", runs: 9000 },
      { projectKey: "alpha-0000aaaa", runs: 12 },
    ];
    fetchStatsViewMock.mockImplementation(() => Promise.resolve({ ...envelope("guard-health", rows), projects }));
    const reqs = () => fetchStatsViewMock.mock.calls.filter((c) => c[0] === "guard-health").map((c) => c[1] as { from: Date; to: Date; project?: string; projects?: boolean });
    const day = 24 * 60 * 60 * 1000;
    const now = BOARD_NOW.getTime();
    const pressed = (g: string, name: string | RegExp) => expect(group(g).getByRole("button", { name })).toHaveAttribute("aria-pressed", "true");
    render(<FlowHealth />);
    await screen.findByRole("table");
    expect(reqs()).toHaveLength(1);
    expect(reqs()[0]).toMatchObject({ projects: true, project: undefined });
    expect([reqs()[0].from.getTime(), reqs()[0].to.getTime()]).toEqual([now - 7 * day, now]);
    pressed("Period", "7d");
    expect(group("Project").getAllByRole("button").map((b) => b.textContent)).toEqual(["All", "zeta9,000", "alpha12"]);
    expect(group("Project").getByRole("button", { name: /^zeta/ }).querySelector(".lb-c")).toHaveTextContent("9,000");
    pressed("Rank by", "Fires");

    await user.click(group("Rank by").getByRole("button", { name: "Run time" }));
    await user.click(group("Project").getByRole("button", { name: /^alpha/ }));
    await waitFor(() => expect(reqs().at(-1)).toMatchObject({ project: "alpha-0000aaaa", projects: true }));
    await screen.findByRole("table");
    pressed("Rank by", "Run time");
    expect(group("Project").getByRole("button", { name: /^alpha/ })).toHaveAttribute("title", "alpha-0000aaaa");

    await user.click(group("Period").getByRole("button", { name: "30d" }));
    await waitFor(() => expect([reqs().at(-1)!.from.getTime(), reqs().at(-1)!.to.getTime()]).toEqual([now - 30 * day, now]));
    await screen.findByRole("table");
    expect(reqs().at(-1)).toMatchObject({ project: "alpha-0000aaaa" });
    pressed("Project", /^alpha/);

    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    pressed("Period", "7d");
    pressed("Project", "All");
    pressed("Rank by", "Run time");
    await waitFor(() => expect(reqs().at(-1)).toMatchObject({ project: undefined }));
    expect([reqs().at(-1)!.from.getTime(), reqs().at(-1)!.to.getTime()]).toEqual([now - 7 * day, now]);
    expect(screen.queryByRole("button", { name: "Clear filters" })).not.toBeInTheDocument();
  });
});

describe("AgentRoles", () => {
  const roles = [
    {
      role: "main", base: [], optin: [], group: "Session", does: "The session you talk to: runs the pipeline and sends out every other role.",
    },
    { role: "explorer", base: ["opus/Explore@low", "opus/Explore@medium"], optin: [], group: "Planning", does: "Reads the codebase to answer a planner's question." },
    {
      role: "plan-designer", base: ["opus/Plan@low", "opus/Plan@medium"], optin: ["fable/Plan@xhigh"], group: "Planning",
      does: "Proposes a design or plan for the planner to choose from.",
    },
    {
      role: "implementer", base: ["opus/flow-low"], optin: [],
      group: "Implementation", does: "Writes the code for one task, tests first.",
    },
  ];
  beforeEach(() => {
    postRolesEditMock.mockReset().mockResolvedValue(undefined);
    fetchRolesMock.mockReset().mockResolvedValue(roles);
  });

  it("Agent roles edits a role's base pairs", async () => {
    render(<AgentRoles />);
    const table = await screen.findByRole("region", { name: "Current roles" });
    expect(within(table).queryByRole("button", { name: "Save" })).toBeNull();
    await userEvent.click(within(table).getByRole("button", { name: "Choose main pairs for explorer" }));
    const menu = table.querySelector(".menu") as HTMLElement;
    await userEvent.click(within(menu).getByRole("checkbox", { name: "opus/Explore@low" }));
    const add = within(menu).getByRole("searchbox", { name: "Add main pair to explorer" });
    // A malformed pair, or one already listed, is never offered to add.
    await userEvent.type(add, "opus Explore");
    expect(within(menu).queryByText(/^Add “/)).toBeNull();
    await userEvent.clear(add);
    await userEvent.type(add, "opus/Explore@medium");
    expect(within(menu).queryByText(/^Add “/)).toBeNull();
    await userEvent.clear(add);
    await userEvent.type(add, "sonnet/Explore@max{Enter}");
    expect(add).toHaveValue("");
    await userEvent.click(within(menu).getByRole("button", { name: "Done" }));
    expect(table.querySelector(".menu")).toBeNull();
    await userEvent.click(within(table).getByRole("button", { name: "Save" }));
    expect(postRolesEditMock).toHaveBeenCalledWith({ explorer: { base: ["opus/Explore@medium", "sonnet/Explore@max"], optin: [] } });
    await waitFor(() => expect(fetchRolesMock).toHaveBeenCalledTimes(2));
  });

  it("Agent roles saves edits to several roles in one call", async () => {
    render(<AgentRoles />);
    const table = await screen.findByRole("region", { name: "Current roles" });
    await userEvent.click(within(table).getByRole("button", { name: "Choose main pairs for explorer" }));
    await userEvent.click(within(table).getByRole("checkbox", { name: "opus/Explore@low" }));
    await userEvent.click(within(table).getByRole("button", { name: "Done" }));
    await userEvent.click(within(table).getByRole("button", { name: "Choose main pairs for implementer" }));
    await userEvent.click(within(table).getByRole("checkbox", { name: "opus/flow-low" }));
    await userEvent.click(within(table).getByRole("button", { name: "Done" }));
    expect(table.querySelector(".savebar")).toHaveTextContent("2 roles changed: explorer, implementer");
    await userEvent.click(within(table).getByRole("button", { name: "Save" }));
    expect(postRolesEditMock).toHaveBeenCalledTimes(1);
    expect(Object.keys(postRolesEditMock.mock.calls[0][0])).toEqual(["explorer", "implementer"]);
    await waitFor(() => expect(fetchRolesMock).toHaveBeenCalledTimes(2));
  });

  it("Agent roles is a nav route", async () => {
    window.history.replaceState(null, "", "#/agent-roles");
    render(<App />);
    expect(await screen.findByRole("link", { name: "Agent roles" })).toHaveAttribute("aria-current", "page");
    expect(await screen.findByRole("region", { name: "Current roles" })).toBeInTheDocument();
  });
});

describe("nested guards", () => {
  it("sit under their caller, and stay in place when the caller is not in the panel", () => {
    const g = (guard: string, parent?: string) => ({ guard, parent, runs: 1, fired: 0, cannotAnswer: 0, medianMs: 1, totalMs: 1, lastFiredAt: null });
    const rows = [g("a"), g("kid", "b"), g("b"), g("orphan", "elsewhere"), g("grandkid", "kid")];
    expect(nested(rows).map((r) => r.guard)).toEqual(["a", "b", "kid", "grandkid", "orphan"]);
  });
});
