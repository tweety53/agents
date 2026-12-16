// @vitest-environment jsdom
// RunDetail opens one change on its own dashboard of stage runs
// (the stats-views requirement "One change opens on its own
// dashboard"). These tests cover the route's own non-negotiable rules:
// every stage run is shown attributed to its command, an unmeasured
// metric on an otherwise-measured run reads as unavailable rather than
// zero, an open run (no endedAt) reads as still running rather than
// zero-length, and the header totals come from the server's own
// cost-per-change aggregate -- never from summing the (possibly partial)
// page of stage runs the interface holds.
import { act, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  type CostPerChangeRow,
  type ListStageRunsResponse,
  type PlanTask,
  type StageRunDTO,
  type StatsResponse,
} from "../api";
import { RunDetail, residualCosts, unrecordedRole, closeOpen, plannerLine, panelBucketDispatches, barWidth, requestCosts, topCosts, latestTasks, groupByStage, roleGroups, doneOf, requestLook, uniqueKeys, workStatus } from "./RunDetail";

const { listStageRunsMock, fetchStatsViewMock, listStagesMock, listFindingsMock, runRecordMock, findChangesMock, decisionsMock, fetchRolesMock, changeStepsMock } = vi.hoisted(() => ({
  fetchRolesMock: vi.fn((): Promise<unknown[]> => Promise.reject(new Error("no roles"))),
  decisionsMock: vi.fn((_project: string, _change: string) => Promise.resolve([] as unknown[])),
  changeStepsMock: vi.fn((_project: string, _change: string) => Promise.resolve({ projectKey: "", name: "", state: "", interactive: false, steps: [] as unknown[] })),
  listStageRunsMock: vi.fn(),
  findChangesMock: vi.fn((_name: string) => Promise.resolve({ records: [] as unknown[] })),
  runRecordMock: vi.fn((_project: string, _change: string) => Promise.resolve({ dispatches: [] as unknown[] })),
  listFindingsMock: vi.fn((_project: string, _change: string) => Promise.resolve([] as unknown[])),
  fetchStatsViewMock: vi.fn(),
  listStagesMock: vi.fn(() => Promise.resolve({ stages: ["flow.plan", "flow.implement", "flow.review", "flow.verify"] })),
}));

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api")>();
  return { ...actual, listStageRuns: listStageRunsMock, fetchStatsView: fetchStatsViewMock, listStages: listStagesMock, listSelfReviewFindings: listFindingsMock, getRunRecord: runRecordMock, findChanges: findChangesMock, getDecisions: decisionsMock, fetchRoles: fetchRolesMock, getChangeSteps: changeStepsMock };
});

function stageRunsResponse(stageRuns: StageRunDTO[], total?: number): ListStageRunsResponse {
  return { total: total ?? stageRuns.length, stageRuns };
}

function aggregateEnvelope(rows: CostPerChangeRow[]): StatsResponse<CostPerChangeRow[]> {
  return {
    view: "cost-per-change",
    from: "2020-01-01T00:00:00Z",
    to: "2026-01-01T00:00:00Z",
    boundaryConvention: "a stage run is attributed to the period containing its start instant",
    recorded: true,
    // Unanticipated edit, task 5: StatsResponse gained a required
    // `unmeasured` field (the third arm of the absence distinction), and
    // this fixture predates it. This route always requests an
    // already-recorded period, so `false` is the correct fixture value,
    // not merely a compiling one -- mechanical addition, no logic change.
    unmeasured: false,
    rows,
  };
}

const PROJECT = "kan-16-stats-app";
const CHANGE = "kan-16-stats-app";

beforeEach(() => {
  listStageRunsMock.mockReset();
  fetchStatsViewMock.mockReset();
});

describe("a change with runs across several commands", () => {
  it("lists every stage run, each attributed to the command it ran under", async () => {
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        {
          stageRunId: 1,
          harness: "claude-code",
          command: "/flow",
          stage: "1. Brainstorming",
          attempt: 1,
          startedAt: "2026-01-01T00:00:00Z",
          endedAt: "2026-01-01T00:10:00Z",
          outcome: "committed",
          metrics: { cost_usd: 1.1 },
        },
        {
          stageRunId: 2,
          harness: "claude-code",
          command: "/flow",
          stage: "SDD + TDD per task",
          attempt: 1,
          startedAt: "2026-01-01T00:10:00Z",
          endedAt: "2026-01-01T00:30:00Z",
          outcome: "committed",
          metrics: { cost_usd: 2.2 },
        },
      ]),
    );
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    // No sessionId: both runs group under their command, as one session.
    expect(await screen.findByRole("row", { name: /^Session 1 · Other/ })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "1. Brainstorming" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "SDD + TDD per task" })).toBeInTheDocument();
  });
});

describe("a stage run that recorded no token metrics", () => {
  it("shows the duration and reads its token and currency figures as unavailable, not zero", async () => {
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        {
          stageRunId: 3,
          harness: "claude-code",
          command: "/flow",
          stage: "SDD + TDD per task",
          attempt: 1,
          startedAt: "2026-01-01T00:00:00Z",
          endedAt: "2026-01-01T00:05:00Z",
          outcome: "committed",
          metrics: {}, // wall-clock time is derivable from started/endedAt, but no metrics bag at all
        },
      ]),
    );
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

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
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        {
          stageRunId: 4,
          harness: "claude-code",
          command: "/flow",
          stage: "SDD + TDD per task",
          attempt: 1,
          startedAt: "2026-01-01T00:00:00Z",
          outcome: undefined,
          metrics: {},
        },
      ]),
    );
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const stageRuns = within(await screen.findByRole("region", { name: "Stage runs" }));
    const row = (await stageRuns.findByRole("cell", { name: "SDD + TDD per task" })).closest("tr") as HTMLElement;
    expect(within(row).getByTestId("run-open")).toHaveTextContent(/^running$/);
    expect(within(row).queryByText("0m")).not.toBeInTheDocument();
  });
});

describe("a change with more stage runs than one page holds", () => {
  it("shows the header totals from the server's aggregate rather than from the fetched page of stage runs", async () => {
    // Only two stage runs come back (a short page), but the change really
    // has far more, and the aggregate row already reflects the true total
    // cost -- $99.99 across 50 runs -- while summing just the two returned
    // rows' own cost_usd (1 + 1 = 2) would silently under-report it.
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse(
        [
          {
            stageRunId: 5,
            harness: "claude-code",
            command: "/flow",
            stage: "SDD + TDD per task",
            attempt: 1,
            startedAt: "2026-01-01T00:00:00Z",
            endedAt: "2026-01-01T00:05:00Z",
            outcome: "committed",
            metrics: { cost_usd: 1 },
          },
          {
            stageRunId: 6,
            harness: "claude-code",
            command: "/flow",
            stage: "SDD + TDD per task",
            attempt: 2,
            startedAt: "2026-01-01T00:05:00Z",
            endedAt: "2026-01-01T00:10:00Z",
            outcome: "committed",
            metrics: { cost_usd: 1 },
          },
        ],
        50,
      ),
    );
    fetchStatsViewMock.mockResolvedValue(
      aggregateEnvelope([
        {
          projectKey: PROJECT,
          changeName: CHANGE,
          command: "/flow",
          stage: "SDD + TDD per task",
          runCount: 50,
          measuredRuns: 50,
          totalTokensInput: 500000,
          meanTokensInput: 10000,
          totalCostUsd: 99.99,
          totalDurationMs: 12345678,
          mainTokens: 400000,
          sidechainTokens: 100000,
        },
      ]),
    );

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const totalCost = await screen.findByRole("group", { name: "Total cost" });
    expect(within(totalCost).getByText("$99.99")).toBeInTheDocument();
    expect(within(totalCost).queryByText("$2.00")).not.toBeInTheDocument();
    expect(screen.queryByRole("group", { name: "Now running" })).not.toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Run totals" })).getByRole("group", { name: "Active time" })).toBeInTheDocument();
  });
});

describe("the reworked run view (kan-1048)", () => {
  const NOW = new Date("2026-01-01T03:00:00Z");
  const run = (id: number, stage: string, start: string, end: string | undefined, extra: Partial<StageRunDTO> = {}): StageRunDTO => ({
    stageRunId: id,
    harness: "claude-code",
    command: "/flow",
    stage,
    attempt: 1,
    startedAt: start,
    endedAt: end,
    outcome: end ? "completed" : undefined,
    metrics: {},
    ...extra,
  });
  const planning = [
    run(1, "flow.plan", "2026-01-01T00:00:00Z", "2026-01-01T00:10:00Z", { sessionId: "s-a", metrics: { cost_usd: 1, effort: "medium", models: { "claude-opus-4-7": {} }, tokens: { main: { input: 50000, cache_read: 1000000, cache_creation: 200000 } } } }),
    run(2, "flow.plan", "2026-01-01T00:10:00Z", "2026-01-01T00:40:00Z", { sessionId: "s-a", metrics: { cost_usd: 2, models: { "claude-opus-4-7": {} } } }),
  ];
  const implementation = [
    run(3, "flow.implement", "2026-01-01T01:00:00Z", "2026-01-01T01:30:00Z", { sessionId: "s-b", outcome: "failed", metrics: { cost_usd: 3, effort: "high", models: { "claude-opus-4-7": {} }, dispatches: { "agent-2": { description: "task-2-implementer board card wiring", model: "claude-opus-5-5" } } } }),
    run(4, "flow.implement", "2026-01-01T02:00:00Z", undefined, {
      sessionId: "s-b",
      metrics: {
        cost_usd: 0.5,
        effort: "high",
        models: { "claude-opus-4-7": {}, "claude-sonnet-4-6": {} },
        dispatches: { "agent-1": { description: "Task 4/11", model: "claude-sonnet-4-6", cost_usd: 0.25, signals: { served_efforts: { low: 1, medium: 3 } } } },
      },
    }),
  ];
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
    subagents: [
      { role: "implementer", taskId: "2", key: "task-2-implementer", model: "opus", modelVersion: "claude-opus-5-5", effort: "high", startedAt: "2026-01-01T02:50:00Z" },
      { role: "implementer", taskId: "3", key: "task-3-implementer", model: "opus", startedAt: "2026-01-01T02:55:00Z", inline: true },
    ],
  };

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"], now: NOW });
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, ...implementation]));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(
        view === "state-board"
          ? { ...aggregateEnvelope([]), view, rows: [boardRow] }
          : aggregateEnvelope([
              {
                projectKey: PROJECT,
                changeName: CHANGE,
                command: "/flow",
                stage: "flow.implement",
                runCount: 4,
                measuredRuns: 3,
                totalTokensInput: 1250000,
                meanTokensInput: 1,
                totalCostUsd: 6.5,
                totalDurationMs: 1,
                mainTokens: 1,
                sidechainTokens: 1,
              },
            ]),
      ),
    );
  });
  afterEach(() => {
    vi.useRealTimers();
  });
  it("run detail stops refreshing a finished change", async () => {
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"], now: NOW });
    const done = { ...boardRow, state: "FINISHED", subagents: [] };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [done] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await act(async () => {});
    await act(async () => {});
    const runs = listStageRunsMock.mock.calls.length;
    const records = runRecordMock.mock.calls.length;
    const finds = findChangesMock.mock.calls.length;
    await act(async () => vi.advanceTimersByTime(15000));
    expect(listStageRunsMock.mock.calls.length).toBe(runs);
    expect(runRecordMock.mock.calls.length).toBe(records);
    expect(findChangesMock.mock.calls.length).toBe(finds);
  });


  it("the Tasks panel shows the latest rows and a toggle expands it to the whole plan", async () => {
    const plan = Array.from({ length: 12 }, (_, i) => ({ n: i + 1, title: `Step ${i + 1}`, state: i < 9 ? "done" : i === 9 ? "in progress" : "pending" }));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [{ ...boardRow, tasks: plan }] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Tasks" });
    expect(within(panel).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["✔ 6. Step 6", "✔ 7. Step 7", "✔ 8. Step 8", "✔ 9. Step 9", "● 10. Step 10"]);
    const toggle = within(panel).getByRole("button", { name: "Show all 12" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await act(async () => toggle.click());
    expect(within(panel).getAllByRole("listitem")).toHaveLength(12);
    expect(within(panel).getByRole("button", { name: "Show latest" })).toHaveAttribute("aria-expanded", "true");
  });

  it("run detail still shows its stage runs when the board row fails to load", async () => {
    fetchStatsViewMock.mockImplementation((view: string) =>
      view === "state-board" ? Promise.reject(new Error("board down")) : Promise.resolve(aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    expect((await screen.findAllByRole("cell", { name: "Planning the change" })).length).toBeGreaterThan(0);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

});

describe("the run view stays live", () => {
  afterEach(() => vi.useRealTimers());

  it("refetches every five seconds and shows a stage run that appears", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const run = (id: number, stage: string): StageRunDTO => ({
      stageRunId: id,
      harness: "claude-code",
      command: "/flow",
      stage,
      attempt: 1,
      startedAt: "2026-01-01T00:00:00Z",
      metrics: {},
    });
    listStageRunsMock.mockResolvedValue(stageRunsResponse([run(1, "SDD + TDD per task")]));
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await screen.findAllByRole("cell", { name: "SDD + TDD per task" });

    listStageRunsMock.mockResolvedValue(stageRunsResponse([run(1, "SDD + TDD per task"), run(2, "Review panel")]));
    await vi.advanceTimersByTimeAsync(5000);

    await screen.findAllByRole("cell", { name: "Review panel" });
    expect(screen.getAllByRole("cell", { name: "SDD + TDD per task" }).length).toBeGreaterThan(0);
  });
});

describe("plannerLine", () => {
  const plan: StageRunDTO = {
    stageRunId: 1,
    harness: "claude-code",
    command: "/flow",
    stage: "flow.plan",
    attempt: 1,
    startedAt: "2026-01-01T00:00:00Z",
    endedAt: "2026-01-01T00:10:00Z",
    metrics: { cost_usd: 4, effort: "medium", models: { "claude-opus-5-5": { tokens: { main: { output: 1 } } } }, dispatches: { explorer: { cost_usd: 1.5 } } },
  };

  it("is flow.plan's main-session share, on the main thread's model and effort", () => {
    expect(plannerLine([plan], [])).toEqual({ count: 1, models: "opus 5.5 · medium ×1", cost: 2.5, running: false });
  });

  it("is absent for another command, another stage, or a recorded planner dispatch", () => {
    expect(plannerLine([{ ...plan, command: "/flow-interactive" }], [])).toBeNull();
    expect(plannerLine([{ ...plan, stage: "flow.implement" }], [])).toBeNull();
    expect(plannerLine([plan], [{ role: "planner" } as Parameters<typeof plannerLine>[1][number]])).toBeNull();
  });
});

describe("residualCosts", () => {
  const run = (id: number, hdr: number | null, bucket: Record<string, number>): StageRunDTO => ({
    stageRunId: id, harness: "claude", command: "/flow", stage: "flow.review", attempt: 1, startedAt: "2026-11-18T10:00:00Z",
    metrics: { ...(hdr === null ? {} : { cost_usd: hdr }), dispatches: Object.fromEntries(Object.entries(bucket).map(([k, v]) => [k, { cost_usd: v }])) },
  });
  it("leaves the buckets of a run with no measured header out of the main session's share", () => {
    const costs = new Map([["a", 3], ["b", 100]]);
    // Run 1 measured $10 with agent a's $3 inside it; run 2 has no header and holds agent b's $100.
    const r = residualCosts([run(1, 10, { a: 3 }), run(2, null, { b: 100 })], [], costs);
    expect(r.main).toBe(7);
  });
  it("counts an unrecorded agent whose usage spans several runs once, at its total cost", () => {
    // Agent a's $3 is split $1 + $2 across two runs; costs holds its total.
    const r = residualCosts([run(1, 10, { a: 1 }), run(2, 10, { a: 2 })], [], new Map([["a", 3]]));
    expect(r.unrecorded).toEqual([{ role: "other", count: 1, cost: 3, models: "unknown ×1" }]);
  });
});

describe("unrecordedRole", () => {
  it("names the role, never the description", () => {
    expect(unrecordedRole("fix-visual-4 remaining frame copy and TF3")).toBe("fixer");
    expect(unrecordedRole("rebaseline-2 CC11 CC12")).toBe("fixer");
    expect(unrecordedRole("runner-4 re-run visual list after rebaseline")).toBe("runner");
    expect(unrecordedRole("live check re-run scenario 2 on fresh build")).toBe("live-check");
    expect(unrecordedRole("gated-status-sweep old findings F1-F48")).toBe("other");
    expect(unrecordedRole("Explore frontend screens")).toBe("explorer");
    expect(unrecordedRole("pipeline-fix-98 fix-r1 stale citations")).toBe("pipeline-fix");
    expect(unrecordedRole("pipeline-fix-98 review-r1")).toBe("pipeline-fix");
    expect(unrecordedRole("Frontend runner gap table", "Explore")).toBe("explorer");
    expect(unrecordedRole("panel-1-primary review r26")).toBe("panel-reviewer");
    expect(unrecordedRole("panel-1-failure-modes review r27")).toBe("panel-reviewer");
    expect(unrecordedRole("panel-2-primary rerun r26")).toBe("panel-rerun");
    expect(unrecordedRole("panel-2-mutation re-run r27")).toBe("panel-rerun");
    expect(unrecordedRole("operator-3 request 28")).toBe("operator-asked");
    expect(unrecordedRole("designer-2 draw empty state")).toBe("designer");
    expect(unrecordedRole("visual-verify-1 screenshots")).toBe("visual-verifier");
    expect(unrecordedRole("self-review-kan-1-pass")).toBe("self-review-pass");
  });
});

describe("closeOpen", () => {
  it("ends the entries that are still open and keeps the ended ones", () => {
    const r = closeOpen([{ endedAt: "t1" }, {}], "t2");
    expect(r.map((x) => x.endedAt)).toEqual(["t1", "t2"]);
  });
});

describe("residualCosts models", () => {
  it("labels an agent with no dispatch row by its model version, as a recorded row is", () => {
    const run: StageRunDTO = {
      stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.review", attempt: 1, startedAt: "2026-11-18T10:00:00Z",
      metrics: { cost_usd: 1, dispatches: { a: { cost_usd: 1, description: "runner-4 x", model: "haiku", modelVersion: "claude-haiku-5-5", agent_type: "flow-medium" } } },
    };
    const r = residualCosts([run], [], new Map([["a", 1]]));
    expect(r.unrecorded[0].models).toBe("haiku 5.5 · medium ×1");
  });
});

describe("panelBucketDispatches", () => {
  const run = (buckets: Record<string, unknown>): StageRunDTO => ({
    stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.review", attempt: 1, startedAt: "2026-01-01T01:00:00Z", metrics: { dispatches: buckets },
  });
  it("turns unclaimed panel buckets into reviewer rows keyed by their panel word, ordered by round", () => {
    const rows = panelBucketDispatches(
      [run({
        b: { description: "panel-1-test-sanity rerun", model: "sonnet", agent_type: "flow-low" },
        a: { description: "panel-0-primary review", model: "opus", agent_type: "flow-high" },
        c: { description: "panel-0-x review", model: "opus", agent_type: "flow-high" },
        d: { description: "fix-visual-4 something", model: "opus" },
        e: { description: "panel-2-Bad review", model: "opus" },
        f: { description: "panel-0-explore review", model: "opus" },
      })],
      [{ id: 1, agentId: "c", role: "reviewer", key: "panel-0-x", model: "opus", startedAt: "2026-01-01T01:00:00Z" }],
    );
    expect(rows.map((r) => [r.key, r.role, r.model, r.effort])).toEqual([
      ["panel-0-primary", "reviewer", "opus", "high"],
      ["panel-0-explore", "reviewer", "opus", undefined],
      ["panel-1-test-sanity", "reviewer", "sonnet", "low"],
    ]);
    expect(rows.every((r) => r.id < 0)).toBe(true);
    expect(Date.parse(rows[2].startedAt)).toBeGreaterThan(Date.parse(rows[0].startedAt));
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
