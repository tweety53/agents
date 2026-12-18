// useRunDetail polls GET /api/v1/runs/{project}/{change}: the one read that
// carries everything the run detail dashboard (views/RunDetail.tsx) shows --
// every stage run of the change unpaged, the header totals summed server-side
// over cost-per-change, the state-board row, records, the self-review sub-run
// and the cost attribution.
import { useEffect, useRef, useState } from "react";
import { getRun, type RunDetailResponse, type StageRunDTO, type StateBoardRow } from "../api";

export type { RunSummary } from "../api";

export type RunDetailState =
  | { status: "loading" }
  | { status: "error"; message: string }
  | {
      status: "ready";
      run: RunDetailResponse;
      stageRuns: StageRunDTO[];
      summary: RunDetailResponse["summary"];
      /** The change's live state board row, or undefined when the board does not carry it. */
      board: StateBoardRow | undefined;
    };

export const REFRESH_MS = 5000;
/** A finished change moves rarely (a resume), so it is polled slowly. */
export const FINISHED_REFRESH_MS = 30_000;
/** A refresh unanswered this long is aborted so the next tick retries. */
export const REQUEST_TIMEOUT_MS = 15_000;

export function useRunDetail(project: string, change: string): RunDetailState {
  const [state, setState] = useState<RunDetailState>({ status: "loading" });
  const [tick, setTick] = useState(0);
  // A poll in flight holds the next tick back, so slow responses never overlap.
  const inFlight = useRef(false);

  // Live like the state board: refetch every REFRESH_MS while the tab is
  // shown, at once when it is shown again; every FINISHED_REFRESH_MS once the
  // change is finished and no section came back degraded (a failed secondary
  // read the server left empty), so a resumed change is still noticed.
  const finished = state.status === "ready" && state.board?.state === "FINISHED" && state.run.degraded.length === 0;
  useEffect(() => {
    const refresh = () => document.hidden || inFlight.current || setTick((t) => t + 1);
    const id = setInterval(refresh, finished ? FINISHED_REFRESH_MS : REFRESH_MS);
    document.addEventListener("visibilitychange", refresh);
    return () => {
      clearInterval(id);
      document.removeEventListener("visibilitychange", refresh);
    };
  }, [finished]);

  // A new change starts from loading; a refresh keeps the shown data.
  useEffect(() => setState({ status: "loading" }), [project, change]);

  useEffect(() => {
    const ctl = new AbortController();
    inFlight.current = true;
    // A stalled request must not hold the next tick back forever.
    const timeout = setTimeout(() => {
      inFlight.current = false;
      ctl.abort();
    }, REQUEST_TIMEOUT_MS);
    getRun(project, change, { signal: ctl.signal })
      .then((run) => {
        if (ctl.signal.aborted) return;
        setState({ status: "ready", run, stageRuns: run.stageRuns, summary: run.summary, board: run.stateBoard ?? undefined });
      })
      .catch((err: unknown) => {
        // A failed refresh keeps the shown data; the next tick retries.
        if (!ctl.signal.aborted) setState((prev) => (prev.status === "ready" ? prev : { status: "error", message: err instanceof Error ? err.message : String(err) }));
      })
      .finally(() => {
        clearTimeout(timeout);
        if (!ctl.signal.aborted) inFlight.current = false;
      });
    // Unmount or a new change aborts the poll in flight.
    return () => {
      clearTimeout(timeout);
      ctl.abort();
      inFlight.current = false;
    };
  }, [project, change, tick]);

  return state;
}
