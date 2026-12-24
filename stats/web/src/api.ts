import type { Decision } from "./components/DecisionsPanel";
// api.ts is the typed client for flowd's HTTP surface (stats/internal/api).
// It sends only parameters the server accepts and never filters, searches or
// paginates client-side: the server already does, and doing it twice would
// make a paginated list wrong.

/** A navigable statistics view's URL slug. */
export type ViewName =
  | "state-board"
  | "spend"
  | "spend-stages"
  | "reviewers"
  | "flow-health"
  | "self-review"
  | "agent-roles";

export const VIEW_NAMES: readonly ViewName[] = [
  "state-board",
  "spend",
  "spend-stages",
  "reviewers",
  "flow-health",
  "self-review",
  "agent-roles",
];

/** The "cost-per-change" statistics endpoint slug -- not a navigable
 * `ViewName`, but still a server view that can be scoped to one change's own
 * aggregate, so `fetchStatsView` keeps accepting it alongside `ViewName`. */
type CostPerChangeViewSlug = "cost-per-change";

/** The statistics endpoint the "flow-health" view reads -- one row per
 * guard in the window (internal/api/health.go's guard-health) -- not a
 * navigable view of its own. */
export type HealthViewSlug = "guard-health";

/** The statistics endpoints the "spend" view reads besides
 * weekly-model-effort-costs -- none is a navigable view of its own. */
export type SpendViewSlug = "weekly-costs" | "daily-costs" | "trend";

/** The statistics endpoint Spend over time's model·effort chart reads
 * -- not a navigable view of its own. */
export type WeeklyModelEffortViewSlug = "weekly-model-effort-costs";

/** The statistics endpoints the "spend-stages" view reads -- neither is a
 * navigable view of its own. */
export type SpendStagesViewSlug = "stage-leaderboard" | "role-costs";

/** The statistics endpoint Reviewers' Dynamics section reads besides
 * reviewers -- not a navigable view of its own. */
export type ReviewDynamicsViewSlug = "review-dynamics";

/** Every slug GET /api/v1/stats/{view} is called with from this client. */
/** Agent roles reads its own endpoint (fetchRoles), never /api/v1/stats/{view}. */
export type StatsViewSlug =
  | Exclude<ViewName, "agent-roles" | "spend" | "spend-stages">
  | SpendViewSlug
  | SpendStagesViewSlug
  | CostPerChangeViewSlug
  | HealthViewSlug
  | ReviewDynamicsViewSlug
  | WeeklyModelEffortViewSlug;

/**
 * Parameters every statistics view accepts. The server requires both "from"
 * and "to" (a view with no period is unbounded), so they are required here.
 */
export type ReviewKind = "initial" | "rerun";

export interface StatsViewParams {
  from: Date;
  to: Date;
  /** Restrict to one project; omitted aggregates across every project. */
  project?: string;
  /**
   * Per-repository breakdown, honoured only on "cost-per-change" together with
   * "change", "command" and "stage"; the server answers 400 elsewhere.
   */
  breakdown?: "repo";
  /**
   * Scopes the view to one change; required with breakdown. "change" alone
   * filters cost-per-change server-side to that change's rows, and other views
   * accept it with no effect.
   */
  change?: string;
  /** Restrict to one model's own stage runs; rejected by the server on
   * "state-board", whose rows are changes rather than stage runs. */
  model?: string;
  /** Ask stage-leaderboard or weekly-costs for its per-project spend, reviewers for its per-project dispatch count, or guard-health for its per-project guard-run count (`projects=1`). */
  projects?: boolean;
  /** Restrict reviewers or review-dynamics to the panel's first round (`initial`) or its fix-round re-runs (`rerun`); omitted counts both. */
  kind?: ReviewKind;
  /**
   * With breakdown and change, names the exact cost-per-change row (one per
   * project, change, command and stage) to break down. Both are required:
   * naming the change alone would sum every stage's runs together.
   */
  command?: string;
  stage?: string;
}

/** The envelope every statistics view answers with. */
export interface StatsResponse<Row = unknown, Project = ProjectSpend> {
  view: StatsViewSlug;
  /** RFC 3339, the period actually applied -- echoed back, not merely the request's raw string. */
  from: string;
  to: string;
  project?: string;
  /** Echoed back only when a model restriction was applied to this request. */
  model?: string;
  boundaryConvention: string;
  /**
   * False when the requested period lies entirely before this store's earliest
   * recorded stage run -- "not recorded", distinct from "recorded as zero".
   */
  recorded: boolean;
  /**
   * True when stage runs exist for this period and scope but none carries a
   * measurement, unlike `recorded: false` and a measured zero, so a UI must
   * render it as its own state. Only ever true when `recorded` is also true.
   */
  unmeasured: boolean;
  /**
   * Stage runs in scope that recorded no model, present only under a model
   * restriction: absent means "no filter", so check for the key's presence
   * (0 is a real value).
   */
  excludedNoModel?: number;
  /**
   * Each project's spend on `stage-leaderboard` and `weekly-costs` (ordered by
   * spend), its dispatches on `reviewers` (`ReviewerProject`), its guard runs,
   * helpers excluded, on `guard-health` (`GuardProject`). The spend list ignores `project`.
   */
  projects?: Project[];
  rows: Row;
}

/** Mirrors projectSpendDTO (internal/api/stats.go): one project's spend in the window. */
export interface ProjectSpend {
  projectKey: string;
  totalCostUsd: number;
}

/** Raised for every non-2xx response. `code` is set only for the handful of machine-distinguishable errors the server names (e.g. an undocumented stage). */
export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

// --- statistics view row DTOs ---
//
// Each mirrors its Go counterpart in internal/api/stats.go field-for-field: a
// field typed `| null` is an explicit JSON `null` when unmeasured, and a UI
// must render it as "unavailable", never zero.

/** Mirrors stateBoardRowDTO. */
export interface PlanTask {
  n: number;
  title: string;
  state: "done" | "in progress" | "pending";
  /** A /flow-interactive request's outcome, short landed or pushed commit and brainstorm reason; each absent when unset. */
  outcome?: "landed" | "handed-off" | "answered" | "dropped";
  commit?: string;
  reason?: string;
  /** A dropped request's stored why. */
  dropReason?: string;
}

/** Mirrors store.ActiveDispatch: a dispatch begun and not yet ended. */
export interface ActiveSubagent {
  role: string;
  taskId?: string;
  key?: string;
  /** The server's words for the work; `kind`, `round`, `part` and `slot` say what it is (records.Dispatch). */
  label: string;
  kind: string;
  round?: number;
  part?: string;
  slot?: string;
  model: string;
  modelVersion?: string;
  effort?: string;
  startedAt: string;
  /** Run by the main session itself, not a subagent. */
  inline?: boolean;
}

export interface StateBoardRow {
  projectKey: string;
  name: string;
  state: string;
  updatedAt: string;
  updatedBy: string;
  nextCommand: string;
  /** Whole-life run totals (store.LiveStateRow). */
  runCount: number;
  costUsd: number;
  /** Cost of the stage runs started within the last 24h, 7d and 30d. */
  cost24h: number;
  cost7d: number;
  cost30d: number;
  /** The open stage run and the done-task count; each absent when the store has none. */
  currentStage?: string;
  currentStageStartedAt?: string;
  /** The latest stage run, open or not; lastStageEndedAt is absent while it is open. */
  lastStage?: string;
  lastStageEndedAt?: string;
  doneTasks?: number;
  /** An unfinished change's plan tasks, and its running subagents; each absent when empty. */
  tasks?: PlanTask[];
  subagents?: ActiveSubagent[];
  /** Dispatches begun since the open stage started, ended or not. */
  openStageDispatches?: number;
  /** The command of the change's latest stage run; tasks are its requests when it is /flow-interactive. */
  command?: string;
  /** Main's highest review-panel round and reviewer dispatches, then the self-review's (store.LiveStateRow). */
  fixRounds: number;
  reviewerRuns: number;
  selfReviewFixRounds: number;
  selfReviewReviewerRuns: number;
  /** Main's review-panel rounds, and those that ran every slot its widest round did. */
  panelRuns: number;
  fullPanelRuns: number;
  /** Main's panel findings by severity. */
  critical: number;
  important: number;
  minor: number;
}

/** Mirrors costPerChangeRowDTO. */
export interface CostPerChangeRow {
  projectKey: string;
  changeName: string;
  command: string;
  stage: string;
  runCount: number;
  measuredRuns: number;
  totalTokensInput: number | null;
  meanTokensInput: number | null;
  totalCostUsd: number | null;
  totalDurationMs: number | null;
  mainTokens: number | null;
  sidechainTokens: number | null;
}

/** Mirrors stageLeaderboardRowDTO. */
export interface StageLeaderboardRow {
  command: string;
  stage: string;
  runCount: number;
  meanCostUsd: number;
  medianCostUsd: number;
  p90CostUsd: number;
  totalCostUsd: number;
  /** Mirrors stageLeaderboardRowDTO's main figures: null when no run of the
   * stage yields one. */
  mainCostUsd: number | null;
  mainSharePct: number | null;
}

/** Mirrors guardHealthDTO (internal/api/health.go): one guard's runs in the
 * window and project, flow-guard's helper commands left out. `lastFiredAt`
 * is the last fired run's instant, null when the guard never fired. */
export interface GuardHealthRow {
  guard: string;
  runs: number;
  fired: number;
  cannotAnswer: number;
  medianMs: number;
  totalMs: number;
  lastFiredAt: string | null;
  /** A helper command refuses nothing: its fire columns mean nothing. */
  helper?: boolean;
  /** The guard that mostly ran this one inside its own run, if any. */
  parent?: string;
}

/** Mirrors projectGuardRunsDTO: one project's guard-run count in the window. */
export interface GuardProject {
  projectKey: string;
  runs: number;
}

/** Mirrors selfReviewRowDTO. `commitUrl` is "" unless the finding is
 * `fixed` and the daemon knows its checkout's GitHub commit base. */
export interface SelfReviewRow {
  id: number;
  recordedAt: string;
  project: string;
  change: string;
  angle: string;
  note: string;
  disposition: "fixed" | "filed" | "declined" | "noted" | "suggested";
  ref: string;
  severity: string;
  /** The finding's full markdown body: what, why, how, definition of done, evidence. */
  detail: string;
  /** A suggestion's review state; empty on every other disposition. */
  reviewStatus: "" | "to-review" | "approved" | "declined";
  /** The operator's note on an approve or decline; empty when none. */
  reason: string;
  /** The finding's theme tag and S/M/L effort, empty when it carries none. */
  theme: string;
  effort: string;
  commitUrl: string;
  /** An enriched finding's decision fields (its note is the title); absent on an older row.
   * recurrence counts the project's earlier findings naming one of its files. */
  kind?: "fix" | "cut" | "simplify";
  impact?: string;
  evidence?: string;
  rootCause?: string;
  proposal?: string;
  files?: string[];
  recurrence?: number;
}

/** Mirrors trendChangeDTO: one finished change -- the Wednesday week (UTC
 * date) it finished in, its first stage run's command, its project and its
 * whole-life cost. */
export interface TrendChange {
  week: string;
  command: string;
  projectKey: string;
  costUsd: number;
}

/** Mirrors weeklyCostPointDTO: one Wednesday-to-Wednesday week, null
 * where the week carries no costed run in that category. */
export interface WeeklyCostPoint {
  week: string;
  overallUsd: number | null;
  planningUsd: number | null;
  implementationUsd: number | null;
  reviewUsd: number | null;
  selfReviewUsd: number | null;
  visualVerifyUsd: number | null;
  otherUsd: number | null;
}

/** Mirrors weeklyModelEffortPointDTO: one week's cost for one model and
 * effort -- a dispatch effort, "default", or "session". */
export interface WeeklyModelEffortPoint {
  week: string;
  model: string;
  effort: string;
  costUsd: number;
}

/** One value of one Review dynamics series in one bucket (YYYY-MM-DD). */
export interface DynamicsPoint {
  bucket: string;
  metric: string;
  series: string;
  value: number;
  /** The changes or dispatches the value is normalised by. */
  basis: number;
}

/** One slot × model · effort heatmap cell's dispatches and findings. */
export interface HeatCell {
  slot: string;
  model: string;
  effort: string;
  dispatches: number;
  critical: number;
  important: number;
  minor: number;
}

/** The verdict tiles' values over a whole range. */
export interface DynamicsSummary {
  findingsPerChange: number;
  criticalImportantPerChange: number;
  meanFixRounds: number;
  implFindingsPerTask: number | null;
  vvFirstPassShare: number | null;
  changes: number;
}

/** The "review-dynamics" view's rows: one object, not an array. */
export interface ReviewDynamicsRows {
  bucket: "day" | "week";
  series: DynamicsPoint[];
  heat: HeatCell[];
  previousHeat: HeatCell[];
  heatVersion: HeatCell[];
  previousHeatVersion: HeatCell[];
  summary: DynamicsSummary;
  previousSummary: DynamicsSummary;
  projects: string[];
}

/** Mirrors reviewerRowDTO. */
export interface ReviewerRow {
  slot: string;
  experimental: boolean;
  description: string;
  dispatches: number;
  changes: number;
  critical: number;
  important: number;
  minor: number;
  /** Summed priced spend of the slot's dispatches; a bundle's cost split evenly across its roles. */
  costUsd: number;
  pricedDispatches: number;
  /** Findings whose status starts `withdrawn`, excluded from critical/important/minor. */
  withdrawn: number;
}

/** Mirrors projectDispatchesDTO: one project's reviewer dispatch count in the window. */
export interface ReviewerProject {
  projectKey: string;
  dispatches: number;
}

/**
 * Builds the query string for GET /api/v1/stats/{view} from params, sending only
 * parameters internal/api/stats.go's statsQueryParams allowlist accepts.
 */
export function buildStatsViewQuery(params: StatsViewParams): URLSearchParams {
  if (params.breakdown === "repo" && !params.change) {
    throw new Error('breakdown "repo" requires a "change" parameter naming the change to break down');
  }
  // "change" alone (no breakdown) is valid. command and stage come only with
  // breakdown "repo" and change, both or neither: the server answers 400 to a
  // half-scoped request, so it is refused before being sent.
  if (params.breakdown === "repo" && (!params.command || !params.stage)) {
    throw new Error('breakdown "repo" requires both a "command" and a "stage" parameter naming the row to break down');
  }
  if ((params.command || params.stage) && params.breakdown !== "repo") {
    throw new Error('"command"/"stage" are only meaningful together with breakdown "repo"');
  }

  const qs = new URLSearchParams();
  qs.set("from", params.from.toISOString());
  qs.set("to", params.to.toISOString());
  if (params.project) {
    qs.set("project", params.project);
  }
  if (params.breakdown) {
    qs.set("breakdown", params.breakdown);
  }
  if (params.change) {
    qs.set("change", params.change);
  }
  if (params.command) {
    qs.set("command", params.command);
  }
  if (params.stage) {
    qs.set("stage", params.stage);
  }
  if (params.model) {
    qs.set("model", params.model);
  }
  if (params.projects) {
    qs.set("projects", "1");
  }
  if (params.kind) {
    qs.set("kind", params.kind);
  }
  return qs;
}

async function handleResponse<T>(res: Response): Promise<T> {
  if (!res.ok) {
    let message = res.statusText;
    let code: string | undefined;
    try {
      const body = (await res.json()) as { error?: string; code?: string };
      if (body.error) {
        message = body.error;
      }
      code = body.code;
    } catch {
      // Body wasn't JSON (or was empty) -- fall back to statusText.
    }
    throw new ApiError(res.status, message, code);
  }
  if (res.status === 204) {
    return undefined as T;
  }
  return (await res.json()) as T;
}

async function getJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, { ...init, method: "GET" });
  return handleResponse<T>(res);
}

/** GET /api/v1/stats/role-costs (internal/api/rolecosts.go): each allowed-pairs
 * role's dispatches in the period, costliest first, and the weekly spend per role. */
export interface RoleCostsResult {
  roles: {
    role: string;
    group: string;
    dispatches: number;
    /** Dispatches carrying a cost. */
    priced: number;
    failed: number;
    costUSD: number;
    /** Every ended dispatch's span summed; parallel agents add up. */
    agentSeconds: number;
    medianSeconds: number;
    pairs: { pair: string; costUSD: number; dispatches: number }[];
  }[];
  weeks: { week: string; roles: Record<string, number> }[];
}

/** GET /api/v1/stats/{view}?from=&to=&project=&breakdown=&change= --
 * `role-costs` answers its raw RoleCostsResult, every other view the envelope. */
export async function fetchStatsView(view: "role-costs", params: StatsViewParams, init?: RequestInit): Promise<RoleCostsResult>;
export async function fetchStatsView<Row = unknown, Project = ProjectSpend>(
  view: StatsViewSlug,
  params: StatsViewParams,
  init?: RequestInit,
): Promise<StatsResponse<Row, Project>>;
export async function fetchStatsView(view: StatsViewSlug, params: StatsViewParams, init?: RequestInit): Promise<unknown> {
  const qs = buildStatsViewQuery(params);
  return getJSON<unknown>(`/api/v1/stats/${view}?${qs.toString()}`, init);
}

/** GET /api/v1/projects -- every registered project key, in key order. */
export async function fetchProjects(init?: RequestInit): Promise<string[]> {
  return (await getJSON<{ projects: string[] }>("/api/v1/projects", init)).projects;
}

/**
 * Mirrors internal/api/stats.go's stageRunDTO field for field. `metrics` stays
 * `unknown`: it is an open JSONB bag, read defensively key by key in metrics.ts.
 */
export interface StageRunDTO {
  stageRunId: number;
  repoRoot?: string;
  harness: string;
  sessionId?: string;
  command: string;
  stage: string;
  attempt: number;
  startedAt: string;
  endedAt?: string;
  outcome?: string;
  metrics?: unknown;
  /** The /flow-interactive request the run worked on. */
  request?: number;
}

/**
 * One dispatch's share of a stage run: metrics bag key `dispatches.<agentId>`
 * (internal/harvest.DispatchBucket). Unknown fields are omitted, never `""` or
 * `0`. `costUsd` is that key's `cost_usd`, priced by the server.
 */
export interface DispatchRow {
  agentId: string;
  agentType?: string;
  description?: string;
  model?: string;
  tokens?: number;
  costUsd?: number;
}

/** The fields the run view reads of a records.Dispatch, the run record's dispatch row. */
export interface RecordDispatch {
  id: number;
  /** The harness's subagent id, which keys the dispatch's priced bucket in its stage run's metrics. */
  agentId?: string;
  key?: string;
  taskId?: string;
  role: string;
  /** The server's words for the work; `kind`, `round`, `part` and `slot` say what it is (records.Dispatch). */
  label: string;
  kind: string;
  round?: number;
  part?: string;
  /** The review-panel slot, where the role is a panel slot. */
  slot?: string;
  model: string;
  effort?: string;
  outcome?: string;
  /** Why a blocked outcome happened. */
  cause?: string;
  startedAt: string;
  endedAt?: string;
  /** The harvester's figures: the exact model, and an inline row's real effort (its own column records "default"). */
  metrics?: { modelVersion?: string; effort?: string; cost_usd?: number };
}

/** GET /api/v1/records/{project}/{change} -- the change's run record; the run view reads its dispatches. */
export interface HeadlessRow {
  role: string;
  model: string;
  effort: string;
  costUSD: number | null;
  durationMS: number;
  recordedAt: string;
}

/** The header totals over the change's cost-per-change rows: a metric no row carries is null, never 0. */
export interface RunSummary {
  runCount: number;
  measuredRuns: number;
  totalCostUsd: number | null;
  totalTokensInput: number | null;
  totalDurationMs: number | null;
  mainTokens: number | null;
  sidechainTokens: number | null;
}

/** One role line of a work panel: its dispatches' count, model · effort mix and summed cost. */
export interface RunRoleCost {
  role: string;
  count: number;
  models: string;
  /** Why the line has no cost: "inline", "never ran", "no agent id" or "—". */
  unpriced: string;
  effortUnknown: boolean;
  cost: number | null;
  failures: { key?: string; agentId?: string; role: string; outcome: string; cause?: string }[];
  running: boolean;
}

/** One work panel's header cost and the lines under it, which add up to it. */
export interface PanelCost {
  cost: number | null;
  planner: { count: number; models: string; cost: number | null; running: boolean } | null;
  roles: RunRoleCost[];
  /** Agents with no dispatch row, in one line. */
  unrecorded: { count: number; models: string; cost: number } | null;
  headless: { role: string; count: number; models: string; cost: number | null }[];
  unattributed: number | null;
  main: number | null;
}

/**
 * A dispatch as a step of the phase whose stage run it ran under: the index of
 * its row in the payload's dispatches; effort is the one it really ran on.
 */
export interface PhaseStep {
  dispatch: number;
  stage: string;
  effort?: string;
}

/** GET /api/v1/runs/{project}/{change} -- everything the run page shows for one change. */
export interface RunDetailResponse {
  stageRuns: StageRunDTO[];
  summary: RunSummary;
  stateBoard: StateBoardRow | null;
  decisions: { decision: Decision }[];
  steps: ChangeStep[];
  dispatches: RecordDispatch[];
  headless: HeadlessRow[];
  findings: SelfReviewFinding[];
  costs: {
    main: PanelCost;
    selfReview: PanelCost;
    /** The change's dispatches in a phase, by start, as references to their rows, each with its stage run's stage and the effort it ran on. */
    steps: PhaseStep[];
    /** Each model alias the rows carry, named by its version (`opus` -> `opus 5.5`). */
    models: Record<string, string>;
  };
  /** Each secondary read that failed and left its section empty; polling goes on until none is. */
  degraded: string[];
}

/** GET /api/v1/runs/{project}/{change} -- one change's run page in one read. */
export function getRun(project: string, change: string, init?: RequestInit): Promise<RunDetailResponse> {
  return getJSON<RunDetailResponse>(`/api/v1/runs/${encodeURIComponent(project)}/${encodeURIComponent(change)}`, init);
}

/** Mirrors records.SelfReviewFinding. */
export interface SelfReviewFinding {
  id: number;
  change: string;
  angle: string;
  note: string;
  disposition: SelfReviewRow["disposition"];
  ref?: string;
  recordedAt: string;
}

/** GET /api/v1/stages?command= -- the command's stage keys in the order a run marks them. */
export function listStages(command: string, init?: RequestInit): Promise<{ stages: string[] }> {
  return getJSON<{ stages: string[] }>(`/api/v1/stages?command=${encodeURIComponent(command)}`, init);
}

/** GET /api/v1/slots (internal/api/slots.go): the review-panel slots, retired ones included, in name order. */
export function fetchSlots(init?: RequestInit): Promise<{ slots: string[] }> {
  return getJSON<{ slots: string[] }>("/api/v1/slots", init);
}

/** GET /api/v1/guards (internal/api/guards.go): the Flow guards panels in order, and what each guard does. */
export interface GuardMeta {
  groups: { title: string; note: string; guards: string[] }[];
  guards: Record<string, { does: string; approved: boolean }>;
}

export function fetchGuards(init?: RequestInit): Promise<GuardMeta> {
  return getJSON<GuardMeta>("/api/v1/guards", init);
}

/** One row of GET /api/v1/roles: a leading `main` entry, then every role of
 * the roles table with its pairs from flowd's store -- base
 * (always admitted) and opt-in (on an operator grant). */
export interface RoleEntry {
  role: string;
  base: string[];
  optin: string[];
  group: string;
  does: string;
}

/** GET /api/v1/roles */
export function fetchRoles(init?: RequestInit): Promise<RoleEntry[]> {
  return getJSON<RoleEntry[]>("/api/v1/roles", init);
}

/** A pair the store accepts: `<model>/<agent>[@<effort>]` (store.ValidPair). */
export const PAIR_SHAPE = /^[a-z][a-z0-9.-]*\/[A-Za-z][A-Za-z0-9._-]*(@[a-z]+)?$/;

async function sendJSON(method: string, path: string, body?: unknown): Promise<void> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  await handleResponse<unknown>(res);
}

/** One page of the Self-review dashboard's list, with the list's total and the suggestion counts by status. */
export interface SelfReviewPage {
  total: number;
  toReview: number;
  approved: number;
  declined: number;
  fixed: number;
  /** Findings of the project's whole corpus by theme, not the page's. */
  themeCounts: Record<string, number>;
  limit: number;
  offset: number;
  rows: SelfReviewRow[];
}

/** GET /api/v1/stats/self-review-findings -- one page only, never every row. */
export function fetchSelfReviewPage(
  p: { from: Date; to: Date; project?: string; show: "fixed" | "to-review"; status?: string; limit: number; offset: number },
  init?: RequestInit,
): Promise<SelfReviewPage> {
  const q = new URLSearchParams({ from: p.from.toISOString(), to: p.to.toISOString(), show: p.show, limit: String(p.limit), offset: String(p.offset) });
  if (p.project) q.set("project", p.project);
  if (p.status) q.set("status", p.status);
  return getJSON<SelfReviewPage>(`/api/v1/stats/self-review-findings?${q}`, init);
}

/** PATCH /api/v1/self-review/{project}/findings/{id}/review -- approve or decline a suggested finding. */
export function reviewSelfReviewFinding(project: string, id: number, status: "to-review" | "approved" | "declined", reason = ""): Promise<void> {
  return sendJSON("PATCH", `/api/v1/self-review/${encodeURIComponent(project)}/findings/${id}/review`, { status, reason });
}

/** POST /api/v1/policy/roles -- saves several roles' pairs at once. */
export function postRolesEdit(roles: Record<string, { base: string[]; optin: string[] }>): Promise<void> {
  return sendJSON("POST", "/api/v1/policy/roles", { roles });
}

/** The account's cumulative weekly-quota % at one instant, snapshotted hourly from the status line. */
export interface QuotaSnapshot {
  /** RFC 3339 instant. */
  takenAt: string;
  pct: number;
}

/** GET /api/v1/quota-snapshots?from=&to= -- the snapshots taken in [from, to), in time order. */
export function getQuotaSnapshots(from: string, to: string, init?: RequestInit): Promise<QuotaSnapshot[]> {
  return getJSON(`/api/v1/quota-snapshots?${new URLSearchParams({ from, to }).toString()}`, init);
}

/** GET /api/v1/policy -- every role's allowed pairs, `<model>/<agent type>[@effort]`. */
export function getPolicy(): Promise<Record<string, { base: string[]; optin: string[] }>> {
  return getJSON("/api/v1/policy");
}

/** One item of a run's step list. */
export interface ChangeStep {
  id: string;
  title: string;
  status: "pending" | "in_progress" | "done" | "skipped" | "failed";
  detail?: string;
  dynamic?: boolean;
}

