// The run view's cost bars: by request and by stage.
import type { PlanTask } from "../../api";
import { formatUsd } from "../../format";
import { barWidth, type CostBar } from "../../lib/runDetail";
import { stageLabel } from "../../lib/stageLabel";

export function RequestCostPanel({ bars, max, tasks }: { bars: [number, number][]; max: number; tasks?: PlanTask[] }) {
  return (
    <section className="lb-panel" aria-label="Cost by request" style={{ order: 7 }}>
      <div className="lb-panel-h">
        <span>Cost by request</span>
      </div>
      <div className="lb-panel-b">
        {bars.map(([n, cost]) => (
          <div key={n} className="lb-hbar">
            <span className="lb-n" title={tasks?.find((t) => t.n === n)?.title}>
              Request {n}
            </span>
            <span className="lb-t">
              <span style={{ width: `${barWidth(cost, max)}%` }} />
            </span>
            <span className="r lb-num">{formatUsd(cost)}</span>
          </div>
        ))}
      </div>
    </section>
  );
}

export function StageCostPanel({ bars, max, unpriced, rest, order }: { bars: CostBar[]; max: number; unpriced: Set<string>; rest: CostBar[]; order: number }) {
  return (
    <section className="lb-panel" aria-label="Cost by stage" style={{ order }}>
      <div className="lb-panel-h">
        <span>Cost by stage</span>
      </div>
      <div className="lb-panel-b">
        {bars.map(([stage, cost]) => (
          <div key={`stage-${stage}`} className="lb-hbar">
            <span className="lb-n" title={stage}>
              <span title={stage}>{stageLabel(stage)}</span>
            </span>
            <span className="lb-t">
              <span style={{ width: `${barWidth(cost, max)}%` }} />
            </span>
            <span className="r lb-num">{formatUsd(cost)}</span>
          </div>
        ))}
        {[...unpriced].map((stage) => (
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
        {rest.length > 0 && (
          <div className="lb-hbar lb-muted" data-testid="stage-cost-rest" title={rest.map(([s]) => stageLabel(s)).join(", ")}>
            <span className="lb-n">{rest.length} more</span>
            <span />
            <span className="r lb-num">{formatUsd(rest.reduce((a, [, v]) => a + v, 0))}</span>
          </div>
        )}
      </div>
    </section>
  );
}
