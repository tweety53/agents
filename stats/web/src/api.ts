import type { Decision } from "./components/DecisionsPanel";
// api.ts is the typed client for flowd's HTTP surface (stats/internal/api).
// It carries exactly the parameters the server actually accepts --
// "from"/"to"/"project"/"breakdown"/"change"/"command"/"stage"/"model" on
// the statistics views, and "q"/"sort"/"limit"/"offset" plus arbitrary
// allowlisted filter fields on the two list endpoints -- and nothing
// more. It deliberately does not filter, sort, search or paginate
// anything client-side: the server already does that work
// (internal/store's query allowlist), and doing it twice is exactly what
// would make a paginated list wrong, per this task's own non-negotiable
// requirement.
//
// queryFields.json (imported below) is the server's own field vocabulary
// for SortKey.field and ListQuery.filters, not a hand-typed guess at it:
// stats/internal/store/queryfields_test.go writes
// store.AllowedChangeFields()/AllowedStageRunFields() to that file and
// fails when it disagrees with the committed copy (the same
// generated-fixture-plus-drift-test discipline
// internal/harvest/wireshape_test.go already uses for the metrics wire
// shape). Task 26's defect -- ChangeVariable.tsx and useRunDetail.ts
// sorting by "updatedAt"/"startedAt", DTO field names the server's
// allowlist has never accepted (it takes "updated_at"/"started_at") --
// was exactly a private copy of this vocabulary going stale; importing it
// here instead closes that gap for every future call site, not just
// these two.
import queryFields from "./testdata/queryFields.json";

/** Every field name GET /api/v1/changes accepts in a Filter or a SortKey,
 * mirrored from store.AllowedChangeFields() via queryFields.json -- see
 * this file's header comment. */
export const CHANGE_QUERY_FIELDS: readonly string[] = queryFields.changeFields;

/** Every field name GET /api/v1/stage-runs accepts in a Filter or a
 * SortKey, mirrored from store.AllowedStageRunFields() via
 * queryFields.json -- see this file's header comment. */
export const STAGE_RUN_QUERY_FIELDS: readonly string[] = queryFields.stageRunFields;

/** One of the four surviving statistics views' URL slugs (design.md's
 * `stats-ui-cut`: `CostPerChange`, `ModelComparison`, `PanelEconomics` and
 * `ReworkRate` were cut). */
export type ViewName =
  | "state-board"
  | "stage-leaderboard"
  | "trend"
  | "weekly-costs"
  | "daily-costs"
  | "reviewers"
  | "flow-health"
  | "self-review"
  | "confidence"
  | "review-dynamics"
  | "role-costs"
  | "agent-roles";

export const VIEW_NAMES: readonly ViewName[] = [
  "state-board",
  "stage-leaderboard",
  "trend",
  "weekly-costs",
  "daily-costs",
  "reviewers",
  "flow-health",
  "self-review",
  "confidence",
  "review-dynamics",
  "role-costs",
  "agent-roles",
];

/** The "cost-per-change" statistics endpoint slug -- not a navigable
 * `ViewName` (its standalone dashboard was cut, design.md's `stats-ui-cut`),
 * but still called directly by `useRunDetail.ts` for a change's own
 * aggregate, so `fetchStatsView` keeps accepting it alongside `ViewName`. */
type CostPerChangeViewSlug = "cost-per-change";

/** The statistics endpoint the "flow-health" view reads -- one row per
 * guard in the window (internal/api/health.go's guard-health) -- not a
 * navigable view of its own. */
export type HealthViewSlug = "guard-health";

/** The statistics endpoint the Weekly costs view's model·effort chart reads
 * (decision model-effort-view) -- not a navigable view of its own. */
export type WeeklyModelEffortViewSlug = "weekly-model-effort-costs";

/** Every slug GET /api/v1/stats/{view} is called with from this client. */
/** Agent roles reads its own endpoint (fetchRoles), never /api/v1/stats/{view}. */
export type StatsViewSlug = Exclude<ViewName, "agent-roles" | "confidence"> | CostPerChangeViewSlug | HealthViewSlug | WeeklyModelEffortViewSlug;

/**
 * Parameters every statistics view accepts. "from" and "to" are both
 * required by the server (internal/api/stats.go's parsePeriodAndProject) --
 * a view with no period is not a smaller request, it is a different,
 * unbounded one the server does not offer -- so they are required here
 * too, rather than left optional and rejected only at the network hop.
 */
export interface StatsViewParams {
  from: Date;
  to: Date;
  /** Restrict to one project; omitted aggregates across every project. */
  project?: string;
  /**
   * Per-repository breakdown. The server honours this only on
   * "cost-per-change", and only together with "change", "command" and
   * "stage" -- see design.md's API section ("The per-repository breakdown
   * is available on cost-per-change alone"). Requesting it elsewhere is
   * rejected by the server with 400; buildStatsViewQuery rejects the same
   * shape client-side, before a request is even sent, since the rule is
   * fixed and known here.
   */
  breakdown?: "repo";
  /**
   * Scopes the view to one change. Required together with breakdown --
   * see breakdown's own doc comment -- but also meaningful on its own on
   * "cost-per-change": the server accepts "change" alone there, filtering
   * to that one change's own rows server-side (internal/api/stats.go's
   * rowsFor, task 21 step 5), which is what useRunDetail.ts relies on
   * instead of fetching every change in the project and filtering
   * client-side. Sending "change" alone to a view other than
   * cost-per-change is accepted by the server and simply has no effect,
   * the same way "breakdown" itself does on every view but cost-per-change.
   */
  change?: string;
  /** Restrict to one model's own stage runs; rejected by the server on
   * "state-board", whose rows are changes rather than stage runs
   * (the stats-views requirement "A model restriction on the live
   * state board"). */
  model?: string;
  /** Ask stage-leaderboard or weekly-costs for its per-project spend, reviewers for its per-project dispatch count, or guard-health for its per-project guard-run count (`projects=1`). */
  projects?: boolean;
  /**
   * The command and stage naming the exact cost-per-change *row* to break
   * down -- required together with breakdown and change, both of them,
   * never one alone. cost-per-change's own rows are grouped by
   * (project, change, command, stage) -- one row per stage
   * (internal/api/stats.go's costPerChangeByRepo doc comment) -- and a
   * request naming the change but not the row would sum every stage's
   * runs together, which is exactly what let two differently-costed rows
   * of the same change render the identical, unreconciling breakdown
   * (post-commit review finding F1, reproduced live against a seeded
   * database). Requiring both here, before a request is even sent, keeps
   * that mistake from being reachable from this client at all.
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
   * False when the requested period lies entirely before this store's
   * earliest recorded stage run -- "not recorded", distinct from "recorded
   * as zero" (design.md, "Starting empty"; the "absence of history"
   * requirement in the stats-views requirement).
   */
  recorded: boolean;
  /**
   * The third arm of the absence distinction (design.md, "the third arm
   * of the absence distinction"): true when stage runs exist for this
   * period and scope, but not one of them carries a measurement --
   * distinct from `recorded: false` ("no runs exist for this period at
   * all") and distinct from a view whose rows carry a real, measured
   * zero. Only ever true when `recorded` is also true -- a period that
   * predates any telemetry is reported through `recorded` alone. A UI
   * must render this as its own state, never folding it into either
   * neighbour: that collapse is exactly the defect task 5 exists to
   * close (a recording misconfiguration read as a quiet week).
   */
  unmeasured: boolean;
  /**
   * How many stage runs in scope recorded no model at all, present only
   * when a model restriction was applied -- absent means "no filter",
   * never "zero were excluded" (task 21, step 3), so a UI reading this
   * must check for the key's presence, not just truthiness (0 is a real,
   * meaningful value here).
   */
  excludedNoModel?: number;
  /**
   * Present on `stage-leaderboard` and `weekly-costs` only: each project with costed stage runs
   * in the window and its spend, ordered by spend, computed ignoring the
   * `project` parameter (decision leaderboard-project-chips-with-spend).
   * On `reviewers`, each project with reviewer dispatches in the window and
   * its dispatch count (`ReviewerProject`, decision reviewers-projects-dispatch-count).
   * On `guard-health`, each project with guard runs in the window and its
   * run count, helpers excluded (`GuardProject`, decision guard-health-projects-param).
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

/** Query parameters the two list endpoints (changes, stage-runs) share, mirrored from internal/api's parseChangeQuery / parseStageRunQuery. */
export interface SortKey {
  field: string;
  desc?: boolean;
}

export interface ListQuery {
  /** Free-text term, matched across each endpoint's identity fields. */
  q?: string;
  /** Sort keys applied in order; each becomes "-field" server-side when desc. */
  sort?: SortKey[];
  limit?: number;
  offset?: number;
  /**
   * Equality filters, field name to value -- resolved (or rejected) by
   * the server's own allowlist (internal/store/query.go). This client
   * invents no filtering of its own: every field here is sent as-is and
   * the server decides whether it is known.
   */
  filters?: Record<string, string>;
}

/** Reserved list-query parameter names a filter field must not collide with -- the same set internal/api's reservedQueryParams guards server-side. */
const RESERVED_LIST_PARAMS: ReadonlySet<string> = new Set(["q", "sort", "limit", "offset"]);

export interface RepoDTO {
  repoRoot: string;
  mergeBase?: string;
}

/** Mirrors internal/api/changes.go's changeDTO -- the wire shape GET and PUT exchange. */
export interface ChangeDTO {
  projectKey: string;
  name: string;
  state: string;
  branch?: string;
  worktrees?: unknown;
  artifactUrl?: string;
  jiraIssue?: string;
  planningEffort?: string;
  models?: unknown;
  reviewPanelRoster?: string;
  prUrl?: string;
  repos?: RepoDTO[];
  mainCheckoutPath?: string;
  updatedAt: string;
  updatedBy: string;
}

export interface ListChangesResponse {
  total: number;
  changes: ChangeDTO[];
}

// --- statistics view row DTOs ---
//
// Every type below mirrors its Go counterpart in internal/api/stats.go
// field-for-field, including nullability: a field typed `| null` there
// carries an explicit JSON `null` when unmeasured (no `omitempty` on the Go
// side, per that file's own header comment), and a UI reading it must
// render that null as "unavailable" rather than coercing it to zero -- the
// same absence-is-not-a-value rule the metrics bag draws, carried through
// to the wire and now to the view layer.

/** Mirrors stateBoardRowDTO. */
export interface PlanTask {
  n: number;
  title: string;
  state: "done" | "in progress" | "pending";
  /** A /flow-interactive request's outcome, short landed commit and brainstorm reason (KAN-1061); each absent when unset. */
  outcome?: "landed" | "answered" | "dropped";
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
  /** The change's first and latest task-count observations (KAN-415); absent
   * when the change was never observed -- absence, never a zero. */
  plannedTasks?: number;
  currentTasks?: number;
  /** Whole-life run totals (store.LiveStateRow). */
  runCount: number;
  costUsd: number;
  /** Cost of the stage runs started within the last 24h, 7d and 30d. */
  cost24h: number;
  cost7d: number;
  cost30d: number;
  wallClockMs: number;
  errors: number;
  /** The open stage run, the done-task count and the open run's session
   * activity; each absent when the store has none. */
  currentStage?: string;
  currentStageStartedAt?: string;
  /** The latest stage run, open or not; lastStageEndedAt is absent while it is open. */
  lastStage?: string;
  lastStageEndedAt?: string;
  doneTasks?: number;
  /** An unfinished change's plan tasks, and its running subagents; each absent when empty. */
  tasks?: PlanTask[];
  /** The self-review's own plan (self-review-<name>), absent when it has none. */
  selfReviewTasks?: PlanTask[];
  subagents?: ActiveSubagent[];
  /** When the session last wrote to its transcript; absent for a finished change. */
  sessionSeenAt?: string;
  /** Dispatches begun since the open stage started, ended or not. */
  openStageDispatches?: number;
  activity?: 'working' | 'question' | 'permission' | 'idle' | 'ended';
  activityDetail?: string;
  activitySince?: string;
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
  /** Main's panel findings, then the self-review's graded findings, by severity. */
  critical: number;
  important: number;
  minor: number;
  selfReviewCritical: number;
  selfReviewImportant: number;
  selfReviewMinor: number;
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
   * stage yields one (decision leaderboard-main-columns). */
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
  blastRadius: number | null;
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

/** The "review-dynamics" view's rows: one object, not an array (KAN-1046). */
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
 * Builds the query string for GET /api/v1/stats/{view} from params, exactly
 * the parameters internal/api/stats.go's statsQueryParams allowlist accepts
 * ("from", "to", "project", "breakdown", "change", "command", "stage") and
 * no others.
 *
 * Exported (not just used internally) so a caller -- and this file's own
 * tests -- can assert the constructed query directly, without needing a
 * network layer in the loop.
 */
export function buildStatsViewQuery(params: StatsViewParams): URLSearchParams {
  if (params.breakdown === "repo" && !params.change) {
    throw new Error('breakdown "repo" requires a "change" parameter naming the change to break down');
  }
  // "change" alone (no breakdown) is meaningful too -- task 21, step 5:
  // the server accepts it on cost-per-change to scope the view to one
  // change, server-side, which is what useRunDetail.ts relies on. Only
  // the breakdown=repo pairing rule below stays fixed: command and stage
  // still require breakdown "repo" together with change, never change
  // alone.
  // command and stage name the exact row breakdown=repo scopes to
  // (internal/api/stats.go requires both alongside change -- see
  // StatsViewParams's own doc comment for why "change" alone is not
  // enough). Both or neither: a request naming one but not the other is
  // exactly the half-scoped shape the server now rejects with 400, so this
  // client refuses it before ever sending it.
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
  return qs;
}

/**
 * Builds the query string the two list endpoints share, from an ListQuery.
 * A filter field colliding with a reserved parameter name is rejected here
 * -- before a request is sent -- rather than silently overwriting "q",
 * "sort", "limit" or "offset" in the resulting query string.
 */
export function buildListQuery(query: ListQuery): URLSearchParams {
  const qs = new URLSearchParams();
  if (query.q) {
    qs.set("q", query.q);
  }
  if (query.sort && query.sort.length > 0) {
    qs.set("sort", query.sort.map((k) => (k.desc ? `-${k.field}` : k.field)).join(","));
  }
  if (query.limit !== undefined) {
    if (query.limit < 0) {
      throw new Error(`limit must not be negative: ${query.limit}`);
    }
    qs.set("limit", String(query.limit));
  }
  if (query.offset !== undefined) {
    if (query.offset < 0) {
      throw new Error(`offset must not be negative: ${query.offset}`);
    }
    qs.set("offset", String(query.offset));
  }
  if (query.filters) {
    for (const [field, value] of Object.entries(query.filters)) {
      if (RESERVED_LIST_PARAMS.has(field)) {
        throw new Error(`"${field}" is a reserved query parameter and cannot also be used as a filter field`);
      }
      qs.set(field, value);
    }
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

/** GET /api/v1/changes?q=&sort=&limit=&offset=&<filters> */
export async function listChanges(query: ListQuery = {}, init?: RequestInit): Promise<ListChangesResponse> {
  const qs = buildListQuery(query);
  const suffix = qs.toString();
  return getJSON<ListChangesResponse>(`/api/v1/changes${suffix ? `?${suffix}` : ""}`, init);
}

/**
 * Mirrors internal/api/stats.go's stageRunDTO field for field. `metrics`
 * stays `unknown`, deliberately: it is the open JSONB bag design.md's
 * metrics-bag decision keeps flexible, and closing it into a typed
 * interface here would re-close in the client what the schema went out of
 * its way to leave open. metrics.ts reads it defensively, key by key.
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
  /** True when the store opened the run for a dispatch begun with no stage open. */
  autoOpened?: boolean;
  /** The /flow-interactive request the run worked on (KAN-1061). */
  request?: number;
}

/** Mirrors internal/api/stats.go's listStageRunsResponse. */
export interface ListStageRunsResponse {
  total: number;
  stageRuns: StageRunDTO[];
}

/**
 * One dispatch's contribution to a stage run, derived client-side
 * (RunDetail.tsx is the sole reader) from its metrics bag's
 * `dispatches.<agentId>` key -- internal/harvest.DispatchBucket's own
 * encoding (attribute.go, KAN-201). Every field but `agentId` is optional:
 * `agentType`/`description`/`model` are omitted, never `""`, when that
 * dispatch's meta sidecar was never found, and `tokens`/`costUsd` are
 * omitted, never `0`, when that dispatch (or its recorded model) carries
 * no priceable token figures -- the same absence-is-never-a-value rule
 * every other metrics reader in this SPA already holds
 * (the stats-views requirement "A stage run opens onto its own
 * dispatches").
 *
 * `costUsd` is read directly from that same `dispatches.<agentId>` key's
 * own `cost_usd` -- store.Store.Price (internal/store/pricing.go) prices
 * each dispatch bucket through the identical pricing path it already
 * uses for `models.<model>`, applied to the dispatch's own recorded
 * model and own tokens, never a second, derived calculation on this
 * client.
 */
export interface DispatchRow {
  agentId: string;
  agentType?: string;
  description?: string;
  model?: string;
  tokens?: number;
  costUsd?: number;
}

/**
 * GET /api/v1/stage-runs?q=&sort=&limit=&offset=&<filters> -- the
 * stage-run counterpart of listChanges, built on the same buildListQuery
 * this client already uses for the changes list. "project" and "name" are
 * filterable here via the owning change's join (internal/store/query.go's
 * stageRunFieldColumns = stageRunOwnFieldColumns merged with
 * changeFieldColumns), which is how a caller scopes this to one change.
 */
export async function listStageRuns(query: ListQuery = {}, init?: RequestInit): Promise<ListStageRunsResponse> {
  const qs = buildListQuery(query);
  const suffix = qs.toString();
  return getJSON<ListStageRunsResponse>(`/api/v1/stage-runs${suffix ? `?${suffix}` : ""}`, init);
}

/** GET /api/v1/changes/{project}/{name} */
export async function getChange(project: string, name: string, init?: RequestInit): Promise<ChangeDTO> {
  return getJSON<ChangeDTO>(`/api/v1/changes/${encodeURIComponent(project)}/${encodeURIComponent(name)}`, init);
}

/**
 * Parameters GET /api/v1/models accepts -- exactly internal/api/stats.go's
 * modelsQueryParams ("from", "to", "project"), mirroring
 * StatsViewParams's own required-from/to posture: a model list with no
 * period is a different, unbounded question the server does not offer.
 */
export interface ModelsParams {
  from: Date;
  to: Date;
  project?: string;
}

/** Mirrors internal/api/stats.go's modelsResponse. */
export interface ModelsResponse {
  from: string;
  to: string;
  project?: string;
  /** The distinct models recorded in the period -- ModelVariable.tsx's
   * only source for the dropdown it offers, never a hard-coded list
   * (the stats-views requirement "The models offered"). */
  models: string[];
}

export function buildModelsQuery(params: ModelsParams): URLSearchParams {
  const qs = new URLSearchParams();
  qs.set("from", params.from.toISOString());
  qs.set("to", params.to.toISOString());
  if (params.project) {
    qs.set("project", params.project);
  }
  return qs;
}

/** The fields the run view reads of a records.Dispatch, the run record's dispatch row. */
export interface RecordDispatch {
  id: number;
  /** The harness's subagent id, which keys the dispatch's priced bucket in its stage run's metrics. */
  agentId?: string;
  key?: string;
  taskId?: string;
  role: string;
  /** The allowed-pairs role (the roles table) the dispatch ran under; the run view groups by it before the coarse store role. */
  policyRole?: string;
  /** The review-panel slot, where the role is a panel slot. */
  slot?: string;
  model: string;
  effort?: string;
  outcome?: string;
  /** Why a blocked outcome happened, and the dispatcher's free-text notes. */
  cause?: string;
  notes?: string;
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

export function getRunRecord(project: string, change: string, init?: RequestInit): Promise<{ dispatches: RecordDispatch[]; headless?: HeadlessRow[] }> {
  return getJSON<{ dispatches: RecordDispatch[]; headless?: HeadlessRow[] }>(`/api/v1/records/${encodeURIComponent(project)}/${encodeURIComponent(change)}`, init);
}

/** Mirrors api.metric: one figure with what it means and how it was obtained. */
export interface RunMetric<T> {
  value: T;
  definition: string;
  kind: "measured" | "derived" | "estimated";
}

/** Mirrors api.definition. */
export interface RunDefinition {
  name: string;
  definition: string;
  kind: RunMetric<unknown>["kind"];
}

// The breakdown rows that are not categories and carry no category cost:
// runtimings.go's labelParent and labelIdle, the source of these labels.
export const NOT_CATEGORIES = new Set(["parent commands", "idle / parent"]);

/** Mirrors api.breakdownRow; cost is in dollars. */
export interface RunBreakdownRow {
  label: string;
  rows: number;
  shareMs: number;
  busyMs: number;
  cost: number;
  noTokens: number;
}

/** Mirrors harvest.TimeSplit: transcript time by who held it. */
export interface TimeSplit {
  llmMs: number;
  toolMs: number;
  humanMs: number;
  byTool?: Record<string, number>;
}

/** Mirrors api.RunTimings, the per-run route's result. */
export interface RunTimings {
  project: string;
  change: string;
  from: string;
  to: string;
  open: boolean;
  totals: {
    wallClockMs: RunMetric<number>;
    agentTimeMs: RunMetric<number>;
    parentCommandsMs: RunMetric<number>;
    idleMs: RunMetric<number>;
    cost: RunMetric<number>;
    parentSessionCost: RunMetric<number>;
    visualVerifyShare: RunMetric<number>;
    dispatches: number;
    noTokens: number;
    parentCommandRuns: number;
    unclaimedGuardRuns: number;
    agentTimeSplit?: TimeSplit;
    idleSplit?: TimeSplit;
  };
  lanes: { label: string; kind: "stage" | "category" | "parent" | "idle"; intervals: { from: string; to: string; class: string }[] }[];
  breakdowns: Record<"category" | "role" | "model" | "repo" | "round", { columns: RunDefinition[]; rows: RunBreakdownRow[]; total: RunBreakdownRow }>;
  costPerTask: { task: string; rows: number; shareMs: number; cost: number; estimated: boolean; group?: string }[];
  costPerVerifyRound: { round: string; rows: number; shareMs: number; cost: number }[];
  counts: {
    fixRounds: RunMetric<{ verify: number; panel: number }>;
    departures: RunMetric<{ round: string; departures: number }[]>;
    findings: RunMetric<{ critical: number; important: number; minor: number }>;
    flakyRetries: RunMetric<{ retries: number; runs: number }>;
    rows: RunMetric<{ open: number; aborted: number; blocked: number }>;
    journalPending: RunMetric<number | "unknown">;
  };
  dataQuality: { id: string; label: string; count: number; unknown?: boolean; detail: string[] }[];
  definitions: RunDefinition[];
}

/** GET /api/v1/stats/run/{project}/{change} -- one run's timings and costs. */
export function getRunTimings(project: string, change: string, init?: RequestInit): Promise<RunTimings> {
  return getJSON<RunTimings>(`/api/v1/stats/run/${encodeURIComponent(project)}/${encodeURIComponent(change)}`, init);
}

/** GET /api/v1/records/{project}/{change}/decisions -- the change's recorded decisions, newest first. */
export function getDecisions(project: string, change: string, init?: RequestInit): Promise<{ decision: Decision }[]> {
  return getJSON<{ decision: Decision }[]>(`/api/v1/records/${encodeURIComponent(project)}/${encodeURIComponent(change)}/decisions`, init);
}

/** GET /api/v1/changes/find?name= -- every project's record for one change name. */
export function findChanges(name: string, init?: RequestInit): Promise<{ records: ChangeDTO[] }> {
  return getJSON<{ records: ChangeDTO[] }>(`/api/v1/changes/find?name=${encodeURIComponent(name)}`, init);
}

/** Mirrors records.SelfReviewFinding. */
export interface SelfReviewFinding {
  id: number;
  change: string;
  angle: string;
  note: string;
  disposition: SelfReviewRow["disposition"];
  ref?: string;
  blastRadius?: number;
  recordedAt: string;
}

/** GET /api/v1/self-review/{project}/{change}/findings -- the change's findings in recorded order. */
export function listSelfReviewFindings(project: string, change: string, init?: RequestInit): Promise<SelfReviewFinding[]> {
  return getJSON<SelfReviewFinding[]>(`/api/v1/self-review/${encodeURIComponent(project)}/${encodeURIComponent(change)}/findings`, init);
}

/** GET /api/v1/stages?command= -- the command's stage keys in the order a run marks them. */
export function listStages(command: string, init?: RequestInit): Promise<{ stages: string[] }> {
  return getJSON<{ stages: string[] }>(`/api/v1/stages?command=${encodeURIComponent(command)}`, init);
}

/** GET /api/v1/models?from=&to=&project= */
export async function fetchModels(params: ModelsParams, init?: RequestInit): Promise<ModelsResponse> {
  const qs = buildModelsQuery(params);
  return getJSON<ModelsResponse>(`/api/v1/models?${qs.toString()}`, init);
}

/** PUT /api/v1/changes/{project}/{name} -- sends the whole record, per the change record contract's write rule. */
export async function putChange(
  project: string,
  name: string,
  body: ChangeDTO,
  init?: RequestInit,
): Promise<ChangeDTO> {
  const res = await fetch(`/api/v1/changes/${encodeURIComponent(project)}/${encodeURIComponent(name)}`, {
    ...init,
    method: "PUT",
    headers: { "Content-Type": "application/json", ...(init?.headers ?? {}) },
    body: JSON.stringify(body),
  });
  return handleResponse<ChangeDTO>(res);
}


/** One row of GET /api/v1/roles: a leading `main` entry, then every role of
 * the roles table with its pairs from flowd's store (kan-1103) -- base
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

/** One plan's confidence estimate (records.ConfidenceEstimate). */
export interface ConfidenceRow {
  id: number;
  project: string;
  change: string;
  /** The summary serves plan rows only; the view drops any other it is handed. */
  stage: "plan" | "implement";
  task?: string;
  score: number;
  gaps: string[];
  tags: string[];
  disposition?: "raised" | "later";
  recordedAt: string;
  reviewStatus: ConfidenceStatus;
  /** The operator's reason for the decision, when one was given. */
  reason?: string;
}

export type ConfidenceStatus = "to-review" | "approved" | "declined";

/** One week of the score trend, Monday-start in UTC: plans scored and their average, null when none was. */
export interface ConfidenceWeek {
  week: string;
  plans: number;
  average: number | null;
}

/** The Confidence page, planning estimates only: the tiles, the score by week, the decision queue and the decided plans. */
export interface ConfidenceSummary {
  scored: number;
  /** Null when no plan was scored. */
  average: number | null;
  toReview: number;
  low: number;
  decidedTotal: number;
  /** The last 12 weeks, oldest first. */
  weeks: ConfidenceWeek[];
  /** The plans to review, lowest score first, at most 100. */
  queue: ConfidenceRow[];
  /** The plans approved or declined, newest first, at most 50. */
  decided: ConfidenceRow[];
}

/** GET /api/v1/stats/confidence-summary -- the Confidence page, planning estimates only. */
export function fetchConfidenceSummary(init?: RequestInit): Promise<ConfidenceSummary> {
  return getJSON<ConfidenceSummary>("/api/v1/stats/confidence-summary", init);
}

/** PATCH /api/v1/confidence/{project}/estimates/{id}/review -- approve or decline an estimate, or move it back. */
export function reviewConfidenceEstimate(project: string, id: number, status: ConfidenceStatus, reason = ""): Promise<void> {
  return sendJSON("PATCH", `/api/v1/confidence/${encodeURIComponent(project)}/estimates/${id}/review`, { status, reason });
}

/** PATCH /api/v1/self-review/{project}/findings/{id}/review -- approve or decline a suggested finding. */
export function reviewSelfReviewFinding(project: string, id: number, status: "to-review" | "approved" | "declined", reason = ""): Promise<void> {
  return sendJSON("PATCH", `/api/v1/self-review/${encodeURIComponent(project)}/findings/${id}/review`, { status, reason });
}

/** POST /api/v1/policy/roles -- saves several roles' pairs at once. */
export function postRolesEdit(roles: Record<string, { base: string[]; optin: string[] }>): Promise<void> {
  return sendJSON("POST", "/api/v1/policy/roles", { roles });
}

/** PUT /api/v1/policy/roles/{role} -- replaces the role's base and opt-in pairs whole. */
export function putRolePairs(role: string, pairs: { base: string[]; optin: string[] }): Promise<void> {
  return sendJSON("PUT", `/api/v1/policy/roles/${encodeURIComponent(role)}`, pairs);
}


/** The weekly-quota % the operator read off the Claude usage page for one local day. */
export interface QuotaReading {
  /** YYYY-MM-DD, a local date. */
  day: string;
  pct: number;
}

/** GET /api/v1/quota-readings?from=&to= -- the readings of the inclusive window, in day order. */
export function getQuotaReadings(from: string, to: string, init?: RequestInit): Promise<QuotaReading[]> {
  return getJSON(`/api/v1/quota-readings?${new URLSearchParams({ from, to }).toString()}`, init);
}

/** PUT /api/v1/quota-readings/{day} -- sets the day's reading, replacing one already recorded. */
export function putQuotaReading(day: string, pct: number): Promise<void> {
  return sendJSON("PUT", `/api/v1/quota-readings/${day}`, { pct });
}

/** DELETE /api/v1/quota-readings/{day} -- clears the day's reading. */
export function deleteQuotaReading(day: string): Promise<void> {
  return sendJSON("DELETE", `/api/v1/quota-readings/${day}`);
}

/** GET /api/v1/policy -- every role's allowed pairs, `<model>/<agent type>[@effort]`. */
export function getPolicy(): Promise<Record<string, { base: string[]; optin: string[] }>> {
  return getJSON("/api/v1/policy");
}
