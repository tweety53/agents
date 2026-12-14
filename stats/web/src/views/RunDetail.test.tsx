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
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  VIEW_NAMES,
  type CostPerChangeRow,
  type ListStageRunsResponse,
  type StageRunDTO,
  type StatsResponse,
} from "../api";
import { RunDetail, residualCosts, unrecordedRole, closeOpen, policyEffort, versionResolver, headlessRoles, mergeUnrecorded, plannerLine, panelBucketDispatches } from "./RunDetail";

const { listStageRunsMock, fetchStatsViewMock, listStagesMock, listFindingsMock, runRecordMock, findChangesMock, decisionsMock, fetchRolesMock, changeStepsMock } = vi.hoisted(() => ({
  fetchRolesMock: vi.fn((): Promise<unknown[]> => Promise.reject(new Error("no roles"))),
  decisionsMock: vi.fn((_project: string, _change: string) => Promise.resolve([] as unknown[])),
  changeStepsMock: vi.fn((_project: string, _change: string) => Promise.resolve({ projectKey: "", name: "", state: "", interactive: false, steps: [] as unknown[] })),
  listStageRunsMock: vi.fn(),
  findChangesMock: vi.fn((_name: string) => Promise.resolve({ records: [] as unknown[] })),
  runRecordMock: vi.fn((_project: string, _change: string) => Promise.resolve({ dispatches: [] as unknown[] })),
  listFindingsMock: vi.fn((_project: string, _change: string) => Promise.resolve([] as unknown[])),
  fetchStatsViewMock: vi.fn(),
  listStagesMock: vi.fn(() => Promise.resolve({ stages: ["flow.kickoff", "flow.brainstorm", "flow.decide", "flow.sdd-tdd", "flow.review-panel", "flow.verify"] })),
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

/** The Stage runs panel's table, every run shown. */
async function stageRunsTable(): Promise<HTMLElement> {
  const panel = await screen.findByRole("region", { name: "Stage runs" });
  const all = within(panel).queryByRole("button", { name: /^Show all/ });
  if (all) await userEvent.click(all);
  return within(panel).getByRole("table");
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
  });

  it("sums the aggregate across every command/stage row of the change", async () => {
    // The request sends both "project" and "change" (useRunDetail.ts), so
    // a real server never returns a row for another change here -- this
    // mock reflects exactly that scoped response, not a wider one filtered
    // down client-side (task 25, step 2: the client-side changeName filter
    // that used to do this was a no-op the moment the request started
    // sending "change" server-side, and a mock returning rows the server
    // could not is what made that dead filter look necessary).
    listStageRunsMock.mockResolvedValue(stageRunsResponse([]));
    fetchStatsViewMock.mockResolvedValue(
      aggregateEnvelope([
        {
          projectKey: PROJECT,
          changeName: CHANGE,
          command: "/flow",
          stage: "1. Brainstorming",
          runCount: 1,
          measuredRuns: 1,
          totalTokensInput: 1000,
          meanTokensInput: 1000,
          totalCostUsd: 1.5,
          totalDurationMs: 60000,
          mainTokens: 900,
          sidechainTokens: 100,
        },
        {
          projectKey: PROJECT,
          changeName: CHANGE,
          command: "/flow",
          stage: "SDD + TDD per task",
          runCount: 2,
          measuredRuns: 2,
          totalTokensInput: 2000,
          meanTokensInput: 1000,
          totalCostUsd: 2.5,
          totalDurationMs: 120000,
          mainTokens: 1800,
          sidechainTokens: 200,
        },
      ]),
    );

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    // 1.5 + 2.5 = 4.0.
    expect(await screen.findByText("$4.00")).toBeInTheDocument();
  });

  it("still reads the header totals from the server's aggregate after the panel recomposition (task 20)", async () => {
    // Same shape as the test above, but this one pins down *where* the
    // number lives post-recomposition: inside the "Total cost" stat
    // panel specifically, not merely somewhere on the page -- so a later
    // change that re-introduces summing the stage-run page (this file's
    // own regression) would fail here even if some other panel happened
    // to also show "$99.99" by coincidence.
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

    const totalCostPanel = await screen.findByRole("group", { name: "Total cost" });
    expect(await within(totalCostPanel).findByText("$99.99")).toBeInTheDocument();
    expect(within(totalCostPanel).queryByText("$1.00")).not.toBeInTheDocument();
  });
});

describe("a change whose stage runs exceed one fetched page (task 25, step 4)", () => {
  // Task 20 filters the fetched stage-run page against each run's models
  // keys in the browser. Where a change's stage runs exceed one page, that
  // filter (or even the plain unfiltered table) shows only the runs
  // within the page fetched, with nothing saying so -- so a change with
  // far more runs than fit in one page can display a handful with no
  // indication the list is not complete. This must not happen silently.
  it("states the shortfall when the server's total exceeds the runs it hands out", async () => {
    // The first page carries one run; the next comes back empty, so the list stays short of the total.
    listStageRunsMock.mockImplementation((q?: { offset?: number }) =>
      Promise.resolve(
      stageRunsResponse(
        (q?.offset ?? 0) > 0 ? [] : [
          {
            stageRunId: 20,
            harness: "claude-code",
            command: "/flow",
            stage: "SDD + TDD per task",
            attempt: 1,
            startedAt: "2026-01-01T00:00:00Z",
            endedAt: "2026-01-01T00:05:00Z",
            outcome: "committed",
            metrics: {},
          },
        ],
        500, // the change really has 500 stage runs; only one came back
      ),
      ),
    );
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    expect(await screen.findByText(/showing 1 of 500 stage runs/i)).toBeInTheDocument();
  });

  it("states no shortfall when every stage run of the change was fetched", async () => {
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        {
          stageRunId: 21,
          harness: "claude-code",
          command: "/flow",
          stage: "SDD + TDD per task",
          attempt: 1,
          startedAt: "2026-01-01T00:00:00Z",
          endedAt: "2026-01-01T00:05:00Z",
          outcome: "committed",
          metrics: {},
        },
      ]),
    );
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    await screen.findByRole("cell", { name: "SDD + TDD per task" });
    expect(screen.queryByText(/showing .* of .* stage runs/i)).not.toBeInTheDocument();
  });
});

// Task 2 (kan-183): the header names the project by its display name, but
// the route itself -- section aria-label and useRunDetail's request -- is
// keyed by the full project key, which is not this task's to shorten.
describe("the header names the project by its display name (kan-183)", () => {
  const HASHED_PROJECT = "agents-a740d89c";

  it("shows the display name, not the raw key, while the section identity keeps the full key", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([]));
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={HASHED_PROJECT} change={CHANGE} />);

    await screen.findByRole("heading", { name: CHANGE });
    expect(screen.getByText(/^Project agents/)).toBeInTheDocument();
    expect(screen.queryByText(new RegExp(`Project ${HASHED_PROJECT}`))).not.toBeInTheDocument();
  });
});

// Task 5 (kan-201): a stage run opens onto its own dispatches --
// the stats-views requirement, "A stage run opens onto its own
// dispatches". The fixture mirrors internal/harvest/attribute.go's real
// DispatchBucket shape (KAN-201's own tasks.md, task 5's header): `tokens`
// carries the dispatch's own token figures (or is absent when a dispatch's
// harvest recorded none), and `agent_type`/`description`/`model`/
// `spawn_depth` are each independently omitted -- never "" or 0 -- when no
// meta sidecar was found for that dispatch. `spawn_depth` is a *string on
// harvest.DispatchBucket itself (`json:"spawn_depth,omitempty"`,
// attribute.go), not a custom-marshalled int -- deliberately:
// jsonb_deep_add SUMS two JSON numbers at one key, so a numeric depth
// re-sent across harvest cycles would accumulate instead of replacing
// (KAN-201 panel finding F12). Every writer converts the plain int
// ReadDispatchMeta reports with strconv.Itoa at the point of
// construction (watcher.go); encoding/json's own struct handling suffices
// to write it as a JSON string, with no MarshalJSON needed (KAN-201 panel
// finding F23 removed the shadow struct and hand-written
// MarshalJSON/UnmarshalJSON this used to require) -- these fixtures carry
// the string form so they keep matching what the producer actually
// writes. "agent-1" carries
// both tokens and descriptors (the ordinary case); "agent-2" carries
// tokens but no descriptors (sidecar never found); "agent-3" carries
// descriptors but no tokens at all.
//
// Per-dispatch cost is a key store.Store.Price (pricing.go) writes
// directly -- "dispatches.<agentId>.cost_usd" -- through the identical
// rate resolution and chargeableTokens.cost arithmetic as "models.
// <model>.cost_usd", applied to that dispatch's own recorded model and
// own tokens. RunDetail.tsx reads it as-is; it is never a second,
// derived calculation (an implied average rate scaled from a model
// bucket's blended total, which is what this route used to do and which
// overstates a cache-heavy dispatch while understating an output-heavy
// one). "agent-1" alone carries both tokens and a priced cost_usd, so it
// alone gets a real cost; "agent-2" has no recorded model (so Price never
// prices it), and "agent-3" has no tokens at all -- both must read as
// unavailable, never as a fabricated 0. The fixture carries no "models"
// bucket at all, which is deliberate: it proves the dispatch row's cost
// comes from the dispatch's own "cost_usd", not from deriving one out of
// a sibling "models" bucket that, here, does not even exist.
describe("a stage run that dispatched three subagents (kan-201)", () => {
  const runWithDispatches: StageRunDTO = {
    stageRunId: 30,
    harness: "claude-code",
    command: "/flow",
    stage: "5. The review panel",
    attempt: 1,
    startedAt: "2026-01-01T00:00:00Z",
    endedAt: "2026-01-01T00:20:00Z",
    outcome: "committed",
    metrics: {
      dispatches: {
        "agent-1": {
          tokens: { main: {}, sidechain: { input: 80000, output: 16000, cache_creation: 0, cache_read: 0, thinking: 0 } },
          agent_type: "general-purpose",
          description: "Review slot A",
          model: "claude-sonnet-5",
          spawn_depth: "1",
          cost_usd: 1.6,
        },
        "agent-2": {
          tokens: { main: {}, sidechain: { input: 20000, output: 4000, cache_creation: 0, cache_read: 0, thinking: 0 } },
          // no agent_type/description/model/cost_usd -- sidecar never found
        },
        "agent-3": {
          agent_type: "general-purpose",
          description: "Review slot C",
          model: "claude-sonnet-5",
          spawn_depth: "1",
          // no "tokens" key at all, so no cost_usd either
        },
      },
    },
  };

  async function renderExpanded() {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([runWithDispatches]));
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    const user = userEvent.setup();
    // The dispatch table rides the stage run's own per-row detail toggle
    // (StageRunTable.tsx's MetricsDetail) rather than a second,
    // dispatch-specific affordance -- see that file's own header comment
    // (F3, pass 1 of this change's own review panel). The row is found by
    // its stage cell, and its toggle by scoping to that row.
    const row = within(await stageRunsTable()).getByText(/^Review slot A/).closest("tr") as HTMLElement;
    await user.click(within(row).getByRole("button"));
    return screen.getAllByTestId("dispatch-row");
  }

  it("expands a stage run into its dispatches", async () => {
    const rows = await renderExpanded();
    expect(rows).toHaveLength(3);
  });

  it("orders dispatch rows by cost descending", async () => {
    const rows = await renderExpanded();
    // "agent-1" is the only dispatch that carries a "cost_usd" -- it must
    // sort first, ahead of both dispatches with no computable cost
    // (absent sorts last, never as zero).
    expect(within(rows[0]).getByText("Review slot A")).toBeInTheDocument();
  });

  it("reads the dispatch's own cost_usd rather than deriving one", async () => {
    const rows = await renderExpanded();
    // The fixture carries no "models" bucket at all, so any value shown
    // here can only have come from "dispatches.agent-1.cost_usd" itself
    // -- there is nothing else in the metrics bag left to derive it from.
    const agent1Row = rows.find((row) => within(row).queryByText("Review slot A")) as HTMLElement;
    expect(within(agent1Row).getByText("$1.60")).toBeInTheDocument();
  });

  it("renders an unmeasured dispatch as unavailable", async () => {
    const rows = await renderExpanded();
    const noTokensRow = rows.find((row) => within(row).queryByText("Review slot C"));
    expect(noTokensRow).toBeDefined();
    // Its cost is unmeasured.
    expect(within(noTokensRow as HTMLElement).getAllByTestId("unavailable").length).toBeGreaterThanOrEqual(1);
    expect(within(noTokensRow as HTMLElement).queryByText("0")).not.toBeInTheDocument();
    expect(within(noTokensRow as HTMLElement).queryByText("$0.0000")).not.toBeInTheDocument();
  });

  it("adds no view", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([runWithDispatches]));
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    within(await stageRunsTable()).getByText(/^Review slot A/);
    // The three surviving statistics views from design.md's `stats-ui-cut`
    // (cache efficiency and runs cut by KAN-989) plus `weekly-costs`,
    // `reviewers`, `decisions`, `flow-health`, `self-review` and
    // `review-dynamics` (KAN-1046), `agent-roles` (KAN-1067) and Run costs,
    // and Role costs, `role-costs` (KAN-1130) and `daily-costs`;
    // Run costs (KAN-1132) and Confidence were deleted.
    expect(VIEW_NAMES).toHaveLength(11);
    // Per-dispatch rows appear only under an expanded stage run.
    expect(screen.queryByTestId("dispatch-row")).not.toBeInTheDocument();
  });
});

// Two stage runs sharing the same `stage` label AND the same `attempt`
// number are the ordinary case, not a contrived one: /flow records
// one stage run per task, all under the same stage label, and a first
// try on each carries the same attempt number (1). This used to require a
// toggle identifier synthesized from `startedAt`, because the dispatch
// toggles rendered as a flat list with no table-row context to tell two of
// them apart. Nested in StageRunTable's own per-row detail instead (F3,
// pass 1 of this change's own review panel), each toggle lives inside its
// own <tr>, keyed by `stageRunId` -- unique per row by construction, so
// there is no longer an identification problem to test for; what remains
// worth pinning is that expanding one row's toggle never reveals another
// row's dispatches.
describe("two stage runs sharing both stage and attempt (kan-201)", () => {
  const sharedRunA: StageRunDTO = {
    stageRunId: 40,
    harness: "claude-code",
    command: "/flow",
    stage: "SDD + TDD per task",
    attempt: 1,
    startedAt: "2026-01-01T00:00:00Z",
    endedAt: "2026-01-01T00:05:00Z",
    outcome: "committed",
    metrics: {
      dispatches: {
        "agent-a": {
          tokens: { main: { input: 10 } },
          description: "Task A dispatch",
          model: "claude-sonnet-5",
          cost_usd: 1,
        },
      },
    },
  };
  const sharedRunB: StageRunDTO = {
    stageRunId: 41,
    harness: "claude-code",
    command: "/flow",
    stage: "SDD + TDD per task",
    attempt: 1,
    startedAt: "2026-01-01T01:00:00Z",
    endedAt: "2026-01-01T01:05:00Z",
    outcome: "committed",
    metrics: {
      dispatches: {
        "agent-b": {
          tokens: { main: { input: 20 } },
          description: "Task B dispatch",
          model: "claude-sonnet-5",
          cost_usd: 2,
        },
      },
    },
  };

  it("names each run sharing a stage and attempt by its own single dispatch, in the row itself", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([sharedRunA, sharedRunB]));
    fetchStatsViewMock.mockResolvedValue(aggregateEnvelope([]));

    render(<RunDetail project={PROJECT} change={CHANGE} />);

    await stageRunsTable();
    const [rowA, rowB] = screen.getAllByRole("row").filter((r) => r.classList.contains("lb-row"));
    expect(within(rowA).getAllByRole("cell")[0]).toHaveTextContent(/^Task A dispatch$/);
    expect(within(rowB).getAllByRole("cell")[0]).toHaveTextContent(/^Task B dispatch$/);
    expect(within(rowA).queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByTestId("dispatch-row")).not.toBeInTheDocument();
  });
});

// The opened run as the approved prototype draws it (kan-1048).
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
    run(1, "flow.kickoff", "2026-01-01T00:00:00Z", "2026-01-01T00:10:00Z", { sessionId: "s-a", metrics: { cost_usd: 1, effort: "medium", models: { "claude-opus-4-7": {} }, tokens: { main: { input: 50000, cache_read: 1000000, cache_creation: 200000 } } } }),
    run(2, "flow.brainstorm", "2026-01-01T00:10:00Z", "2026-01-01T00:40:00Z", { sessionId: "s-a", metrics: { cost_usd: 2, models: { "claude-opus-4-7": {} } } }),
  ];
  const implementation = [
    run(3, "flow.sdd-tdd", "2026-01-01T01:00:00Z", "2026-01-01T01:30:00Z", { sessionId: "s-b", outcome: "failed", metrics: { cost_usd: 3, effort: "high", models: { "claude-opus-4-7": {} }, dispatches: { "agent-2": { description: "task-2-implementer board card wiring", model: "claude-opus-5-5" } } } }),
    run(4, "flow.sdd-tdd", "2026-01-01T02:00:00Z", undefined, {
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
    currentTasks: 11,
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
    currentStage: "flow.sdd-tdd",
    currentStageStartedAt: "2026-01-01T02:00:00Z",
    activity: "question",
    activityDetail: "Proceed?",
    activitySince: "2026-01-01T02:58:00Z",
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
                stage: "flow.sdd-tdd",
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

  it("run detail groups stage runs by session and phase", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const groups = (await screen.findAllByRole("row")).filter((r) => r.classList.contains("lb-group"));
    expect(groups.map((g) => g.textContent)).toEqual([
      "Session 1 · Planning00:00–00:40 · 40m · $3.00",
      "Session 2 · Implementation01:00–now · 2h 00m · $3.50",
    ]);
  });

  it("run detail shows a row's agent model and effort, else its main session's, in the Model · effort column", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const kickoff = (await screen.findAllByRole("cell", { name: "Planning the change" }))[0].closest("tr")!;
    expect(within(kickoff).getByTestId("run-model")).toHaveTextContent(/^opus 4\.7 · medium$/);
    // A single dispatch is the row itself, with its bucket's model and its most-served effort.
    const one = screen.getByRole("cell", { name: "Task 4/11" }).closest("tr")!;
    expect(within(one).getByTestId("run-model")).toHaveTextContent(/^sonnet 4\.6 · medium$/);
    expect(within(one).getByTestId("run-cost").title).toBe("agents $0.25 + main session $0.25");
  });

  it("run detail has no filter controls", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await screen.findAllByRole("cell", { name: "Planning the change" });
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("toolbar")).not.toBeInTheDocument();
  });

  it("run detail's button opens the run's timings page", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const heading = await screen.findByRole("heading", { name: CHANGE });
    await waitFor(() => expect(heading.parentElement).toHaveTextContent("Integrating"));
    const button = screen.getByRole("button", { name: "Timings and costs →" });
    expect(heading.nextElementSibling?.nextElementSibling).toBe(button);
    fireEvent.click(button);
    expect(window.location.hash).toBe(`#/run-costs/${PROJECT}/${CHANGE}`);
    window.location.hash = "";
  });

  it("run detail header and kpis", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    expect(await screen.findByRole("link", { name: "← Live state board" })).toHaveAttribute("href", "#/state-board");
    await screen.findByText("Proceed?");
    expect(screen.getByText(/^Project kan-16-stats-app · KAN-16 · updated 1m ago$/)).toBeInTheDocument();
    // The board row is read through past now, so a change updated this instant is found.
    const board = fetchStatsViewMock.mock.calls.find(([view]) => view === "state-board")!;
    expect(board[1].to.getTime()).toBeGreaterThan(NOW.getTime());
    // ...scoped to this one change server-side, never the project's whole board.
    expect(board[1].change).toBe(CHANGE);
    expect(screen.getByRole("heading", { name: CHANGE }).parentElement).toHaveTextContent("Integrating");
    const kpi = (name: string) => screen.getByRole("group", { name });
    expect(kpi("Now running")).toHaveTextContent("Implementing");
    // Both counts come from the plan it lists, never the stale stored 3/11.
    expect(kpi("Now running")).toHaveTextContent("for 1h 00m · tasks 1/3");
    expect(kpi("Now running")).toHaveTextContent("Awaiting your answer");
    expect(kpi("Total cost")).toHaveTextContent("$6.50");
    expect(kpi("Total cost")).toHaveTextContent("4 stage runs, 3 measured");
    expect(kpi("Active time")).toHaveTextContent("2h 10m");
    expect(kpi("Active time")).toHaveTextContent("wall clock 3h 00m");
    // Input counts cache reads and writes too, never just the uncached sliver.
    expect(kpi("Input tokens")).toHaveTextContent("1.25M");
    expect(kpi("Input tokens")).toHaveTextContent("cache reads 80%");
    // Running subagents name what they do and their model, version and effort; the plan lists every task.
    const subs = screen.getByRole("region", { name: "Agents" });
    expect(subs).toHaveTextContent("implementer");
    expect(subs).toHaveTextContent("opus 5.5 · high");
    expect(subs).toHaveTextContent("10m");
    // The main session leads, marked Main, on its inline task; each subagent is marked Subagent.
    const agentRows = [...subs.querySelectorAll("tbody tr")];
    expect(agentRows).toHaveLength(2);
    expect(agentRows[0]).toHaveTextContent("Mainneeds youImplementing task 3 (Run view)");
    expect(agentRows[1]).toHaveTextContent("⎿ implementerrunningtask-2-implementer board card wiringopus 5.5 · high10m");
    expect(subs.querySelector(".lb-panel-note")).toHaveTextContent("2");
    // The plan is its own Tasks card beside Main, the task being worked on marked ●.
    const tasks = screen.getByRole("region", { name: "Tasks" });
    // Plans stack in their own column, beside the agents and work panels, right under the KPI strip.
    const work = tasks.closest(".lb-work")!;
    expect(work.previousElementSibling).toHaveClass("lb-kpi-groups");
    expect(work.previousElementSibling!.previousElementSibling).toHaveAttribute("aria-label", "Run totals");
    const [left, right] = [...work.children];
    expect([...left.children].map((e) => e.getAttribute("aria-label"))).toEqual(["Agents", "Main", "Self-review"]);
    expect(right).toContainElement(tasks);
    // Narrow widths fall back to one stack: agents, Main, its tasks, Self-review, its tasks.
    expect([...left.children, ...right.children].map((e) => [e.getAttribute("aria-label"), (e as HTMLElement).style.order])).toEqual([
      ["Agents", "0"],
      ["Main", "1"],
      ["Self-review", "3"],
      ["Tasks", "2"],
      ["Cost by stage", "3"],
    ]);
    expect(within(tasks).getByText("Tasks").parentElement).toHaveTextContent(/^Tasks1\/3$/);
    expect(tasks).toHaveTextContent("✔ 1. Schema");
    expect(tasks).toHaveTextContent("● 2. Board card");
    expect(tasks).toHaveTextContent("◻ 3. Run view");
    expect(screen.queryByRole("group", { name: "Failed runs" })).not.toBeInTheDocument();
    // Main's totals in a labelled group; the self-review has none.
    const group = (name: string) => within(screen.getByRole("region", { name }));
    const main = group("Main totals");
    expect(main.getByRole("group", { name: "Fix rounds" })).toHaveTextContent("3");
    expect(main.getByRole("group", { name: "Full panel runs" })).toHaveTextContent("3of 4 panel rounds");
    expect(main.getByRole("group", { name: "Reviewer runs" })).toHaveTextContent("9");
    expect(main.getByRole("group", { name: "Findings" })).toHaveTextContent("C 1 · I 4 · M 7");
    expect(screen.queryByRole("region", { name: "Self-review totals" })).toBeNull();
    // Cost by stage: summed per stage, largest first, in plain words.
    const rail = screen.getByRole("region", { name: "Cost by stage" });
    // Retired keys fold into the slim stage that replaced them: kickoff and brainstorm are one Planning line.
    expect(within(rail).getAllByText(/^(Implementing|Planning the change)$/).map((e) => e.textContent)).toEqual(["Implementing", "Planning the change"]);
    expect(rail).toHaveTextContent("$3.50");
  });

  it("run detail shows exactly a Main and a Self-review panel, Main first, the running self-review open and summed up inside Main", async () => {
    const impl3 = { ...implementation[0], metrics: { ...(implementation[0].metrics as object), dispatches: { "agent-impl": { cost_usd: 1 } } } };
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, impl3, run(5, "flow.self-review", "2026-01-01T02:00:00Z", undefined)]));
    runRecordMock.mockResolvedValueOnce({
      dispatches: [
        { id: 1, agentId: "agent-impl", role: "implementer", taskId: "1", key: "task-1-implementer", model: "opus", startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:20:00Z", outcome: "completed" },
        { id: 2, role: "self-review", key: "self-review", model: "opus", effort: "medium", startedAt: "2026-01-01T02:00:00Z", endedAt: "2026-01-01T02:20:00Z", outcome: "completed" },
        { id: 3, role: "implementer", key: "self-review-kan-16-fix-1", model: "opus", startedAt: "2026-01-01T02:30:00Z", endedAt: "2026-01-01T02:40:00Z", outcome: "blocked", cause: "red-verify", notes: "tests never went green" },
        { id: 4, role: "implementer", key: "self-review-kan-16-fix-v2", model: "opus", effort: "low", metrics: { modelVersion: "claude-opus-5-5" }, startedAt: "2026-01-01T02:50:00Z" },
      ],
    });
    const reviewing = {
      ...boardRow,
      currentStage: "flow.self-review",
      selfReviewTasks: [
        { n: 1, title: "Fix the divider", state: "done" },
        { n: 2, title: "Fix the count", state: "pending" },
      ],
    };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [reviewing] } : aggregateEnvelope([])),
    );
    listFindingsMock.mockResolvedValueOnce([
      { id: 1, change: CHANGE, angle: "correctness", note: "Count is stale", disposition: "fixed", ref: "abc1234", recordedAt: "2026-01-01T02:21:00Z" },
    ]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Self-review" });
    // Two work panels and no others, Main always first.
    const work = screen.getAllByRole("region").filter((r) => r.classList.contains("lb-phase")).map((r) => r.getAttribute("aria-label"));
    expect(work).toEqual(["Main", "Self-review"]);
    // A running self-review starts open.
    expect(within(panel).getByRole("button", { name: "Hide" })).toHaveAttribute("aria-expanded", "true");
    expect(screen.queryByRole("region", { name: "Implementation" })).not.toBeInTheDocument();
    expect(screen.getByRole("region", { name: "Agents" })).toBeInTheDocument();
    // One line per role, never a row per dispatch: count, each model · effort's count and cost, cost, failures, running.
    const roles = await within(panel).findAllByTestId("phase-role");
    expect(roles.map((r) => r.textContent)).toEqual(["self-review ×1opus 5.5 · medium ×1 (no agent id)unattributed", "implementer ×2opus 5.5 ×1 (never ran), opus 5.5 · low ×1 (no agent id)unattributed1 failedrunning"]);
    // Each failure names its dispatch, outcome and recorded reason under its role.
    expect(within(panel).getAllByTestId("phase-fail").map((r) => r.textContent)).toEqual(["self-review-kan-16-fix-1 blocked (red-verify): tests never went green"]);
    expect(within(panel).getByTestId("self-review-summary")).toHaveTextContent(/^plan 1\/2 · findings 1 · fixes round 2$/);
    // What it does now, unmistakably: the running red-verify fixer, its time and model, and where that sits.
    expect(within(panel).getByTestId("self-review-now")).toHaveTextContent(/^Now: Verifying — red verify fix round 2 · for 10m · opus 5\.5$/);
    expect(within(panel).getByTestId("self-review-progress")).toHaveTextContent("analyze ✓ → plan ✓ → fix 1/2 ✓ → re-review ✓ → verify ● → land → file");
    // Main: everything else -- its header, Now line, progress over the main phases, summary, plan and roles.
    const main = screen.getByRole("region", { name: "Main" });
    // The summary rides the header.
    expect(main.querySelector(".lb-phase-name")).toHaveTextContent(/^Main · done · 1h 10m · \$6\.00 · tasks 1\/3$/);
    // Main alone tells the whole story: the self-review's status and summary in one line.
    expect(within(main).getByTestId("main-self-review")).toHaveTextContent(/^Self-review: running · plan 1\/2 · findings 1 · fixes round 2$/);
    expect(within(main).getByTestId("main-now")).toHaveTextContent(/^Now: Running the self-review$/);
    expect(within(main).getByTestId("main-progress")).toHaveTextContent(
      "planning ✓ → implementation ✓ → review → verification → landing → self-review ● → cleanup",
    );
    expect(within(main).getByTestId("main-summary")).toHaveTextContent(/^tasks 1\/3$/);
    // The lines add up to the header: planning's main-session share, the priced dispatch, then the rest of the main session's.
    expect(within(main).getAllByTestId("phase-role").map((r) => r.textContent)).toEqual(["planner ×2main session ×2$3.00", "implementer ×1opus ×1 ($1.00)$1.00", "main session$2.00"]);
    expect(screen.getByRole("region", { name: "Tasks" })).toHaveTextContent("● 2. Board card");
    const srTasks = screen.getByRole("region", { name: "Self-review tasks" });
    expect(srTasks).toHaveTextContent("Self-review tasks1/2");
    expect(srTasks).toHaveTextContent("✔ 1. Fix the divider");
    expect(srTasks).toHaveTextContent("◻ 2. Fix the count");
    // Findings are counted in the summary, never listed.
    expect(within(panel).queryByTestId("self-review-finding")).not.toBeInTheDocument();
    expect(listFindingsMock).toHaveBeenCalledWith(PROJECT, CHANGE);
  });

  it("run detail merges the self-review sub-run into the Self-review phase, with its costs and findings", async () => {
    const SUB = `self-review-${CHANGE}`;
    findChangesMock.mockResolvedValue({ records: [{ projectKey: "agents-tooling", name: SUB }] });
    listStageRunsMock.mockImplementation((q: { filters?: { name?: string } }) =>
      Promise.resolve(
        stageRunsResponse(
          q.filters?.name === SUB
            ? [
                run(20, "flow.self-review", "2026-01-01T02:10:00Z", "2026-01-01T02:30:00Z", { metrics: { cost_usd: 2, dispatches: { "agent-plan": { cost_usd: 1.5 } } } }),
                run(21, "flow.self-review", "2026-01-01T02:31:00Z", undefined, { metrics: { cost_usd: 0.5 } }),
              ]
            : [...planning, run(5, "flow.self-review", "2026-01-01T02:00:00Z", undefined)],
        ),
      ),
    );
    runRecordMock.mockImplementation((_p: string, name: string) =>
      Promise.resolve({
        dispatches:
          name === SUB
            ? [
                { id: 7, agentId: "agent-plan", role: "planner", key: `${SUB}-plan`, model: "opus", startedAt: "2026-01-01T02:10:00Z", endedAt: "2026-01-01T02:29:00Z", outcome: "completed" },
                { id: 8, agentId: "agent-fix", role: "implementer", key: `${SUB}-fix-g1`, model: "opus", startedAt: "2026-01-01T02:31:00Z" },
              ]
            : [],
        headless: name === SUB ? [] : [{ role: "pair-judge", model: "sonnet", effort: "low", costUSD: 0.25, durationMS: 1000, recordedAt: "2026-01-01T00:05:00Z" }],
      }),
    );
    listFindingsMock.mockImplementation((_p: string, name: string) =>
      Promise.resolve(name === SUB ? [{ id: 9, change: SUB, angle: "tooling", note: "Guard too strict", disposition: "fixed", ref: "def5678", recordedAt: "2026-01-01T02:40:00Z" }] : []),
    );
    const reviewing = { ...boardRow, currentStage: "flow.self-review", selfReviewTasks: [{ n: 1, title: "Fix the guard", state: "pending" }] };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(
        view === "state-board"
          ? { ...aggregateEnvelope([]), view, rows: [reviewing] }
          : aggregateEnvelope([
              { projectKey: PROJECT, changeName: CHANGE, command: "/flow", stage: "flow.kickoff", runCount: 3, measuredRuns: 2, totalTokensInput: 1, meanTokensInput: 1, totalCostUsd: 3, totalDurationMs: 1, mainTokens: 1, sidechainTokens: 1 },
            ]),
      ),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Self-review" });
    const roles = await within(panel).findAllByTestId("phase-role");
    expect(roles.map((r) => r.textContent)).toEqual(["planner ×1opus ×1 ($1.50)$1.50", "implementer ×1opus ×1 (—)—running", "main session$1.00"]);
    // Every cost counted once: Total = Main + Self-review, and each panel's lines add up to its header -- the change's headless calls in Main's.
    const usd = (el: Element | null) => Number((el?.textContent ?? "").replace(/[^\d.]/g, ""));
    const main = screen.getByRole("region", { name: "Main" });
    const lines = (p: HTMLElement) => within(p).getAllByTestId("phase-role").reduce((a, r) => a + usd(r.querySelector(".lb-num")), 0);
    await waitFor(() => expect(usd(main.querySelector(".lb-phase-cost"))).toBe(3.25));
    expect(lines(main)).toBeCloseTo(3.25, 9);
    expect(lines(panel)).toBeCloseTo(usd(panel.querySelector(".lb-phase-cost")), 9);
    const total = screen.getByRole("group", { name: "Total cost" });
    expect(usd(total.querySelector(".lb-kpi-val"))).toBeCloseTo(usd(main.querySelector(".lb-phase-cost")) + usd(panel.querySelector(".lb-phase-cost")), 9);
    expect(total).toHaveTextContent("incl. self-review sub-run $2.50");
    // The phase sums the change's own self-review run (unmeasured) with the sub-run's two.
    expect(panel.querySelector(".lb-phase-cost")).toHaveTextContent("$2.50");
    // A group fixer runs: the first unticked task is the one in progress.
    expect(screen.getByRole("region", { name: "Self-review tasks" })).toHaveTextContent("● 1. Fix the guard");
    expect(within(panel).getByTestId("self-review-now")).toHaveTextContent('Now: Fixing task 1 "Fix the guard"');
    await waitFor(() => expect(within(panel).getByTestId("self-review-summary")).toHaveTextContent("findings 1"));
    expect(within(panel).getByRole("link", { name: "sub-run" })).toHaveAttribute("href", `#/run/agents-tooling/${SUB}`);
    expect(findChangesMock).toHaveBeenCalledWith(SUB);
    // Main's line carries the self-review's cost.
    expect(within(main).getByTestId("main-self-review")).toHaveTextContent(/· \$2\.50$/);
    findChangesMock.mockResolvedValue({ records: [] });
    runRecordMock.mockImplementation(() => Promise.resolve({ dispatches: [] }));
    listFindingsMock.mockImplementation(() => Promise.resolve([]));
  });

  it("run detail's self-review panel says what it waits on before any dispatch", async () => {
    const reviewing = { ...boardRow, currentStage: "flow.self-review" };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [reviewing] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Self-review" });
    // Without a plan or a fix round the summary names only what exists.
    expect(within(panel).getByTestId("self-review-summary")).toHaveTextContent(/^findings 0$/);
    expect(within(panel).getByTestId("self-review-now")).toHaveTextContent("Now: Main session is between steps (nothing dispatched yet)");
  });

  it("run detail's collapsed Stage runs shows the latest 5 runs until its toggle shows all", async () => {
    const user = userEvent.setup();
    const stages = ["flow.kickoff", "flow.brainstorm", "flow.decide", "flow.sdd-tdd", "flow.review-panel", "flow.verify", "flow.visual-verify"];
    listStageRunsMock.mockResolvedValue(stageRunsResponse(stages.map((st, i) => run(10 + i, st, `2026-01-01T0${i}:00:00Z`, `2026-01-01T0${i}:30:00Z`))));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Stage runs" });
    const rows = () => panel.querySelectorAll("tbody tr:not(.lb-group)");
    await waitFor(() => expect(rows()).toHaveLength(5));
    // The latest five: the two earliest runs are the ones left out.
    // Kickoff and brainstorm are left out; decide, the one planning run among the latest five, stays.
    expect(within(panel).getAllByText("Planning the change")).toHaveLength(1);
    expect(within(panel).getAllByText("Verifying")).toHaveLength(2);
    await user.click(within(panel).getByRole("button", { name: "Show all 7" }));
    expect(rows()).toHaveLength(7);
    expect(within(panel).getAllByText("Planning the change")).toHaveLength(3);
    await user.click(within(panel).getByRole("button", { name: "Show latest 5" }));
    expect(rows()).toHaveLength(5);
  });

  it("run detail's Stage runs shows every run and no toggle with 5 or fewer", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Stage runs" });
    await waitFor(() => expect(panel.querySelectorAll("tbody tr:not(.lb-group)")).toHaveLength(4));
    expect(within(panel).queryByRole("button", { name: /^Show (all|latest)/ })).not.toBeInTheDocument();
  });

  it("run detail keeps a self-review that is not running collapsed to its header until opened, its tasks card with it, saying Not started for one yet to run", async () => {
    const user = userEvent.setup();
    const planned = { ...boardRow, selfReviewTasks: [{ n: 1, title: "Fix the guard", state: "pending" }] };
    fetchStatsViewMock.mockImplementation((view: string) => Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [planned] } : aggregateEnvelope([])));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await screen.findByRole("region", { name: "Main" });
    const work = screen.getAllByRole("region").filter((r) => r.classList.contains("lb-phase")).map((r) => r.getAttribute("aria-label"));
    expect(work).toEqual(["Main", "Self-review"]);
    const sr = screen.getByRole("region", { name: "Self-review" });
    expect(within(sr).getByTestId("self-review-summary")).toHaveTextContent("findings 0");
    expect(within(sr).queryByTestId("self-review-now")).not.toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Main" })).queryByTestId("main-self-review")).not.toBeInTheDocument();
    const srTasks = await screen.findByRole("region", { name: "Self-review tasks" });
    expect(srTasks).toHaveTextContent(/^Self-review tasks0\/1$/);
    await user.click(within(sr).getByRole("button", { name: "Show" }));
    expect(within(sr).getByTestId("self-review-now")).toHaveTextContent(/^Now: Not started$/);
    expect(srTasks).toHaveTextContent("◻ 1. Fix the guard");
    expect(within(screen.getByRole("region", { name: "Main" })).getByTestId("main-now")).toHaveTextContent(/^Now: Implementing · 1h 00m$/);
  });

  it("run detail lists a phase's roles under the roles table's stage groups, the way the Agent roles page does", async () => {
    fetchRolesMock.mockResolvedValueOnce([
      { role: "main", base: [], optin: [], group: "Main", does: "" },
      { role: "implementer", base: [], optin: [], group: "Build", does: "" },
      { role: "runner", base: [], optin: [], group: "Verify", does: "" },
    ]);
    runRecordMock.mockResolvedValueOnce({
      dispatches: [
        { id: 1, role: "runner", key: "runner-1", model: "haiku", effort: "low", startedAt: "2026-01-01T01:11:00Z", endedAt: "2026-01-01T01:12:00Z", outcome: "completed" },
        { id: 2, role: "implementer", key: "task-1-implementer", model: "sonnet", effort: "low", startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z", outcome: "completed" },
        { id: 3, role: "stray-role", key: "x-1", model: "sonnet", effort: "low", startedAt: "2026-01-01T01:13:00Z", endedAt: "2026-01-01T01:14:00Z", outcome: "completed" },
      ],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    await waitFor(() => expect(within(main).getAllByTestId("phase-group").length).toBeGreaterThan(0));
    const items = [...main.querySelectorAll('[data-testid="phase-group"], [data-testid="phase-role"]')].map((e) => (e.getAttribute("data-testid") === "phase-group" ? `# ${e.textContent}` : e.textContent!.split(" ×")[0]));
    // Groups in the roles table's order, then "Other" for a role the table lacks.
    expect(items.filter((i) => i.startsWith("#"))).toEqual(["# Build", "# Verify", "# Other"]);
    expect(items.indexOf("implementer")).toBeLessThan(items.indexOf("# Verify"));
    expect(items.indexOf("runner")).toBeGreaterThan(items.indexOf("# Verify"));
  });

  it("run detail prices an inline dispatch carrying its own cost in the main session line alone, so the lines add up to the header", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([run(70, "flow.plan", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", { metrics: { cost_usd: 1 } })]));
    runRecordMock.mockResolvedValueOnce({
      dispatches: [{ id: 1, agentId: "inline", role: "operator-asked", key: "operator-74", model: "sonnet", effort: "low", metrics: { cost_usd: 0.08 }, startedAt: "2026-01-01T00:05:00Z", endedAt: "2026-01-01T00:10:00Z" }],
    } as never);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const rows = await waitFor(() => {
      const r = within(main).getAllByTestId("phase-role").map((x) => x.textContent);
      expect(r.some((x) => x?.startsWith("operator-asked"))).toBe(true);
      return r;
    });
    expect(rows).toEqual(["planner ×1main session ×1$1.00", "operator-asked ×1main session ×1 (inline)in main session"]);
  });

  it("run detail counts a row naming only its model's alias under the version the change's dispatches name", async () => {
    runRecordMock.mockResolvedValueOnce({
      dispatches: [
        { id: 1, agentId: "a1", role: "explorer", key: "explore-1", model: "opus", effort: "low", metrics: { modelVersion: "claude-opus-5-5" }, startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z", outcome: "completed" },
        { id: 2, agentId: "a2", role: "explorer", key: "agent-toolu_1", model: "opus", effort: "low", startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z", outcome: "completed" },
      ],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const explorer = await waitFor(() => within(main).getAllByTestId("phase-role").find((r) => r.textContent?.startsWith("explorer"))!);
    expect(explorer.querySelector(".lb-role-models")).toHaveTextContent(/^opus 5\.5 · low ×2 \(/);
  });

  it("run detail labels models as family and version, never with a placeholder default effort", async () => {
    runRecordMock.mockResolvedValueOnce({
      dispatches: [
        { id: 1, agentId: "inline", role: "implementer", key: "task-1-implementer", model: "opus", effort: "default", metrics: { modelVersion: "claude-opus-5-5", effort: "medium" }, startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z" },
        { id: 2, agentId: "inline", role: "panel-fix", key: "panel-fix-1", model: "opus", effort: "default", startedAt: "2026-01-01T01:11:00Z", endedAt: "2026-01-01T01:12:00Z" },
        { id: 3, role: "planner", key: "plan-2", model: "opus", effort: "high", startedAt: "2026-01-01T01:13:00Z", endedAt: "2026-01-01T01:14:00Z", outcome: "aborted" },
        { id: 4, role: "explorer", key: "explore-1", model: "sonnet", effort: "low", startedAt: "2026-01-01T01:13:00Z", endedAt: "2026-01-01T01:14:00Z", outcome: "completed" },
        { id: 5, agentId: "inline", role: "implementer", policyRole: "operator-asked", key: "operator-2", model: "haiku", effort: "medium", startedAt: "2026-01-01T01:15:00Z", endedAt: "2026-01-01T01:16:00Z" },
      ],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    await waitFor(() => expect(within(main).getAllByTestId("phase-role").length).toBeGreaterThan(1));
    const text = within(main).getAllByTestId("phase-role").map((r) => r.textContent).join(" | ");
    expect(text).toContain("implementer ×1opus 5.5 · medium");
    // An inline row with no served model carries a hand-typed label: it says the main session ran it, never a model.
    expect(text).toContain("panel-fix ×1main session");
    // A row carrying its roles-table role is listed under it, apart from the coarse store role.
    expect(text).toContain("operator-asked ×1main session");
    expect(text).not.toContain("default");
    const panelFix = within(main).getAllByTestId("phase-role").find((r) => r.textContent?.startsWith("panel-fix"))!;
    expect(panelFix.querySelector(".lb-role-models")!.getAttribute("title")).toContain("effort unknown");
    // A dispatch the main session ran itself is priced in its main session line, and says so instead of a bare dash.
    expect(text).toContain("implementer ×1opus 5.5 · medium ×1 (inline)in main session");
    // One that failed before any agent ran never ran; one recorded with no agent id cannot be matched to a cost.
    // A row naming only its alias takes the version the change's other dispatches name.
    expect(text).toContain("planner ×1opus 5.5 · high ×1 (never ran)never ran");
    expect(text).toContain("explorer ×1sonnet · low ×1 (no agent id)unattributed");
    expect(text).not.toContain("—");
    // The phase header names its status in words, with no dot that reads as the working one.
    expect(main.querySelector(".lb-panel-h .lb-dot")).toBeNull();
  });

  it("run detail's Cost by stage sums retired stage keys into the slim stage that replaced them", async () => {
    const stages = ["flow.kickoff", "flow.brainstorm", "flow.design-approval", "flow.create-artifacts", "flow.writing-plans", "flow.decide", "flow.load-context", "flow.isolate-workspace", "flow.sdd-tdd", "flow.review-panel", "flow.verify", "flow.visual-verify"];
    const at = (i: number) => `2026-01-01T00:${String(i * 4).padStart(2, "0")}:00Z`;
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        ...stages.map((st, i) => run(30 + i, st, at(i), at(i), { metrics: { cost_usd: 12 - i } })),
        // A zero-cost and an unmeasured stage add nothing.
        run(50, "flow.stage-diff", at(12), at(12), { metrics: { cost_usd: 0 } }),
        run(51, "flow.run-instructions", at(13), at(13), { metrics: {} }),
      ]),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const rail = await screen.findByRole("region", { name: "Cost by stage" });
    await waitFor(() => expect(rail.querySelectorAll(".lb-hbar")).toHaveLength(4));
    expect([...rail.querySelectorAll(".lb-hbar")].map((e) => e.textContent)).toEqual([
      "Planning the change$57.00",
      "Implementing$15.00",
      "Reviewing$3.00",
      "Verifying$3.00",
    ]);
    expect(within(rail).queryByTestId("stage-cost-rest")).toBeNull();
  });

  it("run detail's Cost by stage shows a stage with an unpriced run as unpriced, never its partial sum", async () => {
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        run(60, "flow.sdd-tdd", "2026-01-01T00:00:00Z", "2026-01-01T00:04:00Z", { metrics: { cost_usd: 5 } }),
        // Recorded usage with no cost: a rate or a sidechain output is missing.
        run(61, "flow.sdd-tdd", "2026-01-01T00:04:00Z", "2026-01-01T00:08:00Z", { metrics: { tokens: { main: { input: 100 } } } }),
        run(62, "flow.verify", "2026-01-01T00:08:00Z", "2026-01-01T00:09:00Z", { metrics: { cost_usd: 2 } }),
        // All-zero tokens and no cost: nothing spent, so the stage beside it stays priced.
        run(63, "flow.verify", "2026-01-01T00:09:00Z", "2026-01-01T00:10:00Z", { metrics: { tokens: { main: { input: 0, output: 0 }, sidechain: { input: 0 } } } }),
      ]),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const rail = await screen.findByRole("region", { name: "Cost by stage" });
    await waitFor(() => expect(rail.querySelectorAll(".lb-hbar")).toHaveLength(2));
    expect([...rail.querySelectorAll(".lb-hbar")].map((e) => e.textContent)).toEqual(["Verifying$2.00", "Implementingunpriced"]);
    // Total is no partial sum either: it names the unpriced stage.
    const total = screen.getByRole("group", { name: "Total cost" });
    expect(total.querySelector(".lb-kpi-val")).toHaveTextContent(/^unpriced$/);
    expect(total).toHaveTextContent("unpriced: Implementing");
  });

  it("run detail prices a dispatch no stage run's bucket holds from its own cost_usd", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, implementation[0]]));
    const rev = { id: 4, agentId: "r4", role: "reviewer", key: "panel-1-r4", model: "sonnet", effort: "low", startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:06:00Z", outcome: "clean", metrics: { cost_usd: 0.75 } };
    runRecordMock.mockResolvedValueOnce({ dispatches: [rev] });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const line = await waitFor(() => within(main).getAllByTestId("phase-role").find((r) => r.textContent?.startsWith("reviewer"))!);
    expect(line.querySelector(".lb-role-models")!.textContent).toBe("sonnet · low ×1 ($0.75)");
  });

  it("run detail counts each role's dispatches per model · effort, the counts summing to the role's and the costs to its cost", async () => {
    const priced = { ...implementation[0], metrics: { ...(implementation[0].metrics as object), dispatches: { r1: { cost_usd: 1 }, r2: { cost_usd: 2 }, r3: { cost_usd: 0.5 } } } };
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, priced]));
    const rev = (id: number, agentId: string, model: string, effort: string) => ({ id, agentId, role: "reviewer", key: `panel-1-r${id}`, model, effort, startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:06:00Z", outcome: "clean" });
    runRecordMock.mockResolvedValueOnce({ dispatches: [rev(1, "r1", "sonnet", "low"), rev(2, "r2", "opus", "low"), rev(3, "r3", "opus", "low"), rev(4, "r4", "", "")] });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const line = await waitFor(() => within(main).getAllByTestId("phase-role").find((r) => r.textContent?.startsWith("reviewer"))!);
    const models = line.querySelector(".lb-role-models")!.textContent!;
    expect(models).toBe("opus · low ×2 ($2.50), sonnet · low ×1 ($1.00), unknown ×1 (—)");
    const counts = [...models.matchAll(/×(\d+)/g)].reduce((a, m) => a + Number(m[1]), 0);
    expect(line).toHaveTextContent(new RegExp(`^reviewer ×${counts}`));
    const costs = [...models.matchAll(/\(\$([\d.]+)\)/g)].reduce((a, m) => a + Number(m[1]), 0);
    expect(line.querySelector(".lb-num")).toHaveTextContent(`$${costs.toFixed(2)}`);
  });

  it("run detail groups the agents that ran with no dispatch row by role, like any role row", async () => {
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        run(70, "flow.plan", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", {
          metrics: {
            cost_usd: 4,
            dispatches: {
              ex1: { cost_usd: 0.5, description: "explore-1 backend", model: "sonnet" },
              ex2: { cost_usd: 0.25, description: "Explore frontend screens", model: "sonnet" },
              pr: { cost_usd: 0.25, description: "plan-review-1", model: "opus" },
            },
          },
        }),
      ]),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const line = await waitFor(() => within(main).getAllByTestId("phase-role").find((r) => r.textContent?.startsWith("explorer"))!);
    expect(line).toHaveTextContent(/^explorer ×2sonnet ×2\$0\.75$/);
    expect(within(main).getAllByTestId("phase-role").some((r) => /^other ×1opus ×1\$0\.25$/.test(r.textContent ?? ""))).toBe(true);
  });

  it("run detail puts unrecorded pipeline-fix agents under the roles table's Fix loop group", async () => {
    fetchRolesMock.mockResolvedValueOnce([{ role: "loop-fix", base: [], optin: [], group: "Fix loop", does: "" }]);
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        run(70, "flow.plan", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", {
          metrics: { cost_usd: 1, dispatches: { pf: { cost_usd: 0.25, description: "pipeline-fix-98 review-r1", model: "opus" } } },
        }),
      ]),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    await waitFor(() => expect(within(main).getAllByTestId("phase-group").map((g) => g.textContent)).toContain("Fix loop"));
    expect(within(main).getAllByTestId("phase-role").some((r) => /^pipeline-fix ×1opus ×1\$0\.25$/.test(r.textContent ?? ""))).toBe(true);
  });

  it("run detail lists the change's headless calls as role lines, one per role, and counts them in the header and the total", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([run(70, "flow.plan", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", { metrics: { cost_usd: 1 } })]));
    const h = (role: string, model: string, effort: string, costUSD: number | null) => ({ role, model, effort, costUSD, durationMS: 1000, recordedAt: "2026-01-01T00:05:00Z" });
    runRecordMock.mockResolvedValueOnce({ dispatches: [], headless: [h("plan-triage", "opus", "low", 0.5), h("pair-judge", "sonnet", "low", 0.01), h("pair-judge", "sonnet", "low", 0.02), h("pair-judge", "opus", "high", null)] } as never);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const rows = await waitFor(() => {
      const r = within(main).getAllByTestId("phase-role").map((x) => x.textContent);
      expect(r.some((x) => x?.startsWith("pair-judge"))).toBe(true);
      return r;
    });
    expect(rows).toContain("plan-triage ×1opus · low ×1$0.50");
    expect(rows).toContain("pair-judge ×3sonnet · low ×2, opus · high ×1$0.03");
    // The header is the panel's runs plus the change's headless calls, and the role lines, headless ones included, add up to it.
    const usd = (el: Element | null) => Number((el?.textContent ?? "").replace(/[^\d.]/g, ""));
    const lines = within(main).getAllByTestId("phase-role").reduce((a, r) => a + usd(r.querySelector(".lb-num")), 0);
    expect(usd(main.querySelector(".lb-phase-cost"))).toBeCloseTo(1.53, 9);
    expect(lines).toBeCloseTo(1.53, 9);
    expect(within(main).queryByTestId("phase-headless-head")).toBeNull();
    // Total carries them once: the change's runs (6.50) plus its headless calls (0.53).
    expect(screen.getByRole("group", { name: "Total cost" }).querySelector(".lb-kpi-val")).toHaveTextContent("$7.03");
  });

  it("run detail on a self-review sub-run's own page shows one Main panel of that run's work, its cost split by what each run did", async () => {
    const SUB = `self-review-${CHANGE}`;
    const at = (m: number) => `2026-01-01T02:${String(m).padStart(2, "0")}:00Z`;
    listStageRunsMock.mockResolvedValue(
      stageRunsResponse([
        run(60, "flow.self-review", at(0), at(9), { metrics: { cost_usd: 3, dispatches: { pass: { cost_usd: 2.5 } } } }),
        run(61, "flow.self-review", at(10), at(19), { metrics: { cost_usd: 1, dispatches: { plan: { cost_usd: 0.75 } } } }),
        // A fix round whose run also carries the pass's tail: the tail's cost stays with the round.
        run(62, "flow.self-review", at(20), at(29), { metrics: { cost_usd: 2, dispatches: { fix: { cost_usd: 1.5 }, pass: { cost_usd: 0.1 } } } }),
        run(63, "flow.self-review", at(30), at(39), { metrics: { cost_usd: 0.4, dispatches: { rr: { cost_usd: 0.3 } } } }),
        run(64, "flow.self-review", at(40), at(45), { metrics: { cost_usd: 0.2 } }),
        // Usage with no cost: its group is unpriced, never the partial $0.20.
        run(65, "flow.self-review", at(46), at(47), { metrics: { tokens: { main: { input: 50 } } } }),
      ]),
    );
    const d = (id: number, agentId: string, role: string, suffix: string, m: number, outcome: string) => ({ id, agentId, role, key: `${SUB}-${suffix}`, model: "opus", startedAt: at(m), endedAt: at(m + 8), outcome });
    runRecordMock.mockImplementation(() =>
      Promise.resolve({ dispatches: [d(1, "pass", "reviewer", "pass", 0, "fix"), d(2, "plan", "planner", "plan", 10, "completed"), d(3, "fix", "implementer", "fix-1", 20, "completed"), d(4, "rr", "reviewer", "review-1", 30, "clean")] }),
    );
    const subBoard = { ...boardRow, name: SUB, state: "FINISHED", currentStage: undefined, subagents: undefined, activity: undefined, tasks: [{ n: 1, title: "Fix the guard", state: "done" }] };
    fetchStatsViewMock.mockImplementation((view: string) => Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [subBoard] } : aggregateEnvelope([])));
    findChangesMock.mockImplementation((name: string) => Promise.resolve({ records: name === CHANGE ? [{ projectKey: PROJECT, name: CHANGE }] : [] }));
    listFindingsMock.mockImplementation((_p: string, name: string) =>
      Promise.resolve(name === CHANGE ? [1, 2].map((id) => ({ id, change: CHANGE, angle: "tooling", note: "n", disposition: "fixed", recordedAt: at(50) })) : []),
    );
    render(<RunDetail project={PROJECT} change={SUB} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const work = screen.getAllByRole("region").filter((r) => r.classList.contains("lb-phase")).map((r) => r.getAttribute("aria-label"));
    expect(work).toEqual(["Main"]);
    expect(findChangesMock).not.toHaveBeenCalledWith(`self-review-${SUB}`);
    // Its findings are the reviewed change's.
    expect(findChangesMock).toHaveBeenCalledWith(CHANGE);
    await waitFor(() => expect(within(main).getByTestId("main-summary")).toHaveTextContent(/^plan 1\/1 · findings 2 · fixes round 1$/));
    expect(within(main).getByTestId("main-now")).toHaveTextContent(/^Now: Done$/);
    expect(within(main).getByTestId("main-progress")).toHaveTextContent("analyze ✓ → plan ✓ → fix 1/1 ✓ → re-review ✓ → verify ✓ → land ✓ → file ✓");
    expect(screen.getByRole("region", { name: "Tasks" })).toHaveTextContent("✔ 1. Fix the guard");
    const rail = screen.getByRole("region", { name: "Cost by stage" });
    await waitFor(() => expect(rail).toHaveTextContent("Fix rounds"));
    const bars = [...rail.querySelectorAll(".lb-hbar")].map((b) => b.textContent);
    expect(bars).toEqual(["Analysis pass$3.00", "Fix rounds$2.00", "Planning fixes$1.00", "Review rounds$0.40", "Landing and filingunpriced"]);
    expect(rail).not.toHaveTextContent(/^Self-review/);
    // The analysis pass is the analyzer; reviewer stays the re-review's.
    expect(within(main).getAllByTestId("phase-role").map((r) => r.textContent?.split(" ")[0])).toEqual(expect.arrayContaining(["analyzer", "reviewer"]));
    runRecordMock.mockImplementation(() => Promise.resolve({ dispatches: [] }));
    findChangesMock.mockResolvedValue({ records: [] });
    listFindingsMock.mockImplementation(() => Promise.resolve([]));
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

  it("run detail shows the latest decision's roles above the timeline", async () => {
    decisionsMock.mockResolvedValueOnce([{ decision: { class: "big", execution: "sdd", fixer: { model: "opus", effort: "low", reason: "r" } } }]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Decisions" });
    expect(decisionsMock).toHaveBeenCalledWith(PROJECT, CHANGE);
    expect(panel).toHaveTextContent("Fixeropus · low");
    expect(panel.nextElementSibling).toBe(screen.getByRole("region", { name: "Timeline" }));
  });

  it("run detail names the Decisions card's model aliases by the version the change's dispatches name", async () => {
    decisionsMock.mockResolvedValueOnce([{ decision: { fixer: { model: "opus", effort: "low", reason: "r" }, groups: [{ tasks: ["1"], reason: "g" }] } }]);
    runRecordMock.mockResolvedValueOnce({
      dispatches: [{ id: 1, agentId: "a1", role: "implementer", key: "task-1-implementer", model: "opus", effort: "low", metrics: { modelVersion: "claude-opus-5-5" }, startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z", outcome: "completed" }],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Decisions" });
    await waitFor(() => expect(panel).toHaveTextContent("Task 1opus 5.5 · low"));
    expect(panel).toHaveTextContent("Fixeropus 5.5 · low");
  });

  it("run detail shows a Review row's pairs from panel agents that left only priced buckets", async () => {
    decisionsMock.mockResolvedValueOnce([{ decision: { panel: { dispatches: [{ slots: ["test-sanity"], pair: "sonnet/flow-low", reason: "r" }] } } }]);
    listStageRunsMock.mockResolvedValueOnce({
      stageRuns: [{
        stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.review-panel", attempt: 1, startedAt: "2026-01-01T01:00:00Z",
        metrics: { dispatches: {
          p0: { description: "panel-0-test-sanity review", model: "sonnet", agent_type: "flow-high", cost_usd: 1 },
          p1: { description: "panel-1-test-sanity rerun", model: "sonnet", agent_type: "flow-low", cost_usd: 1 },
        } },
      }],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Decisions" });
    await waitFor(() => expect(panel).toHaveTextContent("sonnet · high (main) / sonnet · low (rerun)"));
  });

  it("run detail names a running subagent's model alias by the version the change's dispatches name", async () => {
    const aliased = { ...boardRow, activity: "working", subagents: [{ role: "explorer", key: "explore-2", model: "opus", effort: "low", startedAt: "2026-01-01T02:58:00Z" }] };
    runRecordMock.mockResolvedValueOnce({
      dispatches: [{ id: 1, agentId: "a1", role: "explorer", key: "explore-1", model: "opus", effort: "low", metrics: { modelVersion: "claude-opus-5-5" }, startedAt: "2026-01-01T01:05:00Z", endedAt: "2026-01-01T01:10:00Z", outcome: "completed" }],
    });
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [aliased] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const subs = await screen.findByRole("region", { name: "Agents" });
    await waitFor(() => expect([...subs.querySelectorAll("tbody tr.sub")].at(-1)).toHaveTextContent("opus 5.5 · low"));
  });

  it("run detail marks main as waiting while only its subagents work", async () => {
    const waiting = { ...boardRow, activity: "working", subagents: boardRow.subagents.filter((d) => !d.inline) };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [waiting] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main).toHaveTextContent("Mainwaiting for subagentsImplementing");
    expect(main.querySelector(".lb-dot.waiting")).not.toBeNull();
  });

  it("run detail shows main on the session's own model, never the pair of the inline dispatch it runs", async () => {
    const inlineRun = { ...boardRow, activity: "working", subagents: [{ role: "runner", key: "verify", model: "haiku", effort: "low", startedAt: "2026-01-01T02:58:00Z", inline: true }] };
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, { ...implementation[0], metrics: { effort: "low", models: { "claude-sonnet-5-5": { tokens: { main: { input: 5 } } } } } }, { ...implementation[1], metrics: {} }]));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [inlineRun] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main).toHaveTextContent("sonnet 5.5 · low");
    expect(main).not.toHaveTextContent("haiku");
  });

  it("run detail gives main the session's last measured model and effort while its open stage has none yet", async () => {
    const waiting = { ...boardRow, activity: "working", subagents: boardRow.subagents.filter((d) => !d.inline) };
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...planning, { ...implementation[0], metrics: { effort: "high", models: { "claude-opus-4-7": { tokens: { main: { input: 5 } } } } } }, { ...implementation[1], metrics: {} }]));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [waiting] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main).toHaveTextContent("opus 4.7 · high");
  });

  it("run detail lists main while it works between stages", async () => {
    const between = {
      ...boardRow,
      currentStage: undefined,
      activity: "working",
      tasks: [{ n: 4, title: "In-run fix 1 — visual-verify: divider", state: "in progress" }],
      subagents: [{ role: "implementer", taskId: "4", model: "opus", startedAt: "2026-01-01T02:58:00Z", inline: true }],
    };
    listStageRunsMock.mockResolvedValue(stageRunsResponse(planning));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [between] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main).toHaveTextContent("Mainrunningtask 4 (In-run fix 1 — visual-verify: divider)");
    // Now running names the in-run fix even with no stage open.
    const kpi = screen.getByRole("group", { name: "Now running" });
    expect(kpi).toHaveTextContent("Working between stages");
    expect(kpi).toHaveTextContent("Task 4: In-run fix 1 — visual-verify: divider");
  });

  it("run detail reads main as waiting, not ended, when its turn ended while a subagent runs", async () => {
    const ended = { ...boardRow, activity: "idle", subagents: boardRow.subagents.filter((d) => !d.inline) };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [ended] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main.querySelector(".lb-dot.waiting")).not.toBeNull();
  });

  it("run detail reads main as running when it wrote its transcript after a refused stop", async () => {
    const refused = { ...boardRow, activity: "idle", activitySince: "2026-01-01T02:58:00Z", sessionSeenAt: "2026-01-01T02:59:30Z", subagents: [] };
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [refused] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main.querySelector(".lb-dot.running")).not.toBeNull();
  });

  it("run detail still shows its stage runs when the board row fails to load", async () => {
    fetchStatsViewMock.mockImplementation((view: string) =>
      view === "state-board" ? Promise.reject(new Error("board down")) : Promise.resolve(aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    expect((await screen.findAllByRole("cell", { name: "Planning the change" })).length).toBeGreaterThan(0);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("stage timeline starts collapsed, its header toggle showing and hiding it", async () => {
    const user = userEvent.setup();
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Timeline" });
    expect(within(panel).queryByRole("img", { name: "Stage runs over time" })).not.toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Show timeline" }));
    expect(within(panel).getByRole("img", { name: "Stage runs over time" })).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Hide timeline" }));
    expect(within(panel).queryByRole("img", { name: "Stage runs over time" })).not.toBeInTheDocument();
  });

  it("stage timeline draws a lane per stage coloured by outcome", async () => {
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    await userEvent.click(await screen.findByRole("button", { name: "Show timeline" }));
    const svg = await screen.findByRole("img", { name: "Stage runs over time" });
    // The stages still to run follow as muted lanes, in the command's order; a skipped one (decide) is not "upcoming".
    await waitFor(() => expect(svg.querySelectorAll("[data-testid=upcoming-lane]").length).toBe(2));
    expect([...svg.querySelectorAll("[data-testid=upcoming-lane]")].map((t) => t.lastChild?.textContent)).toEqual(["Reviewing", "Verifying"]);
    // Each lane reads in plain words, its stage id on hover.
    const lanes = [...svg.querySelectorAll("text.lb-lane:not(.upcoming)")];
    // Retired keys share their replacement's lane: kickoff and brainstorm are one Planning lane.
    expect(lanes.map((t) => t.lastChild?.textContent)).toEqual(["Planning the change", "Implementing"]);
    expect(lanes.map((t) => t.querySelector("title")?.textContent)).toEqual(["flow.plan", "flow.implement"]);
    const fills = [...svg.querySelectorAll("rect.lb-bar")].map((r) => r.getAttribute("fill"));
    expect(fills).toEqual(["var(--status-ok)", "var(--status-ok)", "var(--status-critical)", "url(#lb-hatch)"]);
    expect(svg.querySelector("line.lb-now")).not.toBeNull();
    expect(svg).toHaveAttribute("width", "100%");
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

describe("interactive run view", () => {
  const NOW = new Date("2026-10-30T11:05:00Z");
  const at = (m: number) => new Date(NOW.getTime() - m * 60000).toISOString();
  const run = (id: number, stage: string, request: number, start: number, end?: number): StageRunDTO => ({
    stageRunId: id, harness: "claude-code", sessionId: "s-1", command: "/flow-interactive", stage, attempt: 1, request,
    startedAt: at(start), endedAt: end === undefined ? undefined : at(end), outcome: end === undefined ? undefined : "completed", metrics: { cost_usd: 0.1 },
  });
  const r6 = [
    run(1, "flow.load-context", 6, 30, 28), run(2, "flow.sdd-tdd", 6, 28, 21), run(3, "flow.verify", 6, 21, 16),
    run(4, "flow.landing-routes", 6, 16, 15), run(5, "flow.refresh-main-checkout", 6, 15, 13), run(6, "flow.visual-verify", 6, 13, 11),
  ];
  const r7 = [run(7, "flow.plan", 7, 4, 3), run(8, "flow.implement", 7, 3)];
  const board = {
    projectKey: PROJECT, name: CHANGE, state: "STARTED", command: "/flow-interactive", updatedAt: at(1), updatedBy: "flow", nextCommand: "/flow",
    runCount: 8, costUsd: 4.12, wallClockMs: 0, errors: 0, cost24h: 0, cost7d: 0, cost30d: 0,
    currentStage: "flow.sdd-tdd", currentStageStartedAt: at(3), lastStage: "flow.sdd-tdd", activity: "working", activityDetail: "Edit: stats/web/src/lib/phase.ts",
    tasks: [
      { n: 1, title: "Why no effort in stage runs?", state: "done", outcome: "landed", commit: "a41c9e2" },
      { n: 2, title: 'Rename "Running now" to "Active runs"', state: "done", outcome: "landed", commit: "0b7d113" },
      { n: 3, title: 'What does "Errors" mean?', state: "done", outcome: "answered" },
      { n: 4, title: "Count cache reads in input tokens", state: "done", outcome: "landed", commit: "9f3c2ab" },
      { n: 5, title: "Move the cost rail to the left", state: "done", outcome: "dropped", dropReason: "superseded by request 4" },
      { n: 6, title: "Show the task list and the running agents", state: "done", outcome: "landed", commit: "c18a6d0", reason: "new store fields and two panels" },
      { n: 7, title: "Show the stage's model on the Agents row", state: "in progress" },
      { n: 8, title: "Remove the tool errors column", state: "pending" },
    ],
  };
  const load = (runs: StageRunDTO[]) => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse(runs));
    fetchStatsViewMock.mockImplementation((view: string) => Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [board] } : aggregateEnvelope([])));
  };
  beforeEach(() => vi.useFakeTimers({ toFake: ["Date"], now: NOW }));
  afterEach(() => vi.useRealTimers());

  it("interactive run view draws the prototype's pill, Requests and Main panels", async () => {
    load([...r6, ...r7]);
    runRecordMock.mockResolvedValue({
      dispatches: [{ id: 1, role: "operator-asked", key: "operator-7", model: "opus", effort: "low", startedAt: at(3), endedAt: at(2), outcome: "completed" }],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const requests = await screen.findByRole("region", { name: "Requests" });
    expect(screen.queryByRole("region", { name: "Tasks" })).toBeNull();
    expect(screen.getByRole("heading", { level: 2 }).nextSibling).toHaveTextContent("Interactive");
    expect(within(requests).getByText("6/8")).toBeInTheDocument();
    const items = within(requests).getAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual([
      "✓1. Why no effort in stage runs?a41c9e2",
      '✓2. Rename "Running now" to "Active runs"0b7d113',
      '✓3. What does "Errors" mean?answered',
      "✓4. Count cache reads in input tokens9f3c2ab",
      "–5. Move the cost rail to the leftdroppedsuperseded by request 4",
      "✓6. Show the task list and the running agentsc18a6d0brainstormed — new store fields and two panels",
      "●7. Show the stage's model on the Agents row",
      "○8. Remove the tool errors columnqueued",
    ]);
    expect(items[4]).toHaveClass("dropped");
    expect(items[6]).toHaveAttribute("aria-current", "step");

    // Main is the usual runs' work panel over the whole session: its role lines and cost, no Now line, no progress, no step list.
    const main = screen.getByRole("region", { name: "Main" });
    await waitFor(() => expect(within(main).getAllByTestId("phase-role").map((r) => r.textContent!.split(" ×")[0])).toContain("operator-asked"));
    expect(main.querySelector(".lb-phase-cost")).toHaveTextContent("$0.80");
    expect(within(main).queryByTestId("main-now")).toBeNull();
    expect(within(main).queryByTestId("main-progress")).toBeNull();
    expect(within(main).queryByText(/Request 7/)).toBeNull();
    expect(screen.queryByRole("region", { name: "Self-review" })).toBeNull();
    expect(screen.getByRole("group", { name: "Now running" })).toHaveTextContent("Request 7: Show the stage's model on the Agents row");
  });

  it("interactive run view's Main covers every stage run, past the list's first page", async () => {
    load([]);
    const all = [...r6, ...r7];
    // The server hands the runs out a page at a time: Main's cost is all of them, never the first page's.
    listStageRunsMock.mockImplementation((q?: { offset?: number }) => Promise.resolve(stageRunsResponse((q?.offset ?? 0) === 0 ? all.slice(0, 5) : all.slice(5), all.length)));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    await waitFor(() => expect(main.querySelector(".lb-phase-cost")).toHaveTextContent("$0.80"));
  });

  it("interactive run view prices an agent across every stage run it spans", async () => {
    const bucket = (c: number) => ({ cost_usd: 1, dispatches: { "agent-1": { cost_usd: c } } });
    load([{ ...run(7, "flow.implement", 7, 4, 3), metrics: bucket(0.3) }, { ...run(8, "flow.verify", 7, 3), metrics: bucket(0.2) }]);
    runRecordMock.mockResolvedValue({
      dispatches: [{ id: 1, agentId: "agent-1", role: "operator-asked", key: "operator-7", model: "opus", effort: "low", startedAt: at(4), outcome: undefined }],
    });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    await waitFor(() => expect(within(main).getAllByTestId("phase-role").find((r) => r.textContent!.startsWith("operator-asked"))).toHaveTextContent("$0.50"));
    expect(within(main).getAllByTestId("phase-role").find((r) => r.textContent!.startsWith("main session"))).toHaveTextContent("$1.50");
  });

  it("interactive run view reads a session between requests as waiting for the next one", async () => {
    const idle = {
      ...board, currentStage: undefined, currentStageStartedAt: undefined, lastStage: "flow.visual-verify", lastStageEndedAt: at(11), sessionSeenAt: at(0),
      tasks: board.tasks.slice(0, 6),
    };
    listStageRunsMock.mockResolvedValue(stageRunsResponse(r6));
    fetchStatsViewMock.mockImplementation((view: string) => Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [idle] } : aggregateEnvelope([])));
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = (await screen.findByRole("cell", { name: "Main" })).closest("tr")!;
    expect(main).toHaveTextContent("waiting for the next request");
    expect(main.querySelector(".lb-dot.idle")).not.toBeNull();
    const kpi = screen.getByRole("group", { name: "Now running" });
    expect(kpi).toHaveTextContent("Waiting for the next request");
    expect(kpi).not.toHaveTextContent("Working between stages");
    expect(kpi.querySelector(".lb-live-dot")).toBeNull();
    expect(kpi).not.toHaveTextContent("Edit: stats/web/src/lib/phase.ts");
  });

  it("interactive run view lists every request's cost above Cost by stage, costliest first", async () => {
    load([...r6, ...r7]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Cost by request" });
    await waitFor(() => expect(panel.querySelectorAll(".lb-hbar")).toHaveLength(2));
    expect([...panel.querySelectorAll(".lb-hbar")].map((r) => r.textContent)).toEqual(["Request 6$0.60", "Request 7$0.20"]);
    expect(within(panel).getByTitle("Show the task list and the running agents")).toHaveTextContent("Request 6");
    expect(panel.nextElementSibling).toHaveAttribute("aria-label", "Cost by stage");
  });

  it("interactive run view lays Requests and Cost by stage in its right column", async () => {
    load([...r6, ...r7]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const requests = await screen.findByRole("region", { name: "Requests" });
    const col = (name: string) => screen.getByRole("region", { name }).closest(".lb-work-col");
    const work = requests.closest(".lb-work");
    expect(work).toHaveClass("lb-work-interactive");
    const [left, right] = [...(work?.children ?? [])];
    expect(col("Requests")).toBe(right);
    expect(col("Cost by stage")).toBe(right);
    for (const name of ["Agents", "Main", "Timeline", "Stage runs"]) expect(col(name)).toBe(left);
    // Flex order, not DOM order, puts each panel where the prototype draws it.
    const order = (name: string) => screen.getByRole("region", { name }).style.order;
    expect(["Agents", "Main", "Timeline", "Stage runs"].map(order)).toEqual(["0", "1", "5", "6"]);
    expect(["Requests", "Cost by stage"].map(order)).toEqual(["2", "7"]);
  });

  it("interactive run view draws the Agents status as the dot alone", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...r6, ...r7]));
    const subagents = [{ role: "implementer", taskId: "7", key: "request-7-implementer", model: "opus", startedAt: at(2) }];
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [{ ...board, subagents }] } : aggregateEnvelope([])),
    );
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const agents = await screen.findByRole("region", { name: "Agents" });
    const rows = [...agents.querySelectorAll("tbody tr")];
    // Main, waiting on it, and the running dispatch row: each status the dot alone.
    expect(rows).toHaveLength(2);
    const dot = (i: number, name: string, cls: string) => {
      const status = rows[i].children[1] as HTMLElement;
      expect(status.textContent).toBe("");
      expect(within(status).getByRole("img", { name })).toHaveClass("lb-dot", cls);
    };
    dot(0, "waiting for subagents", "waiting");
    dot(1, "running", "running");
  });

  it("interactive run view draws a review panel's slots on one panel-reviewer line, as in any run, and each agent by its slot", async () => {
    listStageRunsMock.mockResolvedValue(stageRunsResponse([...r6, ...r7]));
    const subagents = [{ role: "reviewer", key: "panel-0-performance", model: "opus", effort: "medium", startedAt: at(2) }];
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [{ ...board, subagents }] } : aggregateEnvelope([])),
    );
    // The record reads a slot's row back under its launch role: one with its own slot, one whose key alone names it.
    const rev = (id: number, slot: string, effort: string, cost: number, outcome?: string) => ({
      id, agentId: `r${id}`, role: "panel-reviewer", key: `panel-0-${slot}`, slot: id === 1 ? slot : undefined, model: "opus", effort,
      startedAt: at(3), endedAt: outcome ? at(2) : undefined, outcome, metrics: { cost_usd: cost },
    });
    runRecordMock.mockResolvedValue({ dispatches: [rev(1, "primary", "high", 0.5, "failed"), rev(2, "performance", "medium", 0.25)] });
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const main = await screen.findByRole("region", { name: "Main" });
    const lines = await waitFor(() => {
      const l = within(main).getAllByTestId("phase-role").filter((r) => r.textContent!.startsWith("panel-reviewer"));
      expect(l).toHaveLength(1);
      return l;
    });
    expect(lines[0]).toHaveTextContent(/^panel-reviewer ×2opus · high ×1 \(\$0\.50\), opus · medium ×1 \(\$0\.25\)\$0\.751 failedrunning$/);
    expect(within(main).getByTestId("phase-fail")).toHaveTextContent("panel-0-primary failed");
    const agents = screen.getByRole("region", { name: "Agents" });
    expect(agents.querySelectorAll("tbody tr")[1].children[0]).toHaveTextContent("reviewer · performance");
  });

  it("interactive run view lists the latest 6 stage runs and expands to all", async () => {
    load([...r6, ...r7]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Stage runs" });
    await waitFor(() => expect(panel.querySelectorAll("tr.lb-row")).toHaveLength(6));
    fireEvent.click(within(panel).getByRole("button", { name: "Show all 8" }));
    expect(panel.querySelectorAll("tr.lb-row")).toHaveLength(8);
    fireEvent.click(within(panel).getByRole("button", { name: "Show latest 6" }));
    expect(panel.querySelectorAll("tr.lb-row")).toHaveLength(6);
  });

  it("interactive run view draws its Stage cells with no session-row indent", async () => {
    load([...r6, ...r7]);
    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const panel = await screen.findByRole("region", { name: "Stage runs" });
    await waitFor(() => expect(panel.querySelectorAll("tr.lb-row")).toHaveLength(6));
    const stages = [...panel.querySelectorAll("tr.lb-row td:nth-child(2)")];
    expect(stages.map((td) => td.textContent)).toContain("Cleaning up");
    for (const td of stages) expect(td.querySelector(".lb-expander")).toBeNull();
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
    stageRunId: id, harness: "claude", command: "/flow", stage: "flow.review-panel", attempt: 1, startedAt: "2026-11-18T10:00:00Z",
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
      stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.review-panel", attempt: 1, startedAt: "2026-11-18T10:00:00Z",
      metrics: { cost_usd: 1, dispatches: { a: { cost_usd: 1, description: "runner-4 x", model: "haiku", modelVersion: "claude-haiku-5-5", agent_type: "flow-medium" } } },
    };
    const r = residualCosts([run], [], new Map([["a", 1]]));
    expect(r.unrecorded[0].models).toBe("haiku 5.5 · medium ×1");
  });
});

describe("the model · effort label", () => {
  const policy = { explorer: { base: ["opus/Explore@low", "sonnet/Explore@low", "haiku/Explore@medium"] }, runner: { base: ["haiku/flow-low", "haiku/flow-medium"] } };
  it("takes an explorer's effort from the policy when it is the one pair of its family", () => {
    expect(policyEffort(policy, "explorer", "sonnet")).toBe("low");
    expect(policyEffort(policy, "explorer", "haiku")).toBe("medium");
    expect(policyEffort(policy, "runner", "haiku")).toBeUndefined(); // two efforts: not guessed
    expect(policyEffort(null, "explorer", "sonnet")).toBeUndefined();
  });
  it("shows an unrecorded explorer as model version · effort", () => {
    const run: StageRunDTO = {
      stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.plan", attempt: 1, startedAt: "2026-11-18T10:00:00Z",
      metrics: { cost_usd: 1, dispatches: { a: { cost_usd: 1, description: "Frontend gap", agent_type: "Explore", model: "sonnet", modelVersion: "claude-sonnet-5-5" } } },
    };
    expect(residualCosts([run], [], new Map([["a", 1]]), policy).unrecorded[0].models).toBe("sonnet 5.5 · low ×1");
  });
  it("names a headless call's model by the version the change's dispatches carry", () => {
    const steps = [{ modelVersion: "claude-opus-5-5" }] as never;
    const rows = [{ role: "plan-triage", model: "opus", effort: "low", costUSD: 0.5, durationMS: 1, recordedAt: "t" }];
    expect(headlessRoles(rows, versionResolver(steps))[0].models).toBe("opus 5.5 · low ×1");
    expect(headlessRoles(rows, versionResolver([] as never))[0].models).toBe("opus · low ×1");
    const run = { stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.plan", attempt: 1, startedAt: "t", metrics: { dispatches: { a: { modelVersion: "claude-sonnet-5-5" } } } } as StageRunDTO;
    expect(headlessRoles([{ ...rows[0], model: "sonnet" }], versionResolver([] as never, [run]))[0].models).toBe("sonnet 5.5 · low ×1");
  });
});

describe("a role with recorded and unrecorded agents renders as one line (request 130)", () => {
  const recorded = [{ role: "explorer", count: 4, models: "opus · low ×3 ($1.84), sonnet · low ×1 ($0.31)", cost: 2.15 }];
  const unrecorded = [
    { role: "explorer", count: 1, models: "opus · low ×1", cost: 0.33 },
    { role: "fixer", count: 2, models: "opus · low ×2", cost: 0.5 },
  ];

  it("merges the same-role unrecorded entry: count and cost summed, its pair marked unrecorded", () => {
    const { roles, rest } = mergeUnrecorded(recorded, unrecorded);
    expect(roles).toHaveLength(1);
    expect(roles[0]).toMatchObject({ role: "explorer", count: 5, models: "opus · low ×3 ($1.84), sonnet · low ×1 ($0.31), opus · low ×1 unrecorded" });
    expect(roles[0].cost).toBeCloseTo(2.48);
    expect(rest.map((u) => u.role)).toEqual(["fixer"]);
  });

  it("keeps the lines' total equal to the inputs' total", () => {
    const { roles, rest } = mergeUnrecorded(recorded, unrecorded);
    const total = [...roles, ...rest].reduce((a, r) => a + (r.cost ?? 0), 0);
    expect(total).toBeCloseTo(2.15 + 0.33 + 0.5);
  });

  it("an unpriced recorded role takes the unrecorded cost", () => {
    const { roles } = mergeUnrecorded([{ ...recorded[0], cost: null }], unrecorded);
    expect(roles[0].cost).toBe(0.33);
  });
});

describe("panelBucketDispatches", () => {
  const run = (buckets: Record<string, unknown>): StageRunDTO => ({
    stageRunId: 1, harness: "claude", command: "/flow", stage: "flow.review-panel", attempt: 1, startedAt: "2026-01-01T01:00:00Z", metrics: { dispatches: buckets },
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

describe("Steps panel", () => {
  afterEach(() => {
    changeStepsMock.mockResolvedValue({ projectKey: "", name: "", state: "", interactive: false, steps: [] });
  });

  it("renders derived steps above the Tasks panel with status marks and details", async () => {
    const board = {
      projectKey: PROJECT,
      name: CHANGE,
      state: "STARTED",
      command: "/flow",
      updatedAt: "2026-01-01T00:05:00Z",
      updatedBy: "flow",
      nextCommand: "/flow",
      runCount: 2,
      costUsd: 0.5,
      wallClockMs: 0,
      errors: 0,
      cost24h: 0,
      cost7d: 0,
      cost30d: 0,
      tasks: [{ n: 1, title: "First task", state: "done" }],
    };
    listStageRunsMock.mockResolvedValue(stageRunsResponse([]));
    fetchStatsViewMock.mockImplementation((view: string) =>
      Promise.resolve(view === "state-board" ? { ...aggregateEnvelope([]), view, rows: [board] } : aggregateEnvelope([])),
    );
    changeStepsMock.mockResolvedValue({
      projectKey: PROJECT,
      name: CHANGE,
      state: "STARTED",
      interactive: false,
      steps: [
        { id: "plan", title: "Plan & plan-check", status: "done", detail: "1 tasks" },
        { id: "implement", title: "Implement tasks (1/1)", status: "done" },
        { id: "review-fix-1", title: "Fix review findings (round 1)", status: "in_progress", detail: "2 open", dynamic: true },
        { id: "verify", title: "Verify", status: "skipped", detail: "visual skipped" },
        { id: "land", title: "Land", status: "failed" },
      ],
    });

    render(<RunDetail project={PROJECT} change={CHANGE} />);
    const stepsRegion = await screen.findByRole("region", { name: "Steps" });
    const tasksRegion = await screen.findByRole("region", { name: "Tasks" });

    // Steps sits above Tasks in DOM and flex order.
    expect(stepsRegion.compareDocumentPosition(tasksRegion) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(within(stepsRegion).getByText("3/5")).toBeInTheDocument();
    const items = within(stepsRegion).getAllByRole("listitem");
    expect(items).toHaveLength(5);
    expect(items[2]).toHaveAttribute("aria-current", "step");
    expect(items[2]).toHaveTextContent("Fix review findings (round 1)(2 open)");
    expect(items[3]).toHaveClass("skipped");
    expect(items[4]).toHaveClass("failed");
  });
});
