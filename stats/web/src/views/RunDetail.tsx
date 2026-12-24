// RunDetail opens one change -- "#/run/<project>/<change>" -- laid out as the
// approved prototype's run view (spectre/changes/kan-1048-rework-live-board-and-run-view/design.md):
// a back link, a header with the state pill, project, Jira key and last
// update, one KPI strip, the work panels beside a Cost by stage rail, and a
// closed Details section holding Decisions, the stage timeline and the
// session-grouped stage runs. It carries no filter of any kind
// (board-chip-filters-run-none).
//
// A /flow-interactive session's view (KAN-1061) swaps the Tasks slot for its
// Requests, Main's phases for the followed request's steps, and leads Stage
// runs with a Request column and lists the latest six. Its work area is the
// prototype's 3fr/2fr grid: Agents and Main left, Requests and Cost by stage
// right; each agent's status is its dot alone.
//
// Everything comes from one polled read, GET /api/v1/runs/{project}/{change}
// (hooks/useRunDetail.ts): the KPI strip's totals are its cost-per-change
// summary, each work panel's cost lines its server-side attribution, and
// state and last update the change's state board row.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { StageRunTable, groupSessions, readDispatchRows, runEnd } from "../components/StageRunTable";
import { StageTimeline } from "../components/StageTimeline";
import { useRunDetail } from "../hooks/useRunDetail";
import { formatModel, formatRelative, formatSpan, formatUsd } from "../format";
import { readCacheReadTokens, readCostUsd, readEffort, readMainModels, readTotalInputTokens } from "../metrics";
import { projectLabel } from "../lib/projectLabel";
import { DecisionsPanel, type Decision } from "../components/DecisionsPanel";
import { AgentsPanel, type AgentStatus } from "../components/run/AgentsPanel";
import { RequestCostPanel, StageCostPanel } from "../components/run/CostPanels";
import { DetailsSection } from "../components/run/DetailsSection";
import { RequestsPanel, StepsPanel, TasksPanel } from "../components/run/PlanPanels";
import { RoleGroupsContext, WorkPanel } from "../components/run/WorkPanel";
import { agentsDone, dispatchTasks } from "../lib/runningTask";
import { stageLabel } from "../lib/stageLabel";
import { StatePill } from "./StateBoard";
import { stagePhase } from "../lib/phase";
import { mainNow, mainProgress, mainSummary } from "../lib/mainNow";
import { focusRequest, interactiveWaiting, isInteractive, requestSteps } from "../lib/interactive";
import {
  PHASE_STATUS_LABEL,
  hasUsage,
  inlineWhat,
  jiraKey,
  measuredSum,
  phaseSteps,
  NONE_DISPATCHES,
  NONE_STEPS,
  requestCosts,
  roleGroups,
  selfReviewView,
  topCosts,
  workStatus,
  type RoleGroups,
} from "../lib/runDetail";
import { fetchRoles, listStages, type StageRunDTO } from "../api";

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

/** How many of the costliest stages Cost by stage lists before folding the rest into one line. */
const TOP_STAGES = 10;

/** How many of the latest stage runs the collapsed Stage runs table shows. */
const LATEST_RUNS = 5;
/** An interactive session's Stage runs: the prototype's six latest rows. */
const INTERACTIVE_RUNS = 6;

export function RunDetail({ project, change }: RunDetailProps) {
  const state = useRunDetail(project, change);
  const now = Date.now();
  const sessions = useMemo(() => (state.status === "ready" ? groupSessions(state.stageRuns) : []), [state]);

  const key = jiraKey(change);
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

  // The phase panels' records and the cost attribution: all from the one polled read.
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
  const steps = useMemo(
    () => phaseSteps(run?.costs.steps ?? NONE_STEPS, run?.dispatches ?? NONE_DISPATCHES),
    [run],
  );
  const models = run?.costs.models;
  const versionOf = (model: string) => models?.[model] ?? formatModel(model);
  const srSteps = steps.filter((x) => x.phase === "Self-review");
  const srRuns = runs0.filter((r) => stagePhase(r.stage) === "Self-review");
  const mainSteps = steps.filter((x) => x.phase !== "Self-review");
  const mainRuns = runs0.filter((r) => stagePhase(r.stage) !== "Self-review");
  const srStatus = workStatus(srRuns, finished);
  const srStarted = srRuns.length > 0 || board?.currentStage === "flow.self-review";
  // The tasks Main works on: every running dispatch's, a task group's each, else the plan's in-progress one.
  const running = mainSteps.flatMap((d) => (d.endedAt ? [] : dispatchTasks(d)));
  const mainCurrentTasks = finished ? [] : running.length ? running : (board?.tasks ?? []).filter((t) => t.state === "in progress").map((t) => t.n);
  const srOpen = !finished && (board?.currentStage === "flow.self-review" || srRuns.some((r) => !r.endedAt));
  const srView = selfReviewView(srSteps, findings.length, srOpen, srStarted, now);
  const srCost = run?.costs.selfReview.cost ?? null;
  // The self-review panel opens while it runs, until the operator toggles it.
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
          // The change's headless calls run outside every stage run: Total carries them once, as Main's header does.
          const headlessCost = measuredSum(headless.map((h) => h.costUSD));
          // A stage with a run that recorded usage but holds no cost is unpriced: a partial sum would read as its total.
          const unpricedStages = new Set<string>();
          const byStage = new Map<string, number>();
          for (const r of runs) {
            const cost = readCostUsd(r.metrics);
            if (cost === null && hasUsage(r)) unpricedStages.add(r.stage);
            byStage.set(r.stage, (byStage.get(r.stage) ?? 0) + (cost ?? 0));
          }
          const unpricedTotal = [...unpricedStages].map(stageLabel);
          const totalCost = unpricedTotal.length ? null : measuredSum([summary.totalCostUsd, headlessCost]);
          // A stage that cost nothing, or was never measured, is neither listed nor counted in "N more".
          const { shown: stageCost, rest: restStages, max: maxStage } = topCosts(byStage, unpricedStages, TOP_STAGES);
          const sessionOf = (run: StageRunDTO) => sessions.find((s) => s.runs.includes(run))?.label ?? "";
          const timelinePanel = (
          <section className="lb-panel" aria-label="Timeline">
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
              </span>
            </div>
            <div className="lb-panel-b lb-scroll">
              <StageTimeline stageRuns={runs} sessionOf={sessionOf} upcoming={upcoming} />
            </div>
          </section>
          );
          const stageRunsPanel = (
          <section className="lb-panel" aria-label="Stage runs">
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
          const requestCostPanel = <RequestCostPanel bars={requestCost} max={maxRequest} tasks={board?.tasks} />;
          const costPanel = (
            <StageCostPanel bars={stageCost} max={maxStage} unpriced={unpricedStages} rest={restStages} order={interactive ? 7 : 3} />
          );

          return (
            <>
              <section className="lb-panel lb-strip" aria-label="Run totals">
                <Kpi
                  label="Total cost"
                  value={<span className="lb-num">{unpricedTotal.length ? "unpriced" : totalCost === null ? "—" : formatUsd(totalCost)}</span>}
                  hint={`${summary.runCount} stage runs, ${summary.measuredRuns} measured${unpricedTotal.length ? ` · unpriced: ${unpricedTotal.join(", ")}` : ""}`}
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

              {/* Two independent stacks right under the KPI strip -- agents and work panels left, their plans right -- each card its own height; an interactive session's cost rail joins them. */}
              <div className={`lb-work${interactive ? " lb-work-interactive" : ""}`}>
                <div className="lb-work-col">
              {agentCount > 0 && (
                <AgentsPanel
                  count={agentCount}
                  mainAgent={mainAgent}
                  mainStatus={mainStatus}
                  subagents={subagents}
                  interactive={interactive}
                  tasks={board?.tasks}
                  words={words}
                  versionOf={versionOf}
                  now={now}
                />
              )}

                  {interactive ? (
                    <>
                      <WorkPanel title="Main" runs={mainRuns} finished={finished} now={now} order={1} costs={state.run.costs.main} summary="" />
                      {srStarted && (
                        <WorkPanel
                          title="Self-review"
                          runs={srRuns}
                          finished={finished}
                          now={now}
                          costs={state.run.costs.selfReview}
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
                          // Main's runs leave the self-review's out.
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
                        costs={state.run.costs.selfReview}
                        order={3}
                        open={srPanelOpen}
                        onToggle={() => setSrToggled(!srPanelOpen)}
                        nowText={srView.nowText}
                        progress={srView.progress}
                        summary={srView.summary}
                      />
                    </>
                  )}
                </div>
                <div className="lb-work-col">
                  {changeSteps.length > 0 && <StepsPanel steps={changeSteps} order={1} />}
                  {board?.tasks &&
                    (interactive ? (
                      <RequestsPanel tasks={board.tasks} order={2} />
                    ) : (
                      <TasksPanel tasks={board.tasks} current={mainCurrentTasks} order={2} />
                    ))}
                  {!interactive && costPanel}
                  {interactive && requestCostPanel}
                  {interactive && costPanel}
                </div>
              </div>

              <DetailsSection>
                {decision && <DecisionsPanel decision={decision} dispatches={dispatches} versionOf={versionOf} titles={new Map((board?.tasks ?? []).map((t) => [String(t.n), t.title]))} />}
                {timelinePanel}
                {stageRunsPanel}
              </DetailsSection>
            </>
          );
        })()}
    </section>
    </RoleGroupsContext.Provider>
  );
}
