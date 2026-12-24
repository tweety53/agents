// @vitest-environment jsdom
// RunDetail opens one change on its own dashboard of stage runs
// (the stats-views requirement "One change opens on its own
// dashboard"). These tests cover the route's own non-negotiable rules:
// every stage run is shown attributed to its command, an unmeasured
// metric on an otherwise-measured run reads as unavailable rather than
// zero, an open run (no endedAt) reads as still running rather than
// zero-length, the header totals and each panel's cost lines are the
// server's own (GET /api/v1/runs), and that one read is polled while the
// tab is shown (every 30 s once the change is finished).
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { type PanelCost, type PlanTask, type RecordDispatch, type RunDetailResponse, type StageRunDTO, type StateBoardRow } from "../api";
import { barWidth, requestCosts, topCosts, latestTasks, groupByStage, roleGroups, doneOf, requestLook, uniqueKeys, workStatus, phaseSteps } from "../lib/runDetail";
import { RunDetail } from "./RunDetail";

const { getRunMock, otherReadMock, listStagesMock, fetchRolesMock } = vi.hoisted(() => ({
  getRunMock: vi.fn(),
  // Every per-source read the run page used to poll: none may be called now.
  otherReadMock: vi.fn(() => Promise.reject(new Error("the run page reads GET /api/v1/runs only"))),
  fetchRolesMock: vi.fn((): Promise<unknown[]> => Promise.reject(new Error("no roles"))),
  listStagesMock: vi.fn(() => Promise.resolve({ stages: ["flow.plan", "flow.implement", "flow.review", "flow.verify"] })),
}));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return {
    ...actual,
    getRun: getRunMock,
    fetchStatsView: otherReadMock,
    getPolicy: otherReadMock,
    listStages: listStagesMock,
    fetchRoles: fetchRolesMock,
  };
});

const PROJECT = "kan-16-stats-app";
const CHANGE = "kan-16-stats-app";

const EMPTY_PANEL: PanelCost = { cost: null, planner: null, roles: [], unrecorded: null, headless: [], unattributed: null, main: null };

/** A GET /api/v1/runs payload: the given stage runs, an all-null summary and no records, unless overridden. */
function payload(stageRuns: StageRunDTO[], extra: Partial<RunDetailResponse> = {}): RunDetailResponse {
  return {
    stageRuns,
    summary: { runCount: stageRuns.length, measuredRuns: 0, totalCostUsd: null, totalTokensInput: null, totalDurationMs: null, mainTokens: null, sidechainTokens: null },
    stateBoard: null,
    decisions: [],
    steps: [],
    dispatches: [],
    headless: [],
    findings: [],
    costs: { main: EMPTY_PANEL, selfReview: EMPTY_PANEL, steps: [], models: {} },
    degraded: [],
    ...extra,
  };
}

const stageRun = (id: number, stage: string, extra: Partial<StageRunDTO> = {}): StageRunDTO => ({
  stageRunId: id,
  harness: "claude-code",
  command: "/flow",
  stage,
  attempt: 1,
  startedAt: "2026-01-01T00:00:00Z",
  endedAt: "2026-01-01T00:05:00Z",
  outcome: "committed",
  metrics: {},
  ...extra,
});

/** Opens the Details section, which holds Decisions, Timeline and Stage runs and starts closed. */
async function openDetails() {
  const details = await screen.findByRole("region", { name: "Details" });
  fireEvent.click(within(details).getByRole("button", { name: "Show" }));
  return details;
}

beforeEach(() => {
  getRunMock.mockReset();
  otherReadMock.mockClear();
});

describe("a change with runs across several commands", () => {
  it("lists every stage run, each attributed to the command it ran under", async () => {
    getRunMock.mockResolvedValue(
      payload([
        stageRun(1, "1. Brainstorming", { endedAt: "2026-01-01T00:10:00Z", metrics: { cost_usd: 1.1 } }),
        stageRun(2, "SDD + TDD per task", { startedAt: "2026-01-01T00:10:00Z", endedAt: "2026-01-01T00:30:00Z", metrics: { cost_usd: 2.2 } }),
      ]),
    );

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    await openDetails();

    // No sessionId: both runs group under their command, as one session.
    expect(await screen.findByRole("row", { name: /^Session 1 · Other/ })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "1. Brainstorming" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "SDD + TDD per task" })).toBeInTheDocument();
    expect(getRunMock).toHaveBeenCalledWith(PROJECT, CHANGE, expect.objectContaining({ signal: expect.any(AbortSignal) }));
    expect(otherReadMock).not.toHaveBeenCalled();
  });
});

describe("a stage run that recorded no token metrics", () => {
  it("shows the duration and reads its token and currency figures as unavailable, not zero", async () => {
    // wall-clock time is derivable from started/endedAt, but no metrics bag at all
    getRunMock.mockResolvedValue(payload([stageRun(3, "SDD + TDD per task")]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    await openDetails();

    const row = (await screen.findByRole("cell", { name: "SDD + TDD per task" })).closest("tr") as HTMLElement;
    expect(within(row).getByText("5m")).toBeInTheDocument();
    // Cost and input tokens are both unmeasured on this run.
    expect(within(row).getAllByTestId("unavailable").length).toBeGreaterThanOrEqual(2);
    expect(within(row).queryByText("0")).not.toBeInTheDocument();
    expect(within(row).queryByText("$0.0000")).not.toBeInTheDocument();
  });
});

describe("an open stage run", () => {
  it("reads as still running rather than zero-length", async () => {
    getRunMock.mockResolvedValue(payload([stageRun(4, "SDD + TDD per task", { endedAt: undefined, outcome: undefined })]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    await openDetails();

    const stageRuns = within(await screen.findByRole("region", { name: "Stage runs" }));
    const row = (await stageRuns.findByRole("cell", { name: "SDD + TDD per task" })).closest("tr") as HTMLElement;
    expect(within(row).getByTestId("run-open")).toHaveTextContent(/^running$/);
    expect(within(row).queryByText("0m")).not.toBeInTheDocument();
  });
});

describe("the header totals", () => {
  it("are the server's summary rather than a sum of the stage runs the page holds", async () => {
    // The summary says $99.99 over 50 runs; summing the two runs' own cost_usd (1 + 1 = 2) would under-report it.
    getRunMock.mockResolvedValue(
      payload([stageRun(5, "SDD + TDD per task", { metrics: { cost_usd: 1 } }), stageRun(6, "SDD + TDD per task", { attempt: 2, metrics: { cost_usd: 1 } })], {
        summary: { runCount: 50, measuredRuns: 48, totalCostUsd: 99.99, totalTokensInput: 500000, totalDurationMs: 12345678, mainTokens: 400000, sidechainTokens: 100000 },
      }),
    );

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const totalCost = await screen.findByRole("group", { name: "Total cost" });
    expect(within(totalCost).getByText("$99.99")).toBeInTheDocument();
    expect(within(totalCost).getByText(/50 stage runs, 48 measured/)).toBeInTheDocument();
    expect(within(totalCost).queryByText("$2.00")).not.toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Now running" })).not.toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Run totals" })).getByRole("group", { name: "Active time" })).toBeInTheDocument();
  });

  it("read — when the summary measured no cost", async () => {
    getRunMock.mockResolvedValue(payload([stageRun(7, "flow.implement")]));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const totalCost = await screen.findByRole("group", { name: "Total cost" });
    expect(within(totalCost).getByText("—")).toBeInTheDocument();
  });
});

describe("the work panels render the server's cost attribution", () => {
  const main: PanelCost = {
    cost: 12.34,
    planner: { count: 1, models: "opus 5.5 · medium ×1", cost: 1.11, running: false },
    roles: [
      { role: "implementer", count: 2, models: "opus 5.5 · high ×2 ($2.22)", unpriced: "—", effortUnknown: false, cost: 2.22, failures: [], running: false },
      { role: "fixer", count: 1, models: "sonnet 4.6 ×1 (in main session)", unpriced: "inline", effortUnknown: true, cost: null, failures: [{ key: "fix-1", agentId: "f1", role: "fixer", outcome: "failed", cause: "tests" }], running: true },
    ],
    unrecorded: { count: 3, models: "sonnet 4.6 · low ×2, opus 5.5 ×1", cost: 3.33 },
    headless: [{ role: "pair-judge", count: 1, models: "haiku 4.5 · low ×1", cost: 0.44 }],
    unattributed: 3.33,
    main: 4.44,
  };
  const selfReview: PanelCost = { ...EMPTY_PANEL, cost: 0.77, main: 0.77 };
  const runs = [
    stageRun(1, "flow.plan", { endedAt: "2026-01-01T00:04:00Z" }),
    stageRun(2, "flow.implement", { startedAt: "2026-01-01T00:05:00Z", endedAt: "2026-01-01T00:09:00Z" }),
    stageRun(3, "flow.self-review", { startedAt: "2026-01-01T00:10:00Z", endedAt: "2026-01-01T00:12:00Z" }),
  ];

  it("shows each panel's header cost, planner line, role lines, unrecorded, headless and main-session lines", async () => {
    getRunMock.mockResolvedValue(payload(runs, { costs: { main, selfReview, steps: [], models: {} } }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const panel = within(await screen.findByRole("region", { name: "Main" }));
    expect(panel.getByText("$12.34")).toBeInTheDocument();
    const lines = panel.getAllByTestId("phase-role").map((li) => li.textContent);
    expect(lines).toEqual([
      "planner ×1opus 5.5 · medium ×1$1.11",
      "implementer ×2opus 5.5 · high ×2 ($2.22)$2.22",
      "fixer ×1sonnet 4.6 ×1 (in main session)in main session1 failedrunning",
      "unrecorded ×3sonnet 4.6 · low ×2, opus 5.5 ×1$3.33",
      "pair-judge ×1haiku 4.5 · low ×1$0.44",
      "main session$4.44",
    ]);
    expect(panel.getByTestId("phase-fail")).toHaveTextContent("fix-1 failed (tests)");
    // The unattributed residual is not a line of its own: it is the unrecorded line's share.
    expect(panel.queryByText("$3.33 unattributed")).not.toBeInTheDocument();

    const sr = within(screen.getByRole("region", { name: "Self-review" }));
    expect(sr.getByText("$0.77")).toBeInTheDocument();
    // Main's view of the self-review shows the server's panel cost; the runs themselves carry none.
    expect(screen.getByTestId("main-self-review")).toHaveTextContent("· $0.77");
  });

  it("places each dispatch in the phase the server assigns it", async () => {
    const fix = { id: 1, seq: 1, role: "fixer", kind: "self-review", label: "", model: "opus", startedAt: "2026-01-01T00:00:30Z" } as RecordDispatch;
    const open = [...runs.slice(0, 2), stageRun(3, "flow.self-review", { startedAt: "2026-01-01T00:10:00Z", endedAt: undefined })];
    getRunMock.mockResolvedValue(payload(open, { dispatches: [fix], costs: { main, selfReview, steps: [{ dispatch: 0, stage: "flow.self-review" }], models: {} } }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    // Started during flow.plan by the clock, the step is still the Self-review's running one.
    expect(await screen.findByTestId("self-review-now")).toHaveTextContent("Fixing");
  });

  it("drops the planner and main-session lines the server leaves null", async () => {
    getRunMock.mockResolvedValue(payload(runs, { costs: { main: { ...main, planner: null, main: null }, selfReview, steps: [], models: {} } }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = within(await screen.findByRole("region", { name: "Main" }));
    const lines = panel.getAllByTestId("phase-role").map((li) => li.textContent ?? "");
    expect(lines.some((l) => l.startsWith("planner"))).toBe(false);
    expect(lines.some((l) => l.startsWith("main session"))).toBe(false);
  });
});

describe("the reworked run view (kan-1048)", () => {
  const NOW = new Date("2026-01-01T03:00:00Z");
  const boardRow = {
    projectKey: PROJECT,
    name: CHANGE,
    state: "IN_PROGRESS",
    updatedAt: "2026-01-01T02:59:00Z",
    updatedBy: "alice",
    nextCommand: "/flow",
    doneTasks: 3,
    runCount: 2,
    fixRounds: 3,
    reviewerRuns: 9,
    selfReviewFixRounds: 1,
    selfReviewReviewerRuns: 2,
    panelRuns: 4,
    fullPanelRuns: 3,
    critical: 1,
    important: 4,
    minor: 7,
    costUsd: 6.5,
    currentStage: "flow.implement",
    currentStageStartedAt: "2026-01-01T02:00:00Z",
    tasks: [
      { n: 1, title: "Schema", state: "done" },
      { n: 2, title: "Board card", state: "in progress" },
      { n: 3, title: "Run view", state: "pending" },
    ],
    subagents: [],
  } as unknown as StateBoardRow;
  const runs = [stageRun(1, "flow.plan", { startedAt: "2026-01-01T00:00:00Z", endedAt: "2026-01-01T00:10:00Z" })];

  beforeEach(() => vi.useFakeTimers({ toFake: ["Date"], now: NOW }));
  afterEach(() => vi.useRealTimers());

  it("the Tasks panel shows the latest rows and a toggle expands it to the whole plan", async () => {
    const plan = Array.from({ length: 12 }, (_, i) => ({ n: i + 1, title: `Step ${i + 1}`, state: i < 9 ? "done" : i === 9 ? "in progress" : "pending" }));
    getRunMock.mockResolvedValue(payload(runs, { stateBoard: { ...boardRow, tasks: plan } as StateBoardRow }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Tasks" });
    expect(within(panel).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["✔ 6. Step 6", "✔ 7. Step 7", "✔ 8. Step 8", "✔ 9. Step 9", "● 10. Step 10"]);
    const toggle = within(panel).getByRole("button", { name: "Show all 12" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await act(async () => toggle.click());
    expect(within(panel).getAllByRole("listitem")).toHaveLength(12);
    expect(within(panel).getByRole("button", { name: "Show latest" })).toHaveAttribute("aria-expanded", "true");
  });

  it("the Steps panel and header read the payload's steps and board row", async () => {
    getRunMock.mockResolvedValue(payload(runs, { stateBoard: boardRow, steps: [{ id: "plan", title: "Plan the change", status: "done" }] }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    expect(within(await screen.findByRole("region", { name: "Steps" })).getByText(/Plan the change/)).toBeInTheDocument();
    expect(within(screen.getByRole("group", { name: "Fix rounds" })).getByText("3")).toBeInTheDocument();
  });
});

describe("the run view stays live", () => {
  const hidden = (v: boolean) => Object.defineProperty(document, "hidden", { configurable: true, get: () => v });
  const board = (state: string) => ({ projectKey: PROJECT, name: CHANGE, state, updatedAt: "2026-01-01T00:00:00Z", tasks: [] }) as unknown as StateBoardRow;
  const settle = async () => {
    await act(async () => {});
    await act(async () => {});
  };

  afterEach(() => {
    vi.useRealTimers();
    hidden(false);
  });

  it("refetches the one endpoint every five seconds and shows a stage run that appears", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    getRunMock.mockResolvedValue(payload([stageRun(1, "SDD + TDD per task", { endedAt: undefined })], { stateBoard: board("IN_PROGRESS") }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await openDetails();
    await screen.findAllByRole("cell", { name: "SDD + TDD per task" });

    getRunMock.mockResolvedValue(payload([stageRun(1, "SDD + TDD per task", { endedAt: undefined }), stageRun(2, "Review panel")], { stateBoard: board("IN_PROGRESS") }));
    await vi.advanceTimersByTimeAsync(5000);

    await screen.findAllByRole("cell", { name: "Review panel" });
    expect(screen.getAllByRole("cell", { name: "SDD + TDD per task" }).length).toBeGreaterThan(0);
    expect(otherReadMock).not.toHaveBeenCalled();
  });

  it("pauses while the tab is hidden and refetches at once when it is shown again", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement")], { stateBoard: board("IN_PROGRESS") }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(1);

    hidden(true);
    await act(async () => vi.advanceTimersByTime(15000));
    expect(getRunMock).toHaveBeenCalledTimes(1);

    hidden(false);
    await act(async () => document.dispatchEvent(new Event("visibilitychange")));
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(2);

    await act(async () => vi.advanceTimersByTime(5000));
    expect(getRunMock).toHaveBeenCalledTimes(3);
  });

  it("polls a FINISHED change every 30 seconds, not every 5, so a resumed change shows up", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement")], { stateBoard: board("FINISHED") }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(1);

    await act(async () => vi.advanceTimersByTime(25000));
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(1);

    await act(async () => vi.advanceTimersByTime(5000));
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(2);

    hidden(true);
    await act(async () => vi.advanceTimersByTime(60000));
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(2);
  });

  it("aborts a refresh that has not answered after 15 seconds, and the next tick refetches", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "setTimeout", "clearTimeout"] });
    getRunMock.mockResolvedValueOnce(payload([stageRun(1, "flow.plan")], { stateBoard: board("IN_PROGRESS") }));
    const signals: AbortSignal[] = [];
    getRunMock.mockImplementation((_p: string, _c: string, init?: RequestInit) => {
      signals.push(init?.signal as AbortSignal);
      return new Promise(() => {});
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await settle();

    await act(async () => vi.advanceTimersByTime(5000));
    expect(getRunMock).toHaveBeenCalledTimes(2);
    await act(async () => vi.advanceTimersByTime(14000));
    expect(signals[0].aborted).toBe(false);
    await act(async () => vi.advanceTimersByTime(1000));
    expect(signals[0].aborted).toBe(true);
    await act(async () => vi.advanceTimersByTime(5000));
    expect(getRunMock).toHaveBeenCalledTimes(3);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("keeps polling a FINISHED change while a section came back degraded, then stops", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValueOnce(payload([stageRun(1, "flow.implement")], { stateBoard: board("FINISHED"), degraded: ["decisions"] }));
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement")], { stateBoard: board("FINISHED") }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await settle();
    await act(async () => vi.advanceTimersByTime(5000));
    await settle();
    expect(getRunMock).toHaveBeenCalledTimes(2);

    await act(async () => vi.advanceTimersByTime(15000));
    expect(getRunMock).toHaveBeenCalledTimes(2);
  });

  it("keeps polling a change with no state-board row, showing its stage runs without an error", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.plan")], { stateBoard: null }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await openDetails();
    await settle();
    expect(screen.getAllByRole("cell", { name: "Planning the change" }).length).toBeGreaterThan(0);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await act(async () => vi.advanceTimersByTime(5000));
    await act(async () => vi.advanceTimersByTime(5000));
    expect(getRunMock).toHaveBeenCalledTimes(3);
  });

  it("never overlaps polls: a slow one holds back the next tick, and unmount aborts it", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValueOnce(payload([stageRun(1, "flow.plan")], { stateBoard: board("IN_PROGRESS") }));
    let signal: AbortSignal | undefined;
    getRunMock.mockImplementation((_p: string, _c: string, init?: RequestInit) => {
      signal = init?.signal ?? undefined;
      return new Promise(() => {});
    });
    const { unmount } = render(<RunDetail project={PROJECT} change={CHANGE} />);
    await settle();
    await act(async () => vi.advanceTimersByTime(5000));
    expect(getRunMock).toHaveBeenCalledTimes(2);

    await act(async () => vi.advanceTimersByTime(15000));
    expect(getRunMock).toHaveBeenCalledTimes(2);
    expect(signal?.aborted).toBe(false);

    unmount();
    expect(signal?.aborted).toBe(true);
  });

  it("keeps the shown data when a refresh fails", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    getRunMock.mockResolvedValueOnce(payload([stageRun(1, "flow.plan")]));
    getRunMock.mockRejectedValue(new Error("down"));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await openDetails();
    await settle();
    await act(async () => vi.advanceTimersByTime(5000));
    await settle();
    expect(screen.getAllByRole("cell", { name: "Planning the change" }).length).toBeGreaterThan(0);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the error when the first read fails", async () => {
    getRunMock.mockRejectedValue(new Error("not found"));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Failed to load: not found");
  });
});

describe("histogram", () => {
  it("topCosts drops free and unpriced entries, sorts, and folds the rest", () => {
    const by = new Map([["a", 1], ["b", 5], ["c", 3], ["d", 0], ["e", 9]]);
    const r = topCosts(by, new Set(["e"]), 2);
    expect(r.shown).toEqual([["b", 5], ["c", 3]]);
    expect(r.rest).toEqual([["a", 1]]);
    expect(r.max).toBe(5);
  });
  it("requestCosts sums per request, costliest first", () => {
    const r = requestCosts([{ request: 1, cost: 1 }, { request: 2, cost: 4 }, { request: 1, cost: 2 }, { cost: 9 }, { request: 3, cost: null }]);
    expect(r).toEqual({ bars: [[2, 4], [1, 3]], max: 4 });
  });
  it("barWidth is zero against an empty max", () => {
    expect(barWidth(1, 0)).toBe(0);
    expect(barWidth(1, 4)).toBe(25);
  });
});

const task = (n: number, state: PlanTask["state"]): PlanTask => ({ n, title: `t${n}`, state });
const ns = (ts: PlanTask[]) => ts.map((t) => t.n);
const plan = (done: number, current: number[], pending: number) => [
  ...Array.from({ length: done }, (_, i) => task(i + 1, "done")),
  ...current.map((n) => task(n, "in progress")),
  ...Array.from({ length: pending }, (_, i) => task(done + current.length + i + 1, "pending")),
];
const inProgress = (t: PlanTask) => t.state === "in progress";

describe("latestTasks", () => {
  it("always shows the current tasks", () => expect(ns(latestTasks(plan(9, [10, 11, 12, 13, 14, 15, 16], 0), inProgress))).toEqual([10, 11, 12, 13, 14, 15, 16]));
  it("fills up to five with the finished tasks of highest number, in plan order", () => expect(ns(latestTasks(plan(9, [10], 5), inProgress))).toEqual([6, 7, 8, 9, 10]));
  it("hides pending tasks", () => expect(ns(latestTasks(plan(1, [2], 9), inProgress))).toEqual([1, 2]));
  it("shows every non-pending task when fewer than five", () => expect(ns(latestTasks(plan(3, [], 4), inProgress))).toEqual([1, 2, 3]));
  it("takes current from the predicate, not the task state", () => expect(ns(latestTasks(plan(8, [], 0), (t) => t.n === 2))).toEqual([2, 5, 6, 7, 8]));
});

const entry = (role: string, group: string) => ({ role, group, base: [], optin: [], does: "" });

describe("runGroups", () => {
  const groups = roleGroups([entry("main", "Main"), entry("planner", "Plan"), entry("reviewer", "Review")]);
  it("orders groups by the table and skips main", () => {
    expect(groups.order).toEqual(["Plan", "Review"]);
    expect(groups.groupOf.has("main")).toBe(false);
  });
  it("groups rows in table order, unknown roles under Other, dropping empty groups", () => {
    const rows = [{ role: "reviewer" }, { role: "mystery" }, { role: "planner" }, { role: "reviewer" }];
    expect(groupByStage(rows, groups).map((g) => [g.name, g.rows.length])).toEqual([["Plan", 1], ["Review", 2], ["Other", 1]]);
  });
});

describe("taskStates", () => {
  it("phaseSteps keeps a dispatch's round and part, which the Main summary counts by", () => {
    const d = { id: 1, label: "", kind: "fix", role: "implementer", model: "opus", startedAt: "2026-01-01T00:00:00Z", round: 2, part: "api" };
    expect(phaseSteps([{ dispatch: 0, stage: "flow.review" }], [d])).toMatchObject([{ round: 2, part: "api" }]);
  });

  it("workStatus is idle without runs, running while one is open, else done", () => {
    expect(workStatus([])).toBe("idle");
    expect(workStatus([{ endedAt: "x" }, {}])).toBe("running");
    expect(workStatus([{ endedAt: "x" }])).toBe("done");
    expect(workStatus([{ endedAt: "x" }, {}], true)).toBe("done");
    expect(workStatus([], true)).toBe("idle");
  });

  it("treats a FINISHED change as done even if stage runs, currentStage, or subagents appear open", async () => {
    const finishedBoard = {
      projectKey: PROJECT,
      name: CHANGE,
      state: "FINISHED",
      updatedAt: "2026-01-01T00:10:00Z",
      currentStage: "flow.self-review",
      tasks: [{ n: 1, title: "One", state: "done" }],
      subagents: [{ role: "implementer", key: "task-1", label: "Implementing task 1", kind: "task", model: "opus", startedAt: "2026-01-01T00:05:00Z" }],
    } as unknown as StateBoardRow;
    getRunMock.mockResolvedValue(
      payload([
        stageRun(1, "flow.implement", { endedAt: undefined }),
        stageRun(2, "flow.self-review", { endedAt: undefined }),
      ], { stateBoard: finishedBoard }),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const main = await screen.findByRole("region", { name: "Main" });
    expect(within(main).getByTestId("main-now")).toHaveTextContent("Now: Done");
    expect(within(main).getByText(/· done ·/)).toBeInTheDocument();
    expect(within(main).queryByText(/· running ·/)).not.toBeInTheDocument();
    expect(within(main).getByTestId("main-progress")).not.toHaveTextContent("●");
    expect(within(main).getByTestId("main-progress")).toHaveTextContent("self-review ✓");
    expect(within(main).getByTestId("main-self-review")).toHaveTextContent(/^Self-review: done/);

    const sr = screen.getByRole("region", { name: "Self-review" });
    expect(within(sr).getByText(/· done ·/)).toBeInTheDocument();
    expect(within(sr).getByRole("button", { name: "Show" })).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("region", { name: "Agents" })).not.toBeInTheDocument();
  });

  it("does not highlight any task as current on a FINISHED change even with in-progress tasks or open dispatches", async () => {
    const finishedBoard = {
      projectKey: PROJECT,
      name: CHANGE,
      state: "FINISHED",
      updatedAt: "2026-01-01T00:10:00Z",
      tasks: [
        { n: 1, title: "One", state: "done" },
        { n: 2, title: "Two", state: "in progress" },
      ],
    } as unknown as StateBoardRow;
    const openDispatch = { id: 1, seq: 1, role: "implementer", key: "task-2", label: "Implementing task 2", kind: "task", taskId: "2", model: "opus", startedAt: "2026-01-01T00:01:00Z" } as RecordDispatch;
    getRunMock.mockResolvedValue(
      payload([stageRun(1, "flow.implement", { endedAt: undefined })], {
        stateBoard: finishedBoard,
        dispatches: [openDispatch],
        costs: { main: EMPTY_PANEL, selfReview: EMPTY_PANEL, steps: [{ dispatch: 0, stage: "flow.implement" }], models: {} },
      }),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const tasks = await screen.findByRole("region", { name: "Tasks" });
    expect(tasks.querySelector('[aria-current="step"]')).toBeNull();
    expect(within(tasks).queryByText("●")).not.toBeInTheDocument();
  });

  it("toggles an open non-interactive Self-review panel closed on the first click of Hide and back open on Show", async () => {
    const inProgressBoard = {
      projectKey: PROJECT,
      name: CHANGE,
      state: "IN_PROGRESS",
      updatedAt: "2026-01-01T00:10:00Z",
      currentStage: "flow.self-review",
      tasks: [{ n: 1, title: "One", state: "done" }],
    } as unknown as StateBoardRow;
    getRunMock.mockResolvedValue(
      payload([stageRun(1, "flow.self-review", { endedAt: undefined })], { stateBoard: inProgressBoard }),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const sr = await screen.findByRole("region", { name: "Self-review" });
    const hideBtn = within(sr).getByRole("button", { name: "Hide" });
    expect(hideBtn).toHaveAttribute("aria-expanded", "true");
    expect(within(sr).getByTestId("self-review-now")).toBeInTheDocument();

    await act(async () => hideBtn.click());
    const showBtn = within(sr).getByRole("button", { name: "Show" });
    expect(showBtn).toHaveAttribute("aria-expanded", "false");
    expect(within(sr).queryByTestId("self-review-now")).not.toBeInTheDocument();

    await act(async () => showBtn.click());
    expect(within(sr).getByRole("button", { name: "Hide" })).toHaveAttribute("aria-expanded", "true");
    expect(within(sr).getByTestId("self-review-now")).toBeInTheDocument();
  });

  it("treats an interactive FINISHED change as done even if stage runs are open and no request is active", async () => {
    const finishedBoard = {
      projectKey: PROJECT,
      name: CHANGE,
      command: "/flow-interactive",
      state: "FINISHED",
      updatedAt: "2026-01-01T00:10:00Z",
      tasks: [{ n: 1, title: "Req 1", state: "done" }],
      subagents: [],
    } as unknown as StateBoardRow;
    getRunMock.mockResolvedValue(
      payload(
        [
          stageRun(1, "flow.implement", { command: "/flow-interactive", request: 1, endedAt: undefined }),
          stageRun(2, "flow.self-review", { command: "/flow-interactive", request: 1, endedAt: undefined }),
        ],
        { stateBoard: finishedBoard },
      ),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const main = await screen.findByRole("region", { name: "Main" });
    expect(within(main).getByText(/· done ·/)).toBeInTheDocument();
    expect(within(main).queryByText(/· running ·/)).not.toBeInTheDocument();

    const sr = screen.getByRole("region", { name: "Self-review" });
    expect(within(sr).getByText(/· done ·/)).toBeInTheDocument();
    expect(within(sr).queryByText(/· running ·/)).not.toBeInTheDocument();
    expect(within(sr).getByRole("button", { name: "Show" })).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("region", { name: "Agents" })).not.toBeInTheDocument();
  });

  it("requestLook marks by state and outcome", () => {
    const t = { n: 1, title: "t" };
    expect(requestLook({ ...t, state: "in progress" })).toEqual({ cls: "current", mark: "●" });
    expect(requestLook({ ...t, state: "pending" })).toEqual({ cls: "queued", mark: "○" });
    expect(requestLook({ ...t, state: "done", outcome: "dropped" })).toEqual({ cls: "dropped", mark: "–" });
    expect(requestLook({ ...t, state: "done" })).toEqual({ cls: "landed", mark: "✓" });
    expect(requestLook({ ...t, state: "done", outcome: "handed-off" })).toEqual({ cls: "landed", mark: "✓" });
  });
  it("doneOf counts done tasks", () => expect(doneOf([{ n: 1, title: "a", state: "done" }, { n: 2, title: "b", state: "pending" }])).toBe("1/2"));
  it("uniqueKeys suffixes only repeats", () => {
    const keys = uniqueKeys(["1", "2", "1", "1"]);
    expect(new Set(keys).size).toBe(4);
    expect(keys.slice(0, 2)).toEqual(["1", "2"]);
  });
});

describe("the Details section", () => {
  const board = (command: string) => ({ projectKey: PROJECT, name: CHANGE, command, state: "IN_PROGRESS", updatedAt: "2026-01-01T00:10:00Z", tasks: [], subagents: [] }) as unknown as StateBoardRow;
  const decisions = [{ decision: { class: "big", implementer: { model: "opus", effort: "low", reason: "r" } } }] as unknown as RunDetailResponse["decisions"];
  const panels = ["Decisions", "Timeline", "Stage runs"];

  it.each(["/flow", "/flow-interactive"])("on a %s page is closed on first render and opens to the three panels", async (command) => {
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement", { command })], { stateBoard: board(command), decisions }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const details = await screen.findByRole("region", { name: "Details" });
    const show = within(details).getByRole("button", { name: "Show" });
    expect(show).toHaveAttribute("aria-expanded", "false");
    for (const name of panels) expect(screen.queryByRole("region", { name })).not.toBeInTheDocument();

    fireEvent.click(show);
    expect(within(details).getByRole("button", { name: "Hide" })).toHaveAttribute("aria-expanded", "true");
    expect(within(details).getAllByRole("region").map((r) => r.getAttribute("aria-label"))).toEqual(panels);
    // Each panel shows its content, with no toggle of its own.
    expect(within(details).getByTestId("decision-row")).toBeInTheDocument();
    expect(within(details).queryByRole("button", { name: /timeline|^Show/i })).not.toBeInTheDocument();
  });
});
