// The run view's "Agents running" table: the main session and its subagents.
import type { ActiveSubagent, PlanTask } from "../../api";
import { formatModel, formatSpan } from "../../format";
import { inlineWhat } from "../../lib/runDetail";

export type AgentStatus = "running" | "waiting" | "needs-you" | "idle";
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

/** An effort a dispatch row really records -- "default" is the recorder's placeholder, never an effort. */
const knownEffort = (e: string | undefined) => (e && e !== "default" ? e : undefined);

export function AgentsPanel({
  count,
  mainAgent,
  mainStatus,
  subagents,
  interactive,
  tasks,
  words,
  versionOf,
  now,
}: {
  count: number;
  mainAgent?: { what: string; model: string; effort?: string; since: string };
  mainStatus: AgentStatus;
  subagents: ActiveSubagent[];
  interactive: boolean;
  tasks?: PlanTask[];
  words: Map<string, string>;
  versionOf: (model: string) => string;
  now: number;
}) {
  return (
    <section className="lb-panel" aria-label="Agents" style={{ order: 0 }}>
      <div className="lb-panel-h">
        <span>Agents running</span>
        <span className="lb-panel-note">{count}</span>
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
                {d.slot && ` · ${d.slot}`}
              </td>
              <td>
                <StatusDot status="running" bare={interactive} />
              </td>
              <td className="lb-clip" title={inlineWhat(d, tasks, words)}>
                {inlineWhat(d, tasks, words)}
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
  );
}
