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
import { act, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { type PanelCost, type PlanTask, type RecordDispatch, type RunDetailResponse, type RunMetric, type RunTimings, type StageRunDTO, type StateBoardRow } from "../api";
import { RunDetail, barWidth, requestCosts, topCosts, latestTasks, groupByStage, roleGroups, doneOf, requestLook, uniqueKeys, workStatus } from "./RunDetail";

const { getRunMock, otherReadMock, listStagesMock, listFindingsMock, findChangesMock, fetchRolesMock } = vi.hoisted(() => ({
  getRunMock: vi.fn(),
  // Every per-source read the run page used to poll: none may be called now.
  otherReadMock: vi.fn(() => Promise.reject(new Error("the run page reads GET /api/v1/runs only"))),
  fetchRolesMock: vi.fn((): Promise<unknown[]> => Promise.reject(new Error("no roles"))),
  findChangesMock: vi.fn((_name: string) => Promise.resolve({ records: [] as unknown[] })),
  listFindingsMock: vi.fn((_project: string, _change: string) => Promise.resolve([] as unknown[])),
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
    listSelfReviewFindings: listFindingsMock,
    findChanges: findChangesMock,
    fetchRoles: fetchRolesMock,
  };
});

const PROJECT = "kan-16-stats-app";
const CHANGE = "kan-16-stats-app";

const H = 3_600_000;
const FROM = Date.parse("2026-11-16T16:47:00Z");
const at = (h: number) => new Date(FROM + h * H).toISOString();
const m = <T,>(value: T, definition: string, kind: RunMetric<T>["kind"]): RunMetric<T> => ({ value, definition, kind });

const columns: RunTimings["breakdowns"]["category"]["columns"] = [
  { name: "Time share", definition: "Each instant split equally among the rows active in it; rows sum to wall clock.", kind: "derived" },
  { name: "Busy", definition: "Union of the row's own intervals; not additive.", kind: "derived" },
  { name: "Cost", definition: "Sum of the rows' priced cost_usd.", kind: "measured" },
];
const tail = [
  { label: "parent commands", rows: 412, shareMs: 6 * H, busyMs: 6 * H, cost: 0, noTokens: 0 },
  { label: "idle / parent", rows: 0, shareMs: 12 * H, busyMs: 12 * H, cost: 8.51, noTokens: 0 },
];
const total = { label: "Total", rows: 460, shareMs: 49 * H, busyMs: 0, cost: 348.51, noTokens: 2 };

/** The payload's timings: one run's time and cost, as the server computes it. */
function timingsFixture(): RunTimings {
  return {
    project: PROJECT,
    change: CHANGE,
    from: at(0),
    to: at(49.35),
    open: false,
    totals: {
      wallClockMs: m(49.35 * H, "First stage begin to last stage end (now while a stage is open).", "derived"),
      agentTimeMs: m(30 * H, "Union of every dispatch row's [begin, end).", "derived"),
      parentCommandsMs: m(6.2 * H, "Union of recorded parent-side runs.", "measured"),
      idleMs: m(12.47 * H, "Wall clock minus the union of dispatches and parent commands.", "derived"),
      cost: m(348.51, "Sum of every dispatch row's priced cost_usd plus the parent session's own cost.", "measured"),
      parentSessionCost: m(8.51, "The parent session's own cost.", "measured"),
      visualVerifyShare: m(0.28, "Union of visual verifier rows over wall clock.", "derived"),
      dispatches: 183,
      noTokens: 2,
      parentCommandRuns: 412,
    },
    lanes: [
      { label: "flow.brainstorm", kind: "stage", intervals: [{ from: at(0), to: at(2), class: "completed" }] },
      { label: "planned implementer", kind: "category", intervals: [{ from: at(3), to: at(6), class: "completed" }] },
      { label: "visual verifier", kind: "category", intervals: [{ from: at(33), to: at(34), class: "completed" }] },
      { label: "parent commands", kind: "parent", intervals: [{ from: at(2), to: at(3), class: "parent" }] },
      { label: "idle / parent", kind: "idle", intervals: [{ from: at(6), to: at(7), class: "idle" }] },
    ],
    breakdowns: {
      category: { columns, rows: [{ label: "planned implementer", rows: 31, shareMs: 7 * H, busyMs: 7 * H, cost: 95.47, noTokens: 0 }, ...tail], total },
      role: { columns, rows: [{ label: "implementer", rows: 58, shareMs: 24 * H, busyMs: 21 * H, cost: 235.69, noTokens: 0 }, ...tail], total },
      model: { columns, rows: [...tail], total },
      repo: { columns, rows: [{ label: "gymie-frontend", rows: 51, shareMs: 9 * H, busyMs: 8 * H, cost: 112.6, noTokens: 1 }, ...tail], total },
      round: { columns, rows: [...tail], total },
    },
    costPerTask: [
      { task: "31", rows: 3, shareMs: 1 * H, cost: 9.88, estimated: false },
      { task: "13", rows: 5, shareMs: 0.5 * H, cost: 3.68, estimated: true, group: "13+14+16+20" },
    ],
    costPerVerifyRound: [
      { round: "verify", rows: 2, shareMs: 1.5 * H, cost: 6.2 },
      { round: "visual-verify-fix-1-rest", rows: 3, shareMs: 2 * H, cost: 13.95 },
    ],
    counts: {
      fixRounds: m({ verify: 13, panel: 3 }, "Distinct verify fix rounds N (fix-N fixer rows, visual-verify-fix-N, historic verify-fix-N), plus panel-fix rounds.", "derived"),
      departures: m([{ round: "visual-verify-fix-1-rest-gymie", departures: 9 }, { round: "visual-verify-fix-2-gymie", departures: 0 }], "The departures: line of each visual-verify report, by round.", "measured"),
      findings: m({ critical: 2, important: 11, minor: 19 }, "Recorded review findings by canonical severity.", "measured"),
      rows: m({ open: 0, aborted: 5, blocked: 15 }, "Dispatch rows by outcome.", "measured"),
    },
    dataQuality: [
      { id: "open-stage-runs", label: "open stage runs", count: 0, detail: [] },
      { id: "superseded-stage-runs", label: "superseded stage runs", count: 0, detail: [] },
      { id: "unlinked", label: "dispatch rows with no stage link", count: 0, detail: [] },
      { id: "no-tokens", label: "dispatch rows with no tokens — reason stated", count: 2, detail: ["task-13+14-reviewer · transcript harvested late", "verify-fix-13-gymie · skipped, 0 s"] },
      { id: "aborted-ran", label: "aborted rows that ran", count: 0, detail: [] },
      { id: "uncategorised", label: "uncategorised dispatch keys", count: 0, detail: [] },
      { id: "unreadable-openers", label: "unreadable openers", count: 0, detail: [] },
      { id: "unreconciled-cost", label: "unreconciled cost", count: 1, detail: [] },
      { id: "retimed", label: "retimed dispatch rows", count: 0, detail: [] },
    ],
    definitions: [],
  };
}

const EMPTY_PANEL: PanelCost = { cost: null, planner: null, roles: [], unrecorded: [], headless: [], unattributed: null, main: null };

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
    costs: { main: EMPTY_PANEL, selfReview: EMPTY_PANEL, panelDispatches: null, steps: [], models: {} },
    timings: timingsFixture(),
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

beforeEach(() => {
  getRunMock.mockReset();
  otherReadMock.mockClear();
  findChangesMock.mockClear();
  listFindingsMock.mockClear();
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
    unrecorded: [{ role: "explorer", count: 3, models: "sonnet 4.6 · low ×3", cost: 3.33 }],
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
    getRunMock.mockResolvedValue(payload(runs, { costs: { main, selfReview, panelDispatches: null, steps: [], models: {} } }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const panel = within(await screen.findByRole("region", { name: "Main" }));
    expect(panel.getByText("$12.34")).toBeInTheDocument();
    const lines = panel.getAllByTestId("phase-role").map((li) => li.textContent);
    expect(lines).toEqual([
      "planner ×1opus 5.5 · medium ×1$1.11",
      "implementer ×2opus 5.5 · high ×2 ($2.22)$2.22",
      "fixer ×1sonnet 4.6 ×1 (in main session)in main session1 failedrunning",
      "explorer ×3sonnet 4.6 · low ×3$3.33",
      "pair-judge ×1haiku 4.5 · low ×1$0.44",
      "main session$4.44",
    ]);
    expect(panel.getByTestId("phase-fail")).toHaveTextContent("fix-1 failed (tests)");
    // The unattributed residual is not a line of its own: it is the unrecorded lines' share.
    expect(panel.queryByText("$3.33 unattributed")).not.toBeInTheDocument();

    const sr = within(screen.getByRole("region", { name: "Self-review" }));
    expect(sr.getByText("$0.77")).toBeInTheDocument();
    // Main's view of the self-review shows the server's panel cost; the runs themselves carry none.
    expect(screen.getByTestId("main-self-review")).toHaveTextContent("· $0.77");
  });

  it("places each dispatch in the phase the server assigns it", async () => {
    const fix = { id: 1, seq: 1, role: "fixer", key: "self-review-fix-2", model: "opus", startedAt: "2026-01-01T00:00:30Z", endedAt: "2026-01-01T00:01:00Z" } as RecordDispatch;
    getRunMock.mockResolvedValue(payload(runs, { dispatches: [fix], costs: { main, selfReview, panelDispatches: null, steps: [{ dispatch: 0, stage: "flow.self-review" }], models: {} } }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    // Started during flow.plan by the clock, the step still counts toward Self-review's fix rounds.
    expect(await screen.findByTestId("main-self-review")).toHaveTextContent("fixes round 2");
  });

  it("drops the planner and main-session lines the server leaves null", async () => {
    getRunMock.mockResolvedValue(payload(runs, { costs: { main: { ...main, planner: null, main: null }, selfReview, panelDispatches: null, steps: [], models: {} } }));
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
    selfReviewCritical: 0,
    selfReviewImportant: 2,
    selfReviewMinor: 5,
    costUsd: 6.5,
    wallClockMs: 0,
    errors: 0,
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

describe("a self-review sub-run's own page", () => {
  afterEach(() => vi.useRealTimers());

  it("reads its parent's findings once per load, outside the polled payload", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const sub = "self-review-kan-16-stats-app";
    findChangesMock.mockResolvedValueOnce({ records: [{ projectKey: "p", name: CHANGE }] });
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.self-review")], { costs: { main: EMPTY_PANEL, selfReview: null, panelDispatches: null, steps: [], models: {} } }));
    render(<RunDetail project={PROJECT} change={sub} />);
    await screen.findByRole("region", { name: "Main" });
    expect(findChangesMock).toHaveBeenCalledWith(CHANGE);
    expect(listFindingsMock).toHaveBeenCalledWith("p", CHANGE);
    await act(async () => vi.advanceTimersByTime(15000));
    await act(async () => {});
    expect(getRunMock.mock.calls.length).toBeGreaterThan(1);
    expect(findChangesMock).toHaveBeenCalledTimes(1);
    expect(listFindingsMock).toHaveBeenCalledTimes(1);
  });
});



describe("the Time & cost breakdown section", () => {
  const tasks = [{ n: 13, title: "Fold the guards in-process", state: "done" }, { n: 14, title: "Drop the old guard", state: "done" }, { n: 31, title: "Price the run", state: "done" }];
  const board = { projectKey: PROJECT, name: CHANGE, state: "FINISHED", updatedAt: "2026-11-18T18:00:00Z", tasks } as unknown as StateBoardRow;
  const section = async () => {
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement")], { stateBoard: board }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const root = await screen.findByRole("region", { name: "Time & cost breakdown" });
    await act(async () => within(root).getByRole("button", { name: "Show" }).click());
    return root;
  };

  it("is collapsed on first render, with only its header and a Show toggle", async () => {
    getRunMock.mockResolvedValue(payload([stageRun(1, "flow.implement")], { stateBoard: board }));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const root = await screen.findByRole("region", { name: "Time & cost breakdown" });
    expect(within(root).getByRole("button", { name: "Show" })).toHaveAttribute("aria-expanded", "false");
    expect(within(root).queryByRole("region")).toBeNull();
  });

  it("sits at the bottom of the run page, expanded, with no button to a separate page", async () => {
    const root = await section();
    const page = screen.getByRole("region", { name: `Run detail: ${PROJECT}/${CHANGE}` });
    expect(page.lastElementChild).toBe(root);
    expect(within(root).getByRole("region", { name: "Time and cost by" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Timings and costs/ })).toBeNull();
  });

  it("draws the totals strip with its src badges", async () => {
    const root = await section();
    const totals = within(root).getByRole("region", { name: "Time & cost" });
    const labels = [...totals.querySelectorAll(".lb-fig > .lb-lbl")].map((l) => l.firstChild?.textContent);
    expect(labels).toEqual(["Wall clock", "Agent time", "Parent commands", "Idle / parent", "Cost", "Visual-verify loops"]);
    const vals = [...totals.querySelectorAll(".lb-fig-val")].map((v) => v.textContent);
    expect(vals).toEqual(["49h 21m", "30h 00m", "6h 12m", "12h 28m", "$348.51", "28%"]);
    const wall = totals.querySelector(".lb-fig .src");
    expect(wall).toHaveTextContent("derived");
    expect(wall).toHaveAttribute("title", "First stage begin to last stage end (now while a stage is open).");
    expect(within(totals).getByText("183 dispatches · 2 unpriced")).toBeInTheDocument();
  });

  it("regroups the breakdown table by the chosen chip", async () => {
    const panel = within(await section()).getByRole("region", { name: "Time and cost by" });
    const labels = () => within(panel).getAllByRole("row").slice(1).map((r) => r.querySelector("td")?.textContent);
    expect(labels()).toEqual(["planned implementer", "parent commands", "idle / parent", "Total"]);
    await act(async () => within(panel).getByRole("button", { name: "Repo" }).click());
    expect(labels()).toEqual(["gymie-frontend", "parent commands", "idle / parent", "Total"]);
  });

  it("lists every data-quality gap and the run's counts", async () => {
    const root = await section();
    const dq = within(root).getByRole("region", { name: "Data quality" });
    expect(within(dq).getByText("dispatch rows with no tokens — reason stated")).toBeInTheDocument();
    expect(within(dq).getByText("unreconciled cost")).toBeInTheDocument();
    expect(within(dq).queryByText("unreadable openers")).toBeNull();
    const counts = within(root).getByRole("region", { name: "Counts" });
    expect([...counts.querySelectorAll(".lb-fig-val")].map((v) => v.textContent)).toEqual(["13 · 3", "9 → 0", "2 · 11 · 19", "0 · 5 · 15"]);
  });

  it("lists each task's cost, its title beneath, and each verify round's", async () => {
    const root = await section();
    const panel = within(root).getByRole("region", { name: "Cost per task" });
    expect(within(panel).getByText("2 tasks")).toBeInTheDocument();
    const rows = within(panel).getAllByRole("row").slice(1).map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent));
    expect(rows).toEqual([
      ["Task 31Price the run", "1h 00m", "$9.88"],
      ["Task 13Fold the guards in-process", "0h 30m", "$3.68"],
    ]);
    const rounds = within(root).getByRole("region", { name: "Cost per verify round" });
    expect(within(rounds).getByText("2 rounds")).toBeInTheDocument();
    const cells = within(rounds).getAllByRole("row").slice(1).map((r) => [...r.querySelectorAll("td")].map((c) => c.textContent));
    expect(cells).toEqual([
      ["verify", "verify", "—", "1h 30m", "$6.20"],
      ["1", "visual-verify-fix-1-rest", "9", "2h 00m", "$13.95"],
    ]);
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
      subagents: [{ role: "implementer", key: "task-1-implementer", model: "opus", startedAt: "2026-01-01T00:05:00Z" }],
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
    const openDispatch = { id: 1, seq: 1, role: "implementer", key: "task-2-implementer", taskId: "2", model: "opus", startedAt: "2026-01-01T00:01:00Z" } as RecordDispatch;
    getRunMock.mockResolvedValue(
      payload([stageRun(1, "flow.implement", { endedAt: undefined })], {
        stateBoard: finishedBoard,
        dispatches: [openDispatch],
        costs: { main: EMPTY_PANEL, selfReview: EMPTY_PANEL, panelDispatches: null, steps: [{ dispatch: 0, stage: "flow.implement" }], models: {} },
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

  it("treats a self-review sub-run FINISHED change as done even if stage runs, currentStage, or subagents appear open", async () => {
    const sub = "self-review-kan-16-stats-app";
    findChangesMock.mockResolvedValueOnce({ records: [{ projectKey: "p", name: CHANGE }] });
    const finishedBoard = {
      projectKey: PROJECT,
      name: sub,
      state: "FINISHED",
      updatedAt: "2026-01-01T00:10:00Z",
      currentStage: "flow.self-review",
      tasks: [{ n: 1, title: "Fix one", state: "done" }],
      subagents: [{ role: "fixer", key: "self-review-fix-1", model: "opus", startedAt: "2026-01-01T00:05:00Z" }],
    } as unknown as StateBoardRow;
    getRunMock.mockResolvedValue(
      payload([stageRun(1, "flow.self-review", { endedAt: undefined })], {
        stateBoard: finishedBoard,
        costs: { main: EMPTY_PANEL, selfReview: null, panelDispatches: null, steps: [], models: {} },
      }),
    );
    render(<RunDetail project={PROJECT} change={sub} />);

    const main = await screen.findByRole("region", { name: "Main" });
    expect(within(main).getByTestId("main-now")).toHaveTextContent("Now: Done");
    expect(within(main).getByText(/· done ·/)).toBeInTheDocument();
    expect(within(main).queryByText(/· running ·/)).not.toBeInTheDocument();
    expect(within(main).getByTestId("main-progress")).not.toHaveTextContent("●");
    expect(screen.queryByRole("region", { name: "Agents" })).not.toBeInTheDocument();
  });
  it("requestLook marks by state and outcome", () => {
    const t = { n: 1, title: "t" };
    expect(requestLook({ ...t, state: "in progress" })).toEqual({ cls: "current", mark: "●" });
    expect(requestLook({ ...t, state: "pending" })).toEqual({ cls: "queued", mark: "○" });
    expect(requestLook({ ...t, state: "done", outcome: "dropped" })).toEqual({ cls: "dropped", mark: "–" });
    expect(requestLook({ ...t, state: "done" })).toEqual({ cls: "landed", mark: "✓" });
  });
  it("doneOf counts done tasks", () => expect(doneOf([{ n: 1, title: "a", state: "done" }, { n: 2, title: "b", state: "pending" }])).toBe("1/2"));
  it("uniqueKeys suffixes only repeats", () => {
    const keys = uniqueKeys(["1", "2", "1", "1"]);
    expect(new Set(keys).size).toBe(4);
    expect(keys.slice(0, 2)).toEqual(["1", "2"]);
  });
});
