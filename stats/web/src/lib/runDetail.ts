// The run view's pure helpers: what RunDetail and its panels derive from the run's payload.
import type { ActiveSubagent, ChangeStep, PhaseStep, PlanTask, RecordDispatch, RoleEntry, StageRunDTO } from "../api";
import { readMainTokens, readSidechainTokens } from "../metrics";
import { stagePhase, type Phase } from "./phase";
import type { ProgressState } from "./mainNow";
import { SR_STEPS, selfReviewNow } from "./selfReviewNow";

/** One bar of a cost histogram. */
export type CostBar = [label: string, cost: number];

/** The costliest `top` priced entries of `byKey` (costing something, not in `unpriced`), costliest first, the rest, and the longest bar's cost. */
export function topCosts(byKey: Map<string, number>, unpriced: Set<string>, top: number): { shown: CostBar[]; rest: CostBar[]; max: number } {
  const all = [...byKey].filter(([k, v]) => v > 0 && !unpriced.has(k)).sort((a, b) => b[1] - a[1]);
  const shown = all.slice(0, top);
  return { shown, rest: all.slice(top), max: Math.max(0, ...shown.map(([, v]) => v)) };
}

/** Each request's summed cost, costliest first, free ones dropped, and the longest bar's cost. */
export function requestCosts(runs: { request?: number; cost: number | null }[]): { bars: [number, number][]; max: number } {
  const by = new Map<number, number>();
  for (const r of runs) if (r.request !== undefined) by.set(r.request, (by.get(r.request) ?? 0) + (r.cost ?? 0));
  const bars = [...by].filter(([, v]) => v > 0).sort((a, b) => b[1] - a[1]);
  return { bars, max: Math.max(0, ...bars.map(([, v]) => v)) };
}

/** A bar's width as a percentage of the longest. */
export const barWidth = (cost: number, max: number) => (max ? (cost / max) * 100 : 0);

/** Rows a collapsed plan shows. */
export const LATEST_ROWS = 5;

/**
 * The rows a collapsed plan shows, in plan order: every current task, then the finished ones with the highest numbers
 * until `LATEST_ROWS`. Pending tasks are left out.
 */
export function latestTasks(tasks: PlanTask[], isCurrent: (t: PlanTask) => boolean): PlanTask[] {
  const current = tasks.filter(isCurrent);
  const room = Math.max(0, LATEST_ROWS - current.length);
  const finished = tasks
    .filter((t) => !isCurrent(t) && t.state === "done")
    .sort((a, b) => b.n - a.n)
    .slice(0, room);
  const shown = new Set([...current, ...finished]);
  return tasks.filter((t) => shown.has(t));
}

/** Each role's pipeline-stage group and the groups in the roles table's order (GET /api/v1/roles). */
export type RoleGroups = { groupOf: Map<string, string>; order: string[] };

export function roleGroups(entries: RoleEntry[]): RoleGroups {
  const groupOf = new Map<string, string>();
  const order: string[] = [];
  for (const e of entries) {
    if (e.role === "main") continue;
    groupOf.set(e.role, e.group);
    if (!order.includes(e.group)) order.push(e.group);
  }
  return { groupOf, order };
}

/** `rows` under one heading per stage group, in the table's order; a role the table lacks goes under "Other". Empty groups are dropped. */
export function groupByStage<T extends { role: string }>(rows: T[], groups: RoleGroups): { name: string; rows: T[] }[] {
  return [...groups.order, "Other"]
    .map((name) => ({ name, rows: rows.filter((r) => (groups.groupOf.get(r.role) ?? "Other") === name) }))
    .filter((g) => g.rows.length > 0);
}

export const TASK_MARK: Record<PlanTask["state"], string> = { done: "✔", "in progress": "◼", pending: "◻" };

export const STEP_MARK: Record<ChangeStep["status"], string> = {
  done: "✔",
  in_progress: "●",
  pending: "◻",
  skipped: "–",
  failed: "✕",
};

export const STEP_CLASS: Record<ChangeStep["status"], string> = {
  done: "done",
  in_progress: "current",
  pending: "pending",
  skipped: "skipped",
  failed: "failed",
};

export type PhaseStatus = "running" | "done" | "idle";

/** A panel's status from its stage runs: idle with none, running while one is open and the change is not finished, done after. */
export function workStatus(runs: { endedAt?: string }[], finished = false): PhaseStatus {
  return runs.length === 0 ? "idle" : !finished && runs.some((r) => !r.endedAt) ? "running" : "done";
}

/** A request's mark and the class its line takes, by its state and outcome. */
export function requestLook(t: PlanTask): { cls: string; mark: string } {
  if (t.state === "in progress") return { cls: "current", mark: "●" };
  if (t.state === "pending") return { cls: "queued", mark: "○" };
  if (t.outcome === "dropped") return { cls: "dropped", mark: "–" };
  return { cls: t.outcome === "answered" ? "answered" : "landed", mark: "✓" };
}

/** "done/total" of a plan's tasks. */
export const doneOf = (tasks: PlanTask[]) => `${tasks.filter((t) => t.state === "done").length}/${tasks.length}`;

/** A list key unique within `keys`: a repeat of an earlier key takes its position as a suffix. */
export function uniqueKeys(keys: string[]): string[] {
  const seen = new Set<string>();
  return keys.map((k, i) => {
    const key = seen.has(k) ? `${k}#${i}` : k;
    seen.add(key);
    return key;
  });
}

/** " (title)" of plan task id, or empty when the plan does not list it. */
function taskTitle(tasks: PlanTask[] | undefined, id: string): string {
  const t = tasks?.find((t) => String(t.n) === id);
  return t ? ` (${t.title})` : "";
}

/** What a dispatch does: the stage runs' own words for it ("plan-1 design round") when they carry one, else its label, with its plan task's title when it has one. */
export function inlineWhat(d: ActiveSubagent, tasks: PlanTask[] | undefined, words?: Map<string, string>): string {
  const named = d.key ? words?.get(d.key) : undefined;
  if (named) return named;
  return `${d.label}${d.taskId ? taskTitle(tasks, d.taskId) : ""}`;
}

export type Step = ActiveSubagent & { phase: Phase; agentId?: string; endedAt?: string; outcome?: string; cause?: string; ownCostUsd?: number };

/** The server's phase steps as the page's steps, resolved against the payload's dispatches: each with its phase and its panel slot. */
export function phaseSteps(steps: PhaseStep[], dispatches: RecordDispatch[]): Step[] {
  return steps.flatMap((s) => {
    const d = dispatches[s.dispatch];
    if (!d) return [];
    return [{
    phase: stagePhase(s.stage) as Phase,
    agentId: d.agentId,
    role: d.role,
    key: d.key || undefined,
    label: d.label,
    kind: d.kind,
    round: d.round,
    part: d.part,
    slot: d.slot,
    taskId: d.taskId || undefined,
    model: d.model,
    modelVersion: d.metrics?.modelVersion,
    effort: s.effort,
    startedAt: d.startedAt,
    endedAt: d.endedAt,
    outcome: d.outcome,
    cause: d.cause,
    ownCostUsd: typeof d.metrics?.cost_usd === "number" ? d.metrics.cost_usd : undefined,
    }];
  });
}

/** A stable empty list, so memoised steps do not recompute on every render before the first read. */
export const NONE_DISPATCHES: RecordDispatch[] = [];
export const NONE_STEPS: PhaseStep[] = [];

export const PHASE_STATUS_LABEL: Record<PhaseStatus, string> = { running: "running", done: "done", idle: "not started" };

/** Cost of whatever was measured, null when nothing was -- never a fabricated 0. */
export function measuredSum(values: (number | null | undefined)[]): number | null {
  const known = values.filter((v): v is number => typeof v === "number");
  return known.length ? known.reduce((a, v) => a + v, 0) : null;
}

/** A self-review's Now line, progress over its steps, and summary, from its dispatches and findings. */
export function selfReviewView(steps: Step[], findings: number, stageOpen: boolean, started: boolean, now: number) {
  const sr = selfReviewNow(steps, stageOpen, now);
  const at = sr.current ? SR_STEPS.indexOf(sr.current) : -1;
  return {
    nowText: started ? sr.text : "Not started",
    progress: SR_STEPS.map((st, i) => ({
      label: st,
      state: (!started ? "todo" : sr.done || i < at ? "done" : i === at ? "current" : "todo") as ProgressState,
    })),
    summary: `findings ${findings}`,
  };
}

/** Whether a run recorded a token figure above zero: one with usage and no cost is unpriced, one with none cost nothing. */
export function hasUsage(r: StageRunDTO): boolean {
  return (readMainTokens(r.metrics) ?? 0) + (readSidechainTokens(r.metrics) ?? 0) > 0;
}

/** The Jira key a change name leads with (`<key>-<n>-…`, upper-cased), if any. */
export function jiraKey(change: string): string | null {
  const m = /^([a-z]+-\d+)/i.exec(change);
  return m ? m[1].toUpperCase() : null;
}
