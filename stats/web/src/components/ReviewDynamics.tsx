// ReviewDynamics -- Reviewers' "Dynamics" section: findings weighted score per
// dispatch for each review slot × model · effort, against the range just
// before it of the same length, over the view's Period and Project
// (GET /api/v1/stats/review-dynamics). The heatmap is drawn twice over that
// range: initial review dispatches only, then fix-round re-runs only. The
// slots it shows are GET /api/v1/slots', retired ones included, so only an
// invented slot is not drawn.
import { useEffect, useState } from "react";
import { fetchSlots, type HeatCell, type ReviewDynamicsRows } from "../api";
import { FINDING_WEIGHTS_TEXT, weightedOf } from "../format";
import { useStatsView } from "../hooks/useStatsView";
import { QueryState } from "./QueryState";

// byEffort orders effort names low → medium → high (then anything else by
// name), and any other names alphabetically.
const EFFORTS = ["low", "medium", "high"];
function byEffort(a: string, b: string): number {
  const rank = (n: string) => {
    const i = EFFORTS.indexOf(n.split(" ").pop()!);
    return i < 0 ? EFFORTS.length : i;
  };
  return rank(a) - rank(b) || a.localeCompare(b);
}

function Heatmap({ title, cells, previous }: { title: string; cells: HeatCell[]; previous: HeatCell[] }) {
  const rate = (c: HeatCell) => (c.dispatches === 0 ? 0 : weightedOf(c) / c.dispatches);
  const key = (c: { slot: string; model: string; effort: string }) => `${c.slot}|${c.model}|${c.effort}`;
  // Rows run busiest slot first, as the panel roster does; columns run by
  // model, then effort low → high (heatmap-order).
  const dispatches = new Map<string, number>();
  for (const c of cells) dispatches.set(c.slot, (dispatches.get(c.slot) ?? 0) + c.dispatches);
  const slots = [...dispatches.keys()].sort((a, b) => dispatches.get(b)! - dispatches.get(a)! || a.localeCompare(b));
  const cols = [...new Set(cells.map((c) => `${c.model}|${c.effort}`))]
    .map((k) => k.split("|"))
    .sort(([am, ae], [bm, be]) => am.localeCompare(bm) || byEffort(ae, be));
  const byKey = new Map(cells.map((c) => [key(c), c]));
  const prevByKey = new Map(previous.map((c) => [key(c), c]));
  const max = Math.max(0, ...cells.map(rate)) || 1;

  return (
    <div className="dynamics-panel" role="group" aria-label={title}>
      <h4>Weighted findings per dispatch: slot × model · effort — {title}</h4>
      <p className="dynamics-sub">
        Weighted finding = {FINDING_WEIGHTS_TEXT}. Darker = higher weighted score per dispatch. Arrow: change against the
        range just before, of the same length. Hover a cell for its counts and score.
      </p>
      <div className="dynamics-scroll">
        <table className="dynamics-heat">
          <thead>
            <tr>
              <th className="dynamics-heat-row" />
              {cols.map(([model, effort]) => (
                <th key={`${model}|${effort}`} scope="col">
                  {model}
                  <br />
                  {effort}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {slots.map((slot) => (
              <tr key={slot}>
                <th className="dynamics-heat-row" scope="row">
                  {slot}
                </th>
                {cols.map(([model, effort]) => {
                  const c = byKey.get(key({ slot, model, effort }));
                  if (!c || c.dispatches === 0) {
                    return (
                      <td key={model + effort} className="dynamics-heat-empty">
                        —
                      </td>
                    );
                  }
                  const r = rate(c);
                  const alpha = 0.12 + (0.78 * r) / max;
                  const prev = prevByKey.get(key(c));
                  const change = prev && rate(prev) > 0 ? ((r - rate(prev)) / rate(prev)) * 100 : null;
                  return (
                    <td
                      key={model + effort}
                      style={{
                        background: `rgba(var(--heat), ${alpha.toFixed(2)})`,
                        color: alpha > 0.55 ? "#111217" : "var(--text-primary)",
                      }}
                      title={`${slot} · ${model} ${effort}\n${c.dispatches} dispatches\n${c.critical} critical · ${c.important} important · ${c.minor} minor\n${r.toFixed(2)} weighted per dispatch`}
                    >
                      <div className="dynamics-heat-r">{r.toFixed(2)}</div>
                      {change !== null && (
                        <div className="dynamics-heat-c">
                          {change < 0 ? "▼" : "▲"} {Math.abs(change).toFixed(0)}%
                        </div>
                      )}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

type SlotsState = { status: "loading" } | { status: "error"; message: string } | { status: "ready"; slots: Set<string> };

/** The review-panel slots, fetched once per load of the view. */
function useSlots(): SlotsState {
  const [state, setState] = useState<SlotsState>({ status: "loading" });
  useEffect(() => {
    let live = true;
    fetchSlots()
      .then(({ slots }) => live && setState({ status: "ready", slots: new Set(slots) }))
      .catch((err: Error) => live && setState({ status: "error", message: err.message }));
    return () => {
      live = false;
    };
  }, []);
  return state;
}

export function ReviewDynamics({ from, to, project }: { from: Date; to: Date; project?: string }) {
  const slots = useSlots();
  const initial = useStatsView<ReviewDynamicsRows>("review-dynamics", { from, to, project, kind: "initial" });
  const rerun = useStatsView<ReviewDynamicsRows>("review-dynamics", { from, to, project, kind: "rerun" });

  return (
    <section aria-label="Dynamics" className="rv-kind lb">
      <h3>Dynamics</h3>
      {slots.status !== "ready" ? (
        <QueryState title="Review slots" state={slots} />
      ) : (
        [
          { title: "initial reviews only", state: initial },
          { title: "re-runs only", state: rerun },
        ].map(({ title, state }) =>
          state.status !== "ready" ? (
            <QueryState key={title} title={title} state={state} />
          ) : (
            <Heatmap key={title} title={title} cells={state.data.rows.heat.filter((c) => slots.slots.has(c.slot))} previous={state.data.rows.previousHeat} />
          ),
        )
      )}
    </section>
  );
}
