// What a running self-review is doing right now, derived from its dispatches.
// Landing and filing run in the main session with no
// dispatch of their own, so they are never "now" -- only done once the stage
// closes.
import { formatModel, formatSpan } from "../format";

export const SR_STEPS = ["analyze", "plan", "fix", "re-review", "verify", "land", "file"] as const;
export type SrStep = (typeof SR_STEPS)[number];

export interface SrDispatch {
  label: string;
  kind: string;
  round?: number;
  role: string;
  taskId?: string;
  model: string;
  modelVersion?: string;
  startedAt: string;
  endedAt?: string;
}

/** The procedure step a self-review dispatch works on, by its role: old runs also dispatched planners and fixers; null for any other kind. */
export function srStep(d: { kind: string; role: string }): SrStep | null {
  if (d.kind !== "self-review") return null;
  if (d.role === "planner") return "plan";
  return d.role === "implementer" || d.role === "fixer" ? "fix" : "analyze";
}

export interface SrNow {
  /** The "Now:" line. */
  text: string;
  /** The step the progress line highlights; null before any dispatch and once done. */
  current: SrStep | null;
  done: boolean;
}

/** The self-review's current step: its running dispatch, else its latest one with main between steps; "Done" once the stage closed. */
export function selfReviewNow(dispatches: SrDispatch[], stageOpen: boolean, now: number): SrNow {
  if (!stageOpen) return { text: "Done", current: null, done: true };
  const mine = dispatches.filter((d) => srStep(d)).sort((a, b) => Date.parse(a.startedAt) - Date.parse(b.startedAt));
  const running = mine.filter((d) => !d.endedAt).pop();
  const d = running ?? mine[mine.length - 1];
  if (!d) return { text: "Main session is between steps (nothing dispatched yet)", current: null, done: false };
  const step = srStep(d)!;
  const label = step === "analyze" ? "Analyzing the change" : step === "plan" ? "Planning fixes" : "Fixing";
  if (running) {
    return { text: `${label} · for ${formatSpan(now - Date.parse(d.startedAt))} · ${formatModel(d.modelVersion ?? d.model)}`, current: step, done: false };
  }
  return { text: `Main session is between steps (last: ${label}, ${formatSpan(now - Date.parse(d.endedAt!))} ago)`, current: step, done: false };
}
