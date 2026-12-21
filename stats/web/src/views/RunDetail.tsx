// RunDetail opens one change -- "#/run/<project>/<change>" -- laid out as the
// approved prototype's run view (spectre/changes/kan-1048-rework-live-board-and-run-view/design.md):
// a back link, a header with the state pill, project, Jira key and last
// update, one KPI strip, a full-width stage timeline, and the session-grouped
// stage runs beside a Cost by stage rail. It carries no filter of any kind
// (board-chip-filters-run-none).
//
// A /flow-interactive session's view (KAN-1061) swaps the Tasks slot for its
// Requests, Main's phases for the followed request's steps, and leads Stage
// runs with a Request column. Its work area is the prototype's 3fr/2fr grid:
// Agents, Main, the timeline and the latest six stage runs left, Requests and
// Cost by stage right; each agent's status is its dot alone.
//
// Everything comes from one polled read, GET /api/v1/runs/{project}/{change}
// (hooks/useRunDetail.ts): the KPI strip's totals are its cost-per-change
// summary, each work panel's cost lines its server-side attribution, and
// state and last update the change's state board row.
// The "Time & cost breakdown" section closing the page draws its timings.
import { Fragment, createContext, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { StageRunTable, groupSessions, readDispatchRows, runEnd } from "../components/StageRunTable";
import { Chip } from "../components/Chip";
import { StageTimeline } from "../components/StageTimeline";
import { useRunDetail } from "../hooks/useRunDetail";
import { formatModel, formatRelative, formatSpan, formatUsd, hm, pct } from "../format";
import { asObject, readCacheReadTokens, readCostUsd, readEffort, readMainModels, readMainTokens, readSidechainTokens, readTotalInputTokens } from "../metrics";
import { projectLabel } from "../lib/projectLabel";
import { describeDispatch } from "../lib/describeDispatch";
import { DecisionsPanel, type Decision } from "../components/DecisionsPanel";
import { agentsDone, dispatchTasks } from "../lib/runningTask";
import { stageLabel } from "../lib/stageLabel";
import { StatePill } from "./StateBoard";
import { SR_STEPS, selfReviewNow, srStep, type SrStep } from "../lib/selfReviewNow";
import { stagePhase, type Phase } from "../lib/phase";
import { mainNow, mainProgress, mainSummary, type ProgressState } from "../lib/mainNow";
import { focusRequest, interactiveWaiting, isInteractive, requestSteps } from "../lib/interactive";
import { fetchRoles, findChanges, listSelfReviewFindings, listStages, NOT_CATEGORIES, type ActiveSubagent, type ChangeStep, type PanelCost, type PhaseStep, type PlanTask, type RecordDispatch, type RoleEntry, type RunMetric, type RunTimings, type SelfReviewFinding, type StageRunDTO, type TimeSplit } from "../api";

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
  return t.outcome === "dropped" ? { cls: "dropped", mark: "–" } : { cls: t.outcome ?? "landed", mark: "✓" };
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


export interface RunDetailProps {
  project: string;
  change: string;
}

function Kpi({ label, value, hint }: { label: string; value: ReactNode; hint?: ReactNode }) {
  const tip = typeof hint === "string" ? hint : undefined;
  return (
    <div className="lb-kpi" role="group" aria-label={label} title={tip}>
      <span className="lb-lbl">{label}</span>
      <span className="lb-kpi-val">{value}</span>
      {hint && <span className="lb-hint">{hint}</span>}
    </div>
  );
}

/** Findings by severity, Critical first and red while any is open to read. */
function Cim({ c, i, m }: { c: number; i: number; m: number }) {
  return (
    <span className="lb-num lb-cim" title={`${c} critical · ${i} important · ${m} minor`}>
      <span className={c ? "lb-err" : undefined}>C {c}</span> · I {i} · M {m}
    </span>
  );
}

/** The Jira key a change name leads with (`kan-1048-…` → `KAN-1048`), if any. */
/** " (title)" of plan task id, or empty when the plan does not list it. */
function taskTitle(tasks: PlanTask[] | undefined, id: string): string {
  const t = tasks?.find((t) => String(t.n) === id);
  return t ? ` (${t.title})` : "";
}

type AgentStatus = "running" | "waiting" | "needs-you" | "idle";
const STATUS_LABEL: Record<AgentStatus, string> = {
  running: "running",
  waiting: "waiting for subagents",
  "needs-you": "needs you",
  idle: "turn ended",
};

/** An agent's status as a dot whose look names it -- pulsing green running, breathing amber waiting, blinking orange needs you, hollow grey idle -- and its word; bare, the dot alone with its word as its accessible name. */
function StatusDot({ status, bare }: { status: AgentStatus; bare?: boolean }) {
  if (bare) return <span className={`lb-dot ${status}`} role="img" aria-label={STATUS_LABEL[status]} />;
  return (
    <span className="lb-status">
      <span className={`lb-dot ${status}`} />
      {STATUS_LABEL[status]}
    </span>
  );
}

/** What a dispatch does: the stage runs' own words for it ("plan-1 design round") when they carry one, else plain words from its key, with its plan task's title when it has one. */
function inlineWhat(d: ActiveSubagent, tasks: PlanTask[] | undefined, words?: Map<string, string>): string {
  const named = d.key ? words?.get(d.key) : undefined;
  if (named) return named;
  const what = d.key === undefined && d.taskId ? `task ${d.taskId.replace(/\+/g, ", ")}` : describeDispatch(d.key, d.role);
  return `${what}${d.taskId ? taskTitle(tasks, d.taskId) : ""}`;
}

/** How many of the costliest stages Cost by stage lists before folding the rest into one line. */
const TOP_STAGES = 10;

/** How many of the latest stage runs the collapsed Stage runs table shows. */
const LATEST_RUNS = 5;
/** An interactive session's Stage runs: the prototype's six latest rows. */
const INTERACTIVE_RUNS = 6;

/** The roles a review-panel slot's dispatch is recorded under: the store's coarse one, and the launch roles the record reads back. */
const PANEL_ROLES = new Set(["reviewer", "panel-reviewer", "panel-rerun"]);

/** A review-panel reviewer's slot: its row's own, else the one a panel role's `panel-<round>-<slot>` key names. */
function panelSlot(role: string, key: string | undefined, slot?: string): string | undefined {
  if (slot) return slot;
  return PANEL_ROLES.has(role) ? /^panel-\d+-([a-z][a-z0-9+-]*)$/.exec(key ?? "")?.[1] : undefined;
}

type Step = ActiveSubagent & { slot?: string; phase: Phase; agentId?: string; endedAt?: string; outcome?: string; cause?: string; ownCostUsd?: number };

/** The server's phase steps as the page's steps, resolved against the payload's dispatches: each with its phase and its panel slot. */
function phaseSteps(steps: PhaseStep[], dispatches: RecordDispatch[], subDispatches: RecordDispatch[]): Step[] {
  return steps.flatMap((s) => {
    const d = (s.sub ? subDispatches : dispatches)[s.dispatch];
    if (!d) return [];
    return [{
    phase: stagePhase(s.stage) as Phase,
    agentId: d.agentId,
    role: d.role,
    key: d.key || undefined,
    slot: panelSlot(d.role, d.key, d.slot),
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

/** A panel with nothing attributed: the Self-review panel before the server sends one. */
const EMPTY_PANEL: PanelCost = { cost: null, planner: null, roles: [], unrecorded: [], headless: [], unattributed: null, main: null };

/** A stable empty list, so memoised steps do not recompute on every render before the first read. */
const NONE_DISPATCHES: RecordDispatch[] = [];
const NONE_STEPS: PhaseStep[] = [];

const PHASE_STATUS_LABEL: Record<PhaseStatus, string> = { running: "running", done: "done", idle: "not started" };

/** Cost of whatever was measured, null when nothing was -- never a fabricated 0. */
function measuredSum(values: (number | null | undefined)[]): number | null {
  const known = values.filter((v): v is number => typeof v === "number");
  return known.length ? known.reduce((a, v) => a + v, 0) : null;
}

/** A role's cost cell when none of its dispatches is priced, by why. */
const UNPRICED_COST: Record<string, string> = { inline: "in main session", "never ran": "never ran", "no agent id": "unattributed", "—": "—" };

/** An effort a dispatch row really records -- "default" is the recorder's placeholder, never an effort. */
const knownEffort = (e: string | undefined) => (e && e !== "default" ? e : undefined);

const RoleGroupsContext = createContext<RoleGroups | null>(null);

/** `rows` under one heading per stage group, the way the Agent roles page groups its roles; flat while the table loads. A role the table lacks goes under "Other". */
export function groupedRows(rows: { role: string; node: ReactNode }[], groups: RoleGroups | null): ReactNode[] {
  if (!groups) return rows.map((r) => r.node);
  return groupByStage(rows, groups).flatMap((g) => [
    <li key={`grp-${g.name}`} data-testid="phase-group" className="lb-grp">
      {g.name}
    </li>,
    ...g.rows.map((r) => r.node),
  ]);
}



/** Self-review's one-line summary: its plan's done/total, its findings, and its highest fix round when one ran. */
function selfReviewSummary(tasks: PlanTask[] | undefined, findings: number, steps: Step[]): string {
  const round = fixRound(steps);
  return [
    tasks && `plan ${tasks.filter((t) => t.state === "done").length}/${tasks.length}`,
    `findings ${findings}`,
    round !== null && `fixes round ${round}`,
  ]
    .filter(Boolean)
    .join(" · ");
}

/** The highest fix round a self-review dispatch key names (-fix-<n> or -fix-v<n>), null when none does. */
function fixRound(steps: Step[]): number | null {
  const rounds = steps.map((d) => /-fix-v?(\d+)$/.exec(d.key ?? "")).filter((m) => m !== null).map((m) => Number(m[1]));
  return rounds.length ? Math.max(...rounds) : null;
}

/** One step of a progress line: its label and whether it is done, current or still to come. */
type Progress = { label: string; state: ProgressState }[];

/**
 * One of the run view's two work panels, Main or Self-review: a header with
 * its status, active time, cost and summary; a Now line and its progress on
 * one line; a line per role of its dispatches. A collapsible panel -- one
 * given onToggle -- shows its header alone while closed.
 */
function WorkPanel({
  title,
  runs,
  finished = false,
  now,
  extra,
  nowText,
  progress,
  summary,
  note,
  costs,
  open = true,
  onToggle,
  order,
}: {
  title: string;
  runs: StageRunDTO[];
  finished?: boolean;
  now: number;
  extra?: ReactNode;
  /** Absent for an interactive session's Main: no Now line and no progress. */
  nowText?: string;
  progress?: Progress;
  summary: string;
  /** A line under the Now line: Main's view of the self-review. */
  note?: ReactNode;
  /** The server's attribution of this panel's cost: its header and the lines that add up to it. */
  costs: PanelCost;
  open?: boolean;
  onToggle?: () => void;
  /** Its place in the single stack narrow widths fall back to. */
  order: number;
}) {
  const status = workStatus(runs, finished);
  const active = runs.reduce((a, r) => a + runEnd(r, now) - Date.parse(r.startedAt), 0);
  const { cost, planner, roles, headless: headlessLines } = costs;
  const rest = { unrecorded: costs.unrecorded, main: costs.main };
  const groups = useContext(RoleGroupsContext);
  const rowItems: { role: string; node: ReactNode }[] = [
    ...(planner
      ? [
          {
            role: "planner",
            node: (
              <li key="derived-planner" data-testid="phase-role" title="Planning in the main session: its own turns during flow.plan">
                <span className="lb-role">
                  planner <span className="lb-muted">×{planner.count}</span>
                </span>
                <span className="lb-role-models">{planner.models}</span>
                <span className="lb-num r">{planner.cost !== null ? formatUsd(planner.cost) : <span className="lb-muted">—</span>}</span>
                <span className="lb-role-flags">
                  {planner.running && (
                    <span className="lb-status">
                      <span className="lb-dot running" />
                      running
                    </span>
                  )}
                </span>
              </li>
            ),
          },
        ]
      : []),
    ...roles.map((r) => ({
      role: r.role,
      node: (
        <Fragment key={`role-${r.role}`}>
          <li data-testid="phase-role">
            <span className="lb-role">
              {r.role} <span className="lb-muted">×{r.count}</span>
            </span>
            <span className="lb-role-models" title={r.effortUnknown ? `${r.models} -- effort unknown for some dispatches` : r.models}>
              {r.models}
            </span>
            <span className="lb-num r">{r.cost !== null ? formatUsd(r.cost) : <span className="lb-muted">{UNPRICED_COST[r.unpriced]}</span>}</span>
            <span className="lb-role-flags">
              {r.failures.length > 0 && <span className="lb-err">{r.failures.length} failed</span>}
              {r.running && (
                <span className="lb-status">
                  <span className="lb-dot running" />
                  running
                </span>
              )}
            </span>
          </li>
          {r.failures.map((d, i) => (
            <li key={`${d.key ?? d.agentId}-${i}`} data-testid="phase-fail" className="lb-fail-why">
              {d.key ?? d.role} <span className="lb-err">{d.outcome}</span>
              {d.cause && ` (${d.cause})`}
            </li>
          ))}
        </Fragment>
      ),
    })),
    ...rest.unrecorded.map((u) => ({
      role: u.role,
      node: (
        <li key={`unrecorded-${u.role}`} data-testid="phase-role" title="Agents that ran with no recorded dispatch row">
          <span className="lb-role">
            {u.role} <span className="lb-muted">×{u.count}</span>
          </span>
          <span className="lb-role-models">{u.models}</span>
          <span className="lb-num r">{formatUsd(u.cost)}</span>
          <span />
        </li>
      ),
    })),
    ...headlessLines.map((h) => ({
      role: h.role,
      node: (
        <li key={`headless-${h.role}`} data-testid="phase-role" title="Headless model calls: no agent, one `claude -p` call per guard run">
          <span className="lb-role">
            {h.role} <span className="lb-muted">×{h.count}</span>
          </span>
          <span className="lb-role-models">{h.models}</span>
          <span className="lb-num r">{h.cost !== null ? formatUsd(h.cost) : <span className="lb-muted">unpriced</span>}</span>
          <span />
        </li>
      ),
    })),
  ];
  const slug = title.toLowerCase();
  return (
    <section className={`lb-panel lb-phase ${status}`} aria-label={title} style={{ order }}>
      <div className="lb-panel-h">
        <span className="lb-phase-name">
          {title}
          <span className="lb-phase-st">
            {" · "}
            {PHASE_STATUS_LABEL[status]}
            {status !== "idle" && (
              <>
                {" · "}
                <span className="lb-num">{formatSpan(active)}</span>
                {" · "}
                <span className="lb-num lb-phase-cost">{cost === null ? "—" : formatUsd(cost)}</span>
              </>
            )}
            {summary && (
              <>
                {" · "}
                <span data-testid={`${slug}-summary`}>{summary}</span>
              </>
            )}
          </span>
        </span>
        <span className="lb-panel-note lb-phase-meta">
          {extra}
          {onToggle && (
            <button type="button" className="lb-fchip" aria-expanded={open} onClick={onToggle}>
              {open ? "Hide" : "Show"}
            </button>
          )}
        </span>
      </div>
      {open && (
        <div className="lb-phase-main">
          <div className="lb-phase-sum">
            {nowText !== undefined && (
            <div className="lb-sr-line">
            <span className="lb-sr-now" data-testid={`${slug}-now`}>
              <strong>Now:</strong> {nowText}
            </span>
            <span className="lb-sr-prog" data-testid={`${slug}-progress`}>
              {(progress ?? []).map((p, i) => (
                <span key={p.label} className={p.state}>
                  {i > 0 && <span className="lb-muted"> → </span>}
                  {p.label}
                  {p.state === "done" ? " ✓" : p.state === "current" ? " ●" : ""}
                </span>
              ))}
            </span>
            </div>
            )}
            {note}
          </div>
          {status !== "idle" && (
            <ul className="lb-roles">
              {roles.length === 0 && !planner && <li className="lb-muted">No dispatches yet.</li>}
              {groupedRows(rowItems, groups)}
              {rest.main !== null && (
                <li data-testid="phase-role" className="lb-muted" title="the main session's own turns: dispatching, reading reports, acting on them">
                  <span className="lb-role">main session</span>
                  <span />
                  <span className="lb-num r">{formatUsd(rest.main)}</span>
                  <span />
                </li>
              )}
            </ul>
          )}
        </div>
      )}
    </section>
  );
}

/** Derived abstract step list from flowd, rendered above the Tasks/Requests panel. */
function StepsPanel({ steps, order }: { steps: ChangeStep[]; order: number }) {
  const done = steps.filter((s) => s.status === "done" || s.status === "skipped").length;
  const stepKeys = uniqueKeys(steps.map((s) => String(s.id)));
  return (
    <section className="lb-panel lb-tasks-panel lb-steps-panel" aria-label="Steps" style={{ order }}>
      <div className="lb-panel-h">
        <span>Steps</span>
        <span className="lb-panel-note">
          {done}/{steps.length}
        </span>
      </div>
      <ul className="lb-tasks">
        {steps.map((s, i) => (
          <li key={stepKeys[i]} className={STEP_CLASS[s.status]} aria-current={s.status === "in_progress" ? "step" : undefined}>
            <span className="lb-task-mark">{STEP_MARK[s.status]}</span> {s.title}
            {s.detail && <span className="lb-step-detail">({s.detail})</span>}
          </li>
        ))}
      </ul>
    </section>
  );
}

/** A header toggle between a plan's latest rows and all of them; absent when the plan fits the latest rows. */
function PlanToggle({ total, all, onToggle }: { total: number; all: boolean; onToggle: () => void }) {
  if (total <= LATEST_ROWS) return null;
  return (
    <button type="button" className="lb-plan-toggle" aria-expanded={all} onClick={onToggle}>
      {all ? "Show latest" : `Show all ${total}`}
    </button>
  );
}

/** A work panel's plan as its own card, closed to its header while its panel is; collapsed to its latest rows until expanded. */
function TasksPanel({ title, tasks, current, open = true, order }: { title: string; tasks: PlanTask[]; current: number[]; open?: boolean; order: number }) {
  const [all, setAll] = useState(false);
  const shown = all ? tasks : latestTasks(tasks, (t) => current.includes(t.n));
  return (
    <section className={`lb-panel lb-tasks-panel${open ? "" : " collapsed"}`} aria-label={title} style={{ order }}>
      <div className="lb-panel-h">
        <span>{title}</span>
        <span className="lb-panel-note">{doneOf(tasks)}</span>
        {open && <PlanToggle total={tasks.length} all={all} onToggle={() => setAll(!all)} />}
      </div>
      {open && <TaskList tasks={shown} current={current} />}
    </section>
  );
}

/** A plan's tasks, each marked done, in progress or pending. */
function TaskList({ tasks, current }: { tasks: PlanTask[]; current: number[] }) {
  const keys = uniqueKeys(tasks.map((t) => String(t.n)));
  return (
    <ul className="lb-tasks">
      {tasks.map((t, i) =>
        current.includes(t.n) ? (
          <li key={keys[i]} className="current" aria-current="step">
            <span className="lb-task-mark">●</span> {t.n}. {t.title}
          </li>
        ) : (
          <li key={keys[i]} className={t.state.replace(" ", "-")}>
            <span className="lb-task-mark">{TASK_MARK[t.state]}</span> {t.n}. {t.title}
          </li>
        ),
      )}
    </ul>
  );
}

/** An interactive session's requests in the Tasks slot (KAN-1061): each with its mark, its short commit or outcome, and its brainstorm reason under it. */
function RequestsPanel({ tasks, order }: { tasks: PlanTask[]; order: number }) {
  const [all, setAll] = useState(false);
  const shown = all ? tasks : latestTasks(tasks, (t) => t.state === "in progress");
  const keys = uniqueKeys(shown.map((t) => String(t.n)));
  return (
    <section className="lb-panel lb-tasks-panel" aria-label="Requests" style={{ order }}>
      <div className="lb-panel-h">
        <span>Requests</span>
        <span className="lb-panel-note">{doneOf(tasks)}</span>
        <PlanToggle total={tasks.length} all={all} onToggle={() => setAll(!all)} />
      </div>
      <ul className="lb-reqs">
        {shown.map((t, i) => {
          const { cls, mark } = requestLook(t);
          return (
            <li key={keys[i]} className={cls} aria-current={cls === "current" ? "step" : undefined}>
              <span className="m">{mark}</span>
              <span className="t">
                {t.n}. {t.title}
              </span>
              {cls === "landed" ? (
                <span className="lb-num">{t.commit}</span>
              ) : cls === "queued" ? (
                <span className="lb-muted">queued</span>
              ) : (
                <span>{cls === "current" ? "" : cls}</span>
              )}
              {t.reason && <span className="why">brainstormed — {t.reason}</span>}
              {t.outcome === "dropped" && t.dropReason && <span className="why">{t.dropReason}</span>}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/** A self-review's Now line, progress over its steps, summary and current task, from its dispatches, plan and findings. */
function selfReviewView(steps: Step[], tasks: PlanTask[] | undefined, findings: number, stageOpen: boolean, started: boolean, now: number) {
  const sr = selfReviewNow(steps, tasks, stageOpen, now);
  const at = sr.current ? SR_STEPS.indexOf(sr.current) : -1;
  return {
    nowText: started ? sr.text : "Not started",
    progress: SR_STEPS.map((st, i) => ({
      label: st === "fix" && tasks ? `fix ${tasks.filter((t) => t.state === "done").length}/${tasks.length}` : st,
      state: (!started ? "todo" : sr.done || i < at ? "done" : i === at ? "current" : "todo") as ProgressState,
    })),
    summary: selfReviewSummary(tasks, findings, steps),
    currentTask: sr.taskN,
  };
}

/** What a self-review step's dispatches cost under, in Cost by stage. */
const SR_COST_GROUP: Record<SrStep, string> = {
  analyze: "Analysis pass",
  plan: "Planning fixes",
  fix: "Fixing the plan",
  "re-review": "Review rounds",
  verify: "Verify fixes",
  land: "Landing and filing",
  file: "Landing and filing",
};

/**
 * A self-review run's cost split by what its stage runs did: each recorded
 * dispatch's cost under its step (a numbered fix round under "Fix rounds"),
 * the rest of a run -- its main session's turns and any earlier dispatch's
 * tail -- under the run's first own dispatch's step, a run with none under
 * landing and filing.
 */
/** Whether a run recorded a token figure above zero: one with usage and no cost is unpriced, one with none cost nothing. */
function hasUsage(r: StageRunDTO): boolean {
  return (readMainTokens(r.metrics) ?? 0) + (readSidechainTokens(r.metrics) ?? 0) > 0;
}

/** A sub-run's rail by what each run did; a run with usage and no cost marks its group unpriced (`unpriced`). */
function selfReviewCosts(runs: StageRunDTO[], records: RecordDispatch[], unpriced: Set<string>): Map<string, number> {
  const byAgent = new Map(records.filter((d) => d.agentId).map((d) => [d.agentId!, d]));
  const group = (rec: RecordDispatch) => {
    const st = srStep(rec.key);
    return !st ? "Other" : st.step === "fix" && st.round !== undefined ? "Fix rounds" : SR_COST_GROUP[st.step];
  };
  const out = new Map<string, number>();
  const add = (g: string, v: number) => out.set(g, (out.get(g) ?? 0) + v);
  for (const r of runs) {
    let left = readCostUsd(r.metrics) ?? 0;
    const own = Object.entries(asObject(asObject(r.metrics)?.dispatches) ?? {})
      .map(([id, b]) => ({ rec: byAgent.get(id), cost: readCostUsd(b) ?? 0 }))
      .filter((d): d is { rec: RecordDispatch; cost: number } => !!d.rec && Date.parse(d.rec.startedAt) >= Date.parse(r.startedAt) - 1000)
      .sort((a, b) => Date.parse(a.rec.startedAt) - Date.parse(b.rec.startedAt));
    const home = own.length ? group(own[0].rec) : "Landing and filing";
    if (readCostUsd(r.metrics) === null && hasUsage(r)) unpriced.add(home);
    for (const d of own) {
      add(group(d.rec), d.cost);
      left -= d.cost;
    }
    add(home, left);
  }
  return out;
}

function jiraKey(change: string): string | null {
  const m = /^([a-z]+-\d+)/i.exec(change);
  return m ? m[1].toUpperCase() : null;
}

const stamp = (iso: string) =>
  new Date(iso).toLocaleString("en-US", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).replace(",", "");

const BREAKDOWN_GROUPS = [
  ["category", "Category"],
  ["role", "Role"],
  ["model", "Model / effort"],
  ["repo", "Repo"],
  ["round", "Fix round"],
] as const;
type Group = (typeof BREAKDOWN_GROUPS)[number][0];

// The rows the prototype always draws; any other gap shows only when present.
const DQ_ALWAYS = new Set(["open-stage-runs", "unlinked", "no-tokens", "aborted-ran", "uncategorised", "retimed"]);

function Src({ kind, title }: { kind: string; title?: string }) {
  return (
    <span className={`src ${kind}`} title={title}>
      {kind}
    </span>
  );
}

function Lbl({ name, m }: { name: string; m: RunMetric<unknown> }) {
  return (
    <span className="lb-lbl">
      {name}
      <Src kind={m.kind} title={m.definition} />
    </span>
  );
}

// BreakdownFig is one labelled figure row of a summary panel: label left, value right, hint beneath.
function BreakdownFig({ name, m, value, hint }: { name: string; m: RunMetric<unknown>; value: ReactNode; hint?: ReactNode }) {
  return (
    <div className="lb-fig">
      <Lbl name={name} m={m} />
      <span className="lb-fig-val lb-num">{value}</span>
      {hint !== undefined && <span className="lb-hint">{hint}</span>}
    </div>
  );
}

// withSplit puts a stored time split under a figure's hint, as its own line.
function withSplit(hint: string, s?: TimeSplit): ReactNode {
  if (!s) return hint;
  return (
    <>
      {hint}
      <span className="lb-hint">{`llm ${hm(s.llmMs)} · tool ${hm(s.toolMs)} · human ${hm(s.humanMs)}`}</span>
    </>
  );
}

// TimeCostBreakdown is the run page's "Time & cost breakdown" section: every
// figure is the server's (the payload's timings), each carrying its definition
// and kind as a `src` badge.
function TimeCostBreakdown({ run, titles }: { run: RunTimings; titles: Map<string, string> }) {
  const [open, setOpen] = useState(false);
  const [group, setGroup] = useState<Group>("category");
  const t = run.totals;
  const wall = t.wallClockMs.value;
  const share = (ms: number) => (wall ? ms / wall : 0);
  const laneSum = run.lanes.filter((l) => l.kind === "category").reduce((a, l) => a + l.intervals.reduce((b, iv) => b + Date.parse(iv.to) - Date.parse(iv.from), 0), 0);
  const vvCost = run.costPerVerifyRound.filter((r) => r.round.startsWith("visual-verify")).reduce((a, r) => a + r.cost, 0);

  const b = run.breakdowns[group];
  const col = (name: string) => b.columns.find((c) => c.name === name);
  const max = Math.max(0, ...b.rows.filter((r) => !NOT_CATEGORIES.has(r.label)).map((r) => r.cost));

  const c = run.counts;
  const deps = c.departures.value.map((d) => d.departures);
  const tasks = [...run.costPerTask].sort((x, y) => y.cost - x.cost);
  const dq = run.dataQuality.filter((d) => DQ_ALWAYS.has(d.id) || d.count > 0 || d.unknown);

  return (
    <section className="lb" aria-label="Time & cost breakdown">
      <div className="lb-panel-h">
        <h3>Time & cost breakdown</h3>
        <button type="button" className="lb-fchip" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "Hide" : "Show"}
        </button>
      </div>
      {open && (
      <>
      <div className="lb-2">
        <section className="lb-panel" aria-label="Time & cost">
          <div className="lb-panel-h"><span>Time & cost</span></div>
          <div className="lb-figs">
          <BreakdownFig name="Wall clock" m={t.wallClockMs} value={hm(wall)} hint={`${stamp(run.from)} → ${stamp(run.to)}`} />
          <BreakdownFig name="Agent time" m={t.agentTimeMs} value={hm(t.agentTimeMs.value)} hint={withSplit(`sum ${hm(laneSum)} · ${pct(share(t.agentTimeMs.value))} of wall`, t.agentTimeSplit)} />
          <BreakdownFig name="Parent commands" m={t.parentCommandsMs} value={hm(t.parentCommandsMs.value)} hint={`${t.parentCommandRuns} runs · ${pct(share(t.parentCommandsMs.value))}`} />
          <BreakdownFig name="Idle / parent" m={t.idleMs} value={hm(t.idleMs.value)} hint={withSplit(`${pct(share(t.idleMs.value))} of wall`, t.idleSplit)} />
          <BreakdownFig name="Cost" m={t.cost} value={formatUsd(t.cost.value)} hint={`${t.dispatches} dispatches · ${t.noTokens} unpriced`} />
          <BreakdownFig name="Visual-verify loops" m={t.visualVerifyShare} value={pct(t.visualVerifyShare.value)} hint={`${hm(t.visualVerifyShare.value * wall)} · ${formatUsd(vvCost)}`} />
          </div>
        </section>
        <section className="lb-panel" aria-label="Counts">
          <div className="lb-panel-h"><span>Counts</span></div>
          <div className="lb-figs">
          <BreakdownFig name="Fix rounds" m={c.fixRounds} value={`${c.fixRounds.value.verify} · ${c.fixRounds.value.panel}`} hint="verify / visual · panel" />
          <BreakdownFig name="Departures / visual round" m={c.departures} value={deps.length ? `${deps[0]} → ${deps[deps.length - 1]}` : "—"} hint={deps.join(" · ")} />
          <BreakdownFig name="Findings" m={c.findings} value={`${c.findings.value.critical} · ${c.findings.value.important} · ${c.findings.value.minor}`} hint="critical · important · minor" />
          <BreakdownFig name="Rows open · aborted · blocked" m={c.rows} value={`${c.rows.value.open} · ${c.rows.value.aborted} · ${c.rows.value.blocked}`} />
          </div>
        </section>
      </div>

      <div className="lb-2">
        <section className="lb-panel" aria-label="Time and cost by">
          <div className="lb-panel-h">
            <span>Time and cost by</span>
            <span className="lb-fgroup" role="group" aria-label="Group by">
              {BREAKDOWN_GROUPS.map(([g, name]) => (
                <Chip key={g} on={group === g} onClick={() => setGroup(g)}>
                  {name}
                </Chip>
              ))}
            </span>
          </div>
          <div className="lb-scroll">
            <table className="lb-table">
              <thead>
                <tr>
                  <th>{BREAKDOWN_GROUPS.find(([g]) => g === group)![1]}</th>
                  <th className="r">Rows</th>
                  <th className="r" title={col("Time share")?.definition}>Time share<Src kind={col("Time share")?.kind ?? "derived"} /></th>
                  <th className="r" title={col("Busy")?.definition}>Busy<Src kind={col("Busy")?.kind ?? "derived"} /></th>
                  <th className="r" title={col("Cost")?.definition}>Cost<Src kind={col("Cost")?.kind ?? "measured"} /></th>
                  <th className="r">No tokens</th>
                </tr>
              </thead>
              <tbody>
                {b.rows.map((r) => (
                  <tr key={r.label}>
                    <td>{r.label}</td>
                    <td className="r lb-num">{r.rows}</td>
                    <td className="r lb-num">{hm(r.shareMs)}</td>
                    <td className="r lb-num lb-muted">{hm(r.busyMs)}</td>
                    <td className="r">
                      {NOT_CATEGORIES.has(r.label) ? (
                        <span className="lb-muted">—</span>
                      ) : (
                        <span className="lb-costcell">
                          <span className="lb-num">{formatUsd(r.cost)}</span>
                          <span className="lb-costbar"><span style={{ width: `${max ? (100 * r.cost) / max : 0}%` }} /></span>
                        </span>
                      )}
                    </td>
                    <td className={`r lb-num ${r.noTokens ? "lb-err" : "lb-muted"}`}>{r.noTokens}</td>
                  </tr>
                ))}
              </tbody>
              <tfoot>
                <tr>
                  <td>Total</td>
                  <td className="r lb-num">{b.total.rows}</td>
                  <td className="r lb-num">{hm(b.total.shareMs)}</td>
                  <td className="r lb-num lb-muted">—</td>
                  <td className="r lb-num">{formatUsd(b.total.cost)}</td>
                  <td className="r lb-num">{b.total.noTokens}</td>
                </tr>
              </tfoot>
            </table>
          </div>
        </section>

        <section className="lb-panel dq" aria-label="Data quality">
          <div className="lb-panel-h">
            <span>Data quality</span>
            <span className="lb-panel-note">every gap still present in this run</span>
          </div>
          <div className="lb-panel-b">
            <ul>
              {dq.map((d) => (
                <li key={d.id}>
                  <span className={`n lb-num ${d.count || d.unknown ? "lb-err" : "ok"}`}>{d.unknown ? "?" : d.count}</span>
                  <span>
                    {d.detail.length ? (
                      <details>
                        <summary>{d.label}</summary>
                        <ul>
                          {d.detail.map((x) => (
                            <li key={x}>{x}</li>
                          ))}
                        </ul>
                      </details>
                    ) : (
                      d.label
                    )}
                  </span>
                </li>
              ))}
            </ul>
          </div>
        </section>
      </div>

      {/* Full width: a task row carries its title, too wide for half a row. */}
      <section className="lb-panel" aria-label="Cost per task">
        <div className="lb-panel-h">
          <span>
            Cost per task
            <Src kind="derived" title="Every dispatch whose key names the task (implementer, fixer, reviewer) summed." />
          </span>
          <span className="lb-panel-note">{`${tasks.length} tasks`}</span>
        </div>
        <div className="lb-scroll">
          <table className="lb-table">
            <thead>
              <tr><th>Task</th><th className="r">Time</th><th className="r">Cost</th></tr>
            </thead>
            <tbody>
              {tasks.map((k) => (
                <tr key={k.task}>
                  <td>
                    <div>{`Task ${k.task}`}</div>
                    {titles.get(k.task) && <div className="lb-hint">{titles.get(k.task)}</div>}
                  </td>
                  <td className="r lb-num">{hm(k.shareMs)}</td>
                  <td className="r lb-num">{formatUsd(k.cost)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>
      <section className="lb-panel" aria-label="Cost per verify round">
        <div className="lb-panel-h">
          <span>
            Cost per verify round
            <Src kind="derived" title="A round's verify rows plus the in-run fix tasks whose Opener names that round, with their gated reviewers." />
          </span>
          <span className="lb-panel-note">{`${run.costPerVerifyRound.length} rounds`}</span>
        </div>
        <div className="lb-scroll">
          <table className="lb-table">
            <thead>
              <tr><th>Round</th><th className="r">Opener</th><th className="r">Departures</th><th className="r">Time</th><th className="r">Cost</th></tr>
            </thead>
            <tbody>
              {run.costPerVerifyRound.map((r) => {
                const dep = c.departures.value.find((d) => d.round === r.round || d.round.startsWith(`${r.round}-`));
                return (
                  <tr key={r.round}>
                    <td>{/fix-(\d+)/.exec(r.round)?.[1] ?? r.round}</td>
                    <td className="r lb-num">{r.round}</td>
                    <td className="r lb-num">{dep ? dep.departures : "—"}</td>
                    <td className="r lb-num">{hm(r.shareMs)}</td>
                    <td className="r lb-num">{formatUsd(r.cost)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>
      </>
      )}
    </section>
  );
}

export function RunDetail({ project, change }: RunDetailProps) {
  const state = useRunDetail(project, change);
  const now = Date.now();
  const sessions = useMemo(() => (state.status === "ready" ? groupSessions(state.stageRuns) : []), [state]);

  const key = jiraKey(change);
  // A self-review sub-run's own page: its work is one panel, Main, with no sub-run of its own.
  const isSub = change.startsWith("self-review-");
  const board = state.status === "ready" ? state.board : undefined;
  const finished = board?.state === "FINISHED";

  // The stages an unfinished change has still to run: its command's stages after the furthest one it ran.
  const runs0 = state.status === "ready" ? state.stageRuns : [];
  const latest = [...runs0].sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt))[0];
  const command = latest && board?.state !== "FINISHED" ? latest.command : undefined;
  const [order, setOrder] = useState<string[]>([]);
  useEffect(() => {
    if (!command) return;
    let live = true;
    listStages(command)
      .then((r) => live && setOrder(r.stages))
      .catch(() => live && setOrder([]));
    return () => {
      live = false;
    };
  }, [command]);
  const ran = new Set(runs0.map((r) => r.stage));
  const furthest = Math.max(-1, ...order.map((s, i) => (ran.has(s) ? i : -1)));
  // An interactive session's upcoming lanes are its followed request's stages still to run.
  const interactive = board !== undefined && isInteractive(board);
  const focus = interactive ? focusRequest(board, runs0) : undefined;
  const upcoming = interactive
    ? board.state === "FINISHED" || focus === undefined
      ? []
      : requestSteps(runs0, focus).filter((s) => s.state === "todo").map((s) => s.stage)
    : command
      ? order.slice(furthest + 1).filter((s) => !ran.has(s))
      : [];

  // The phase panels' records, the self-review sub-run and the cost attribution: all from the one polled read.
  const run = state.status === "ready" ? state.run : undefined;
  const dispatches = run?.dispatches ?? NONE_DISPATCHES;
  const headless = run?.headless ?? [];
  const findings = run?.findings ?? [];
  const decision: Decision | null = run?.decisions?.[0]?.decision ?? null;
  const changeSteps = run?.steps ?? [];
  const [groups, setGroups] = useState<RoleGroups | null>(null);
  useEffect(() => {
    let live = true;
    fetchRoles()
      .then((entries) => live && setGroups(roleGroups(entries)))
      .catch(() => undefined);
    return () => {
      live = false;
    };
  }, []);
  const [allRuns, setAllRuns] = useState(false);
  const [timelineOpen, setTimelineOpen] = useState(false);
  // The self-review sub-run, change self-review-<name> in whichever project hosts the tooling: its
  // stage runs, dispatches and findings belong to this change's Self-review phase.
  const subRun = run?.selfReviewRun;
  const sub = useMemo(() => (subRun ? { project: subRun.project, name: subRun.name, runs: subRun.stageRuns, dispatches: subRun.dispatches, findings: subRun.findings } : null), [subRun]);
  // A sub-run's findings are recorded under the change it reviews, in whichever project hosts that;
  // the run payload does not carry them, so they are read once per load.
  const [parentFindings, setParentFindings] = useState<SelfReviewFinding[]>([]);
  useEffect(() => {
    if (!isSub) return;
    let live = true;
    findChanges(change.slice("self-review-".length))
      .then((r) => {
        const c = r?.records?.[0];
        return c ? listSelfReviewFindings(c.projectKey, c.name) : [];
      })
      .then((f) => live && setParentFindings(f ?? []))
      .catch(() => live && setParentFindings([]));
    return () => {
      live = false;
    };
  }, [change, isSub]);
  const phaseRuns = useMemo(() => [...runs0, ...(sub?.runs ?? [])], [runs0, sub]);
  const steps = useMemo(
    () => phaseSteps(run?.costs.steps ?? NONE_STEPS, run?.dispatches ?? NONE_DISPATCHES, run?.selfReviewRun?.dispatches ?? NONE_DISPATCHES),
    [run],
  );
  const allFindings = [...findings, ...(sub?.findings ?? [])];
  const models = run?.costs.models;
  const versionOf = (model: string) => models?.[model] ?? formatModel(model);
  const srSteps = steps.filter((x) => x.phase === "Self-review");
  const srRuns = phaseRuns.filter((r) => stagePhase(r.stage) === "Self-review");
  const mainSteps = steps.filter((x) => x.phase !== "Self-review");
  const mainRuns = runs0.filter((r) => stagePhase(r.stage) !== "Self-review");
  const srStatus = workStatus(srRuns, finished);
  const srStarted = srRuns.length > 0 || board?.currentStage === "flow.self-review";
  // The tasks Main works on: every running dispatch's, a task group's each, else the plan's in-progress one.
  const running = mainSteps.flatMap((d) => (d.endedAt ? [] : dispatchTasks(d)));
  const mainCurrentTasks = finished ? [] : running.length ? running : (board?.tasks ?? []).filter((t) => t.state === "in progress").map((t) => t.n);
  const srOpen = !finished && (board?.currentStage === "flow.self-review" || srRuns.some((r) => !r.endedAt));
  const srView = isSub
    ? selfReviewView(steps, board?.tasks, findings.length + parentFindings.length, srOpen, runs0.length > 0, now)
    : selfReviewView(srSteps, board?.selfReviewTasks, allFindings.length, srOpen, srStarted, now);
  const srCost = run?.costs.selfReview?.cost ?? null;
  // The self-review panel and its tasks open while it runs, until the operator toggles them.
  const [srToggled, setSrToggled] = useState<boolean | null>(null);
  const srPanelOpen = srToggled ?? srOpen;

  return (
    <RoleGroupsContext.Provider value={groups}>
    <section aria-label={`Run detail: ${project}/${change}`} className="dashboard lb lb-run">
      <div className="lb-crumb">
        <a href="#/state-board">← Live state board</a>
      </div>
      <div className="lb-runhead">
        <div className="lb-title">
          <h2>{change}</h2>
          {board && <StatePill row={board} />}
        </div>
        {/* The header names the project (kan-183), it does not key it -- the
            section's own aria-label and useRunDetail's request keep the full
            key, since that is the route's identity. */}
        <p className="lb-sub">
          Project {projectLabel(project)}
          {key && ` · ${key}`}
          {board && ` · updated ${formatRelative(board.updatedAt, now)}`}
        </p>
      </div>

      {state.status === "loading" && <p role="status">Loading…</p>}
      {state.status === "error" && (
        <p role="alert" className="view-error">
          Failed to load: {state.message}
        </p>
      )}
      {state.status === "ready" &&
        (() => {
          const runs = state.stageRuns;
          const latestRuns = interactive ? INTERACTIVE_RUNS : LATEST_RUNS;
          const { summary } = state;
          const openRun = finished ? undefined : runs.filter((r) => !r.endedAt).sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt))[0];
          const t0 = runs.length ? Math.min(...runs.map((r) => Date.parse(r.startedAt))) : now;
          const t1 = runs.length ? Math.max(...runs.map((r) => runEnd(r, now))) : now;
          const active = runs.reduce((a, r) => a + runEnd(r, now) - Date.parse(r.startedAt), 0);
          const measured = runs.filter((r) => readTotalInputTokens(r.metrics) !== null);
          const input = measured.reduce((a, r) => a + (readTotalInputTokens(r.metrics) ?? 0), 0);
          const cached = runs.reduce((a, r) => a + (readCacheReadTokens(r.metrics) ?? 0), 0);
          // Subagents are the non-inline dispatches; the main session leads as
          // "main" while a stage is open, on its inline dispatch when it runs one.
          const subagents = finished ? [] : (board?.subagents ?? []).filter((d) => !d.inline);
          const words = new Map<string, string>();
          for (const r of runs) for (const row of readDispatchRows(r.metrics)) if (row.description) words.set(row.description.split(/\s/)[0], row.description);
          const inline = finished ? undefined : board?.subagents?.find((d) => d.inline);
          // An interactive session with no request in progress and no stage open waits for the operator's next one.
          const waitingNext = !finished && interactive && interactiveWaiting(board);
          // Between stages the main session still counts while a dispatch runs or it waits for the next request.
          const lastRun = [...runs].sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt))[0];
          const betweenStages = !finished && !openRun && lastRun && board !== undefined && ((board.subagents?.length ?? 0) > 0 || waitingNext);
          const mainRun = openRun ?? (betweenStages ? lastRun : undefined);
          // A stage the session just opened carries no harvested metrics yet: main keeps the latest measured run's model and effort.
          const mainMetrics = [mainRun, ...[...runs].sort((a, b) => Date.parse(b.startedAt) - Date.parse(a.startedAt))].find((r) => r && readMainModels(r.metrics))?.metrics;
          const mainAgent = mainRun && {
            what: waitingNext ? "waiting for the next request" : inline ? inlineWhat(inline, board?.tasks) : openRun ? `${stageLabel(openRun.stage)}${board && agentsDone(board) ? ", wrapping up after its agents" : ""}` : `between stages, after ${stageLabel(mainRun.stage)}`,
            // The inline dispatch's pair is the one it was asked for, not the main session's own: measured models lead.
            model: readMainModels(mainMetrics)?.map(formatModel).join(", ") ?? (inline ? formatModel(inline.modelVersion ?? inline.model) : "—"),
            effort: readEffort(mainMetrics) ?? undefined,
            since: inline?.startedAt ?? (openRun ? openRun.startedAt : (mainRun.endedAt ?? mainRun.startedAt)),
          };
          const agentCount = subagents.length + (mainAgent ? 1 : 0);
          const mainStatus: AgentStatus = waitingNext
            ? "idle"
            : !inline && subagents.length > 0
              ? "waiting"
              : "running";
          // The self-review sub-run is this change's work, recorded under its own change: Total carries it once.
          const subCost = measuredSum((sub?.runs ?? []).map((r) => readCostUsd(r.metrics)));
          // The change's headless calls run outside every stage run: Total carries them once, as Main's header does.
          const headlessCost = measuredSum(headless.map((h) => h.costUSD));
          // A stage with a run that recorded usage but holds no cost is unpriced: a partial sum would read as its total.
          const unpricedStages = new Set<string>();
          // A sub-run's every run is Self-review, so its rail splits by what each run did.
          const byStage = isSub ? selfReviewCosts(runs, dispatches, unpricedStages) : new Map<string, number>();
          if (!isSub)
            for (const r of runs) {
              const cost = readCostUsd(r.metrics);
              if (cost === null && hasUsage(r)) unpricedStages.add(r.stage);
              byStage.set(r.stage, (byStage.get(r.stage) ?? 0) + (cost ?? 0));
            }
          // Total carries the sub-run too, so its unpriced runs leave Total unpriced as well.
          const unpricedTotal = [...unpricedStages].map(stageLabel);
          if ((sub?.runs ?? []).some((r) => readCostUsd(r.metrics) === null && hasUsage(r))) unpricedTotal.push("Self-review sub-run");
          const totalCost = unpricedTotal.length ? null : measuredSum([summary.totalCostUsd, subCost, headlessCost]);
          // A stage that cost nothing, or was never measured, is neither listed nor counted in "N more".
          const { shown: stageCost, rest: restStages, max: maxStage } = topCosts(byStage, unpricedStages, TOP_STAGES);
          const sessionOf = (run: StageRunDTO) => sessions.find((s) => s.runs.includes(run))?.label ?? "";
          const timelinePanel = (
          <section className="lb-panel" aria-label="Timeline" style={interactive ? { order: 5 } : undefined}>
            <div className="lb-panel-h">
              <span>Timeline</span>
              <span className="lb-legend">
                <span>
                  <i className="lb-sw completed" />
                  completed
                </span>
                <span>
                  <i className="lb-sw failed" />
                  failed
                </span>
                <span>
                  <i className="lb-sw open" />
                  running
                </span>
                <button type="button" className="lb-fchip" aria-expanded={timelineOpen} onClick={() => setTimelineOpen(!timelineOpen)}>
                  {timelineOpen ? "Hide timeline" : "Show timeline"}
                </button>
              </span>
            </div>
            {timelineOpen && (
              <div className="lb-panel-b lb-scroll">
                <StageTimeline stageRuns={runs} sessionOf={sessionOf} upcoming={upcoming} />
              </div>
            )}
          </section>
          );
          const stageRunsPanel = (
          <section className="lb-panel" aria-label="Stage runs" style={interactive ? { order: 6 } : undefined}>
            <div className="lb-panel-h">
              <span>Stage runs</span>
              <span className="lb-panel-note">
                click a row for its dispatches
                {runs.length > latestRuns && (
                  <>
                    {" · "}
                    <button type="button" className="lb-fchip" onClick={() => setAllRuns(!allRuns)}>
                      {allRuns ? `Show latest ${latestRuns}` : `Show all ${runs.length}`}
                    </button>
                  </>
                )}
              </span>
            </div>
            <StageRunTable
              stageRuns={allRuns ? runs : [...runs].sort((a, b) => Date.parse(a.startedAt) - Date.parse(b.startedAt)).slice(-latestRuns)}
              records={dispatches}
              requests={interactive}
            />
          </section>
          );
          // An interactive session's every request by its stage runs' cost, costliest first -- never folded.
          const { bars: requestCost, max: maxRequest } = requestCosts(runs.map((r) => ({ request: r.request, cost: readCostUsd(r.metrics) })));
          const requestCostPanel = (
          <section className="lb-panel" aria-label="Cost by request" style={{ order: 7 }}>
            <div className="lb-panel-h">
              <span>Cost by request</span>
            </div>
            <div className="lb-panel-b">
              {requestCost.map(([n, cost]) => (
                <div key={n} className="lb-hbar">
                  <span className="lb-n" title={board?.tasks?.find((t) => t.n === n)?.title}>
                    Request {n}
                  </span>
                  <span className="lb-t">
                    <span style={{ width: `${barWidth(cost, maxRequest)}%` }} />
                  </span>
                  <span className="r lb-num">{formatUsd(cost)}</span>
                </div>
              ))}
            </div>
          </section>
          );
          const costPanel = (
          <section className="lb-panel" aria-label="Cost by stage" style={{ order: interactive ? 7 : 3 }}>
            <div className="lb-panel-h">
              <span>Cost by stage</span>
            </div>
            <div className="lb-panel-b">
              {stageCost.map(([stage, cost]) => (
                <div key={`stage-${stage}`} className="lb-hbar">
                  <span className="lb-n" title={stage}>
                    <span title={stage}>{stageLabel(stage)}</span>
                  </span>
                  <span className="lb-t">
                    <span style={{ width: `${barWidth(cost, maxStage)}%` }} />
                  </span>
                  <span className="r lb-num">{formatUsd(cost)}</span>
                </div>
              ))}
              {[...unpricedStages].map((stage) => (
                <div key={`unpriced-${stage}`} className="lb-hbar">
                  <span className="lb-n" title={stage}>
                    <span title={stage}>{stageLabel(stage)}</span>
                  </span>
                  <span className="lb-t" />
                  <span className="r lb-num">
                    <span className="lb-muted">unpriced</span>
                  </span>
                </div>
              ))}
              {restStages.length > 0 && (
                <div className="lb-hbar lb-muted" data-testid="stage-cost-rest" title={restStages.map(([s]) => stageLabel(s)).join(", ")}>
                  <span className="lb-n">{restStages.length} more</span>
                  <span />
                  <span className="r lb-num">{formatUsd(restStages.reduce((a, [, v]) => a + v, 0))}</span>
                </div>
              )}
            </div>
          </section>
          );

          return (
            <>
              <section className="lb-panel lb-strip" aria-label="Run totals">
                <Kpi
                  label="Total cost"
                  value={<span className="lb-num">{unpricedTotal.length ? "unpriced" : totalCost === null ? "—" : formatUsd(totalCost)}</span>}
                  hint={`${summary.runCount} stage runs, ${summary.measuredRuns} measured${subCost !== null ? ` · incl. self-review sub-run ${formatUsd(subCost)}` : ""}${unpricedTotal.length ? ` · unpriced: ${unpricedTotal.join(", ")}` : ""}`}
                />
                <Kpi label="Active time" value={<span className="lb-num">{formatSpan(active)}</span>} hint={`wall clock ${formatSpan(t1 - t0)}`} />
                <Kpi
                  label="Input tokens"
                  value={<span className="lb-num">{measured.length === 0 ? "—" : `${(input / 1e6).toFixed(2)}M`}</span>}
                  hint={input > 0 ? `cache reads ${Math.round((cached / input) * 100)}%` : undefined}
                />
                {board && (
                  <span className="lb-strip-main" role="group" aria-label="Main totals">
                    <Kpi label="Fix rounds" value={<span className="lb-num">{board.fixRounds}</span>} />
                    <Kpi label="Full panel runs" value={<span className="lb-num">{board.fullPanelRuns}</span>} hint={`of ${board.panelRuns} panel rounds`} />
                    <Kpi label="Reviewer runs" value={<span className="lb-num">{board.reviewerRuns}</span>} />
                    <Kpi label="Findings" value={<Cim c={board.critical} i={board.important} m={board.minor} />} />
                  </span>
                )}
              </section>

              {/* Two independent stacks right under the KPI strip -- agents and work panels left, their plans right -- each card its own height; an interactive session's stage runs and cost rail join them. */}
              <div className={`lb-work${interactive ? " lb-work-interactive" : ""}`}>
                <div className="lb-work-col">
              {agentCount > 0 && (
                  <section className="lb-panel" aria-label="Agents" style={{ order: 0 }}>
                    <div className="lb-panel-h">
                      <span>Agents running</span>
                      <span className="lb-panel-note">{agentCount}</span>
                    </div>
                    <table className="lb-table lb-agents">
                      <thead>
                        <tr>
                          <th>Agent</th>
                          <th>Status</th>
                          <th>Doing</th>
                          <th>Model · effort</th>
                          <th className="r">For</th>
                        </tr>
                      </thead>
                      <tbody>
                        {mainAgent && (
                          <tr className="main">
                            <td>
                              Main
                            </td>
                            <td>
                              <StatusDot status={mainStatus} bare={interactive} />
                            </td>
                            <td className="lb-clip" title={mainAgent.what}>{mainAgent.what}</td>
                            <td>
                              {mainAgent.model}
                              {mainAgent.effort && ` · ${mainAgent.effort}`}
                            </td>
                            <td className="r lb-num">{formatSpan(now - Date.parse(mainAgent.since))}</td>
                          </tr>
                        )}
                        {subagents.map((d, i) => (
                          <tr key={`${d.key ?? d.role}-${i}`} className="sub">
                            <td>
                              <span className="lb-agent-branch">⎿</span> {d.role}
                              {panelSlot(d.role, d.key) && ` · ${panelSlot(d.role, d.key)}`}
                            </td>
                            <td>
                              <StatusDot status="running" bare={interactive} />
                            </td>
                            <td className="lb-clip" title={inlineWhat(d, board?.tasks, words)}>
                              {inlineWhat(d, board?.tasks, words)}
                            </td>
                            <td>
                              {d.modelVersion ? formatModel(d.modelVersion) : versionOf(d.model)}
                              {knownEffort(d.effort) && ` · ${d.effort}`}
                            </td>
                            <td className="r lb-num">{formatSpan(now - Date.parse(d.startedAt))}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </section>
              )}

                  {isSub ? (
                    <WorkPanel title="Main" runs={runs0} finished={finished} now={now} nowText={srView.nowText} progress={srView.progress} summary={srView.summary} costs={state.run.costs.main} order={1} />
                  ) : interactive ? (
                    <>
                      <WorkPanel title="Main" runs={mainRuns} finished={finished} now={now} order={1} costs={state.run.costs.main} summary="" />
                      {srStarted && (
                        <WorkPanel
                          title="Self-review"
                          runs={srRuns}
                          finished={finished}
                          now={now}
                          costs={state.run.costs.selfReview ?? EMPTY_PANEL}
                          order={3}
                          open={srPanelOpen}
                          onToggle={() => setSrToggled(!srPanelOpen)}
                          nowText={srView.nowText}
                          progress={srView.progress}
                          summary={srView.summary}
                        />
                      )}
                    </>
                  ) : (
                    <>
                      <WorkPanel
                        title="Main"
                        runs={mainRuns}
                        finished={finished}
                        now={now}
                        order={1}
                        costs={state.run.costs.main}
                        nowText={srOpen ? "Running the self-review" : mainNow(mainRuns, mainSteps, board?.tasks, finished, now)}
                        progress={mainProgress(mainRuns, finished).map((x) => ({
                          label: x.phase.toLowerCase(),
                          // The self-review runs in its own sub-run, so Main's own stages never carry it.
                          state: x.phase !== "Self-review" ? x.state : srOpen ? "current" : srStatus === "done" ? "done" : x.state,
                        }))}
                        summary={mainSummary(board?.tasks, mainSteps)}
                        note={
                          srStarted && (
                            <div data-testid="main-self-review">
                              <strong>Self-review:</strong> {PHASE_STATUS_LABEL[srStatus]} · {srView.summary}
                              {srCost !== null && ` · ${formatUsd(srCost)}`}
                            </div>
                          )
                        }
                      />
                      <WorkPanel
                        title="Self-review"
                        runs={srRuns}
                        finished={finished}
                        now={now}
                        costs={state.run.costs.selfReview ?? EMPTY_PANEL}
                        order={3}
                        open={srPanelOpen}
                        onToggle={() => setSrToggled(!srPanelOpen)}
                        extra={sub && <a href={`#/run/${encodeURIComponent(sub.project)}/${encodeURIComponent(sub.name)}`}>sub-run</a>}
                        nowText={srView.nowText}
                        progress={srView.progress}
                        summary={srView.summary}
                      />
                    </>
                  )}
                  {interactive && timelinePanel}
                  {interactive && stageRunsPanel}
                </div>
                <div className="lb-work-col">
                  {changeSteps.length > 0 && <StepsPanel steps={changeSteps} order={1} />}
                  {board?.tasks &&
                    (interactive ? (
                      <RequestsPanel tasks={board.tasks} order={2} />
                    ) : (
                      <TasksPanel title="Tasks" tasks={board.tasks} current={isSub ? [srView.currentTask ?? 0] : mainCurrentTasks} order={2} />
                    ))}
                  {!isSub && board?.selfReviewTasks && (
                    <TasksPanel title="Self-review tasks" tasks={board.selfReviewTasks} current={[srView.currentTask ?? 0]} open={srPanelOpen} order={4} />
                  )}
                  {!interactive && costPanel}
                  {interactive && requestCostPanel}
                  {interactive && costPanel}
                </div>
              </div>

              {!interactive && (
                <>
                  {decision && <DecisionsPanel decision={decision} dispatches={[...dispatches, ...(state.run.costs.panelDispatches ?? [])]} versionOf={versionOf} titles={new Map((board?.tasks ?? []).map((t) => [String(t.n), t.title]))} />}
                  {timelinePanel}
                  {stageRunsPanel}
                </>
              )}
              <TimeCostBreakdown run={state.run.timings} titles={new Map((board?.tasks ?? []).map((t) => [String(t.n), t.title]))} />
            </>
          );
        })()}
    </section>
    </RoleGroupsContext.Provider>
  );
}
