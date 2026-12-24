// One of the run view's work panels, Main or Self-review, and the stage grouping of its role lines.
import { Fragment, createContext, useContext, type ReactNode } from "react";
import type { PanelCost, StageRunDTO } from "../../api";
import { formatSpan, formatUsd } from "../../format";
import type { ProgressState } from "../../lib/mainNow";
import { PHASE_STATUS_LABEL, groupByStage, workStatus, type RoleGroups } from "../../lib/runDetail";
import { runEnd } from "../StageRunTable";

/** A role's cost cell when none of its dispatches is priced, by why. */
const UNPRICED_COST: Record<string, string> = { inline: "in main session", "never ran": "never ran", "no agent id": "unattributed", "—": "—" };

export const RoleGroupsContext = createContext<RoleGroups | null>(null);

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

/** One step of a progress line: its label and whether it is done, current or still to come. */
type Progress = { label: string; state: ProgressState }[];

/**
 * One of the run view's two work panels, Main or Self-review: a header with
 * its status, active time, cost and summary; a Now line and its progress on
 * one line; a line per role of its dispatches. A collapsible panel -- one
 * given onToggle -- shows its header alone while closed.
 */
export function WorkPanel({
  title,
  runs,
  finished = false,
  now,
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
  const { cost, planner, roles, unrecorded, headless: headlessLines, main } = costs;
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
    ...(unrecorded
      ? [
          {
            role: "unrecorded",
            node: (
              <li key="unrecorded" data-testid="phase-role" title="Agents that ran with no recorded dispatch row">
                <span className="lb-role">
                  unrecorded <span className="lb-muted">×{unrecorded.count}</span>
                </span>
                <span className="lb-role-models">{unrecorded.models}</span>
                <span className="lb-num r">{formatUsd(unrecorded.cost)}</span>
                <span />
              </li>
            ),
          },
        ]
      : []),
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
              {main !== null && (
                <li data-testid="phase-role" className="lb-muted" title="the main session's own turns: dispatching, reading reports, acting on them">
                  <span className="lb-role">main session</span>
                  <span />
                  <span className="lb-num r">{formatUsd(main)}</span>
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
