// useStatsView is the one fetch path every stats view uses: it calls
// fetchStatsView with exactly the period and project the caller passed, never
// a locally computed or cached period, so the server applies the restriction.
import { useEffect, useState } from "react";
import { fetchStatsView, type ProjectSpend, type StatsResponse, type StatsViewParams, type StatsViewSlug } from "../api";

export type StatsViewState<Row, Project = ProjectSpend> =
  | { status: "loading" }
  | { status: "error"; message: string }
  | { status: "ready"; data: StatsResponse<Row, Project> };

/** `enabled` false holds the fetch -- the state stays loading -- until a caller needs the view. */
export function useStatsView<Row, Project = ProjectSpend>(
  view: StatsViewSlug,
  params: StatsViewParams,
  enabled = true,
): StatsViewState<Row, Project> {
  const [state, setState] = useState<StatsViewState<Row, Project>>({ status: "loading" });

  const fromMs = params.from.getTime();
  const toMs = params.to.getTime();

  useEffect(() => {
    if (!enabled) return;
    let cancelled = false;
    setState({ status: "loading" });
    fetchStatsView<Row, Project>(view, params)
      .then((data) => {
        if (!cancelled) setState({ status: "ready", data });
      })
      .catch((err: unknown) => {
        if (!cancelled) setState({ status: "error", message: err instanceof Error ? err.message : String(err) });
      });
    return () => {
      cancelled = true;
    };
    // params.from/params.to are new Date identities every render, so the effect
    // keys off their millisecond values; the other params are primitives.
    // Every param the request reads must be listed, or a change to it would not re-request the view.
  }, [view, fromMs, toMs, params.project, params.breakdown, params.change, params.model, params.kind, enabled]);

  return state;
}
