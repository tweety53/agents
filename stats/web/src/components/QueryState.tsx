// QueryState renders a stats view fetch that is not ready to draw, as its own
// titled panel: loading, a failed fetch, a period with nothing recorded, or a
// period whose runs were recorded but carried no measurements. The last two
// stay distinct, since a quiet period and a broken recording setup must never
// read the same. A view renders its own body once the data is ready, recorded
// and measured; QueryState then renders an empty panel.
import type { ProjectSpend } from "../api";
import type { StatsViewState } from "../hooks/useStatsView";

export interface QueryStateProps<Row, Project = ProjectSpend> {
  title: string;
  state: StatsViewState<Row, Project>;
}

export function QueryState<Row, Project = ProjectSpend>({ title, state }: QueryStateProps<Row, Project>) {
  return (
    <section className="panel" aria-label={title}>
      <h3 className="panel-title">{title}</h3>
      <div className="panel-body">
        {state.status === "loading" && <p role="status">Loading…</p>}
        {state.status === "error" && (
          <p role="alert" className="panel-error">
            Failed to load: {state.message}
          </p>
        )}
        {state.status === "ready" && !state.data.recorded && (
          <p className="not-recorded" data-testid="not-recorded">
            No data was recorded for this period.
          </p>
        )}
        {state.status === "ready" && state.data.recorded && state.data.unmeasured && (
          <p className="unmeasured" data-testid="unmeasured">
            Runs were recorded for this period, but none carried measurements. Check your recording
            setup -- this is not the same as a quiet period.
          </p>
        )}
      </div>
    </section>
  );
}
