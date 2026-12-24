// QueryState renders a stats view fetch not ready to draw, as its own titled
// panel: loading, failed, nothing recorded, or runs recorded with no
// measurements. The last two stay distinct: a quiet period and a broken
// recording setup must never read the same. A ready view renders its own body.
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
