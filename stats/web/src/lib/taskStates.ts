import type { ChangeStep, PlanTask } from "../api";

export const TASK_MARK: Record<PlanTask["state"], string> = { done: "✔", "in progress": "◼", pending: "◻" };

export const STEP_MARK: Record<ChangeStep["status"], string> = {
  done: "✔",
  in_progress: "●",
  pending: "◻",
  skipped: "–",
  failed: "✕",
};

export const STEP_CLASS: Record<ChangeStep["status"], string> = {
  done: "done",
  in_progress: "current",
  pending: "pending",
  skipped: "skipped",
  failed: "failed",
};

export type PhaseStatus = "running" | "done" | "idle";

/** A panel's status from its stage runs: idle with none, running while one is open, done after. */
export function workStatus(runs: { endedAt?: string }[]): PhaseStatus {
  return runs.length === 0 ? "idle" : runs.some((r) => !r.endedAt) ? "running" : "done";
}

/** A request's mark and the class its line takes, by its state and outcome. */
export function requestLook(t: PlanTask): { cls: string; mark: string } {
  if (t.state === "in progress") return { cls: "current", mark: "●" };
  if (t.state === "pending") return { cls: "queued", mark: "○" };
  return t.outcome === "dropped" ? { cls: "dropped", mark: "–" } : { cls: t.outcome ?? "landed", mark: "✓" };
}

/** "done/total" of a plan's tasks. */
export const doneOf = (tasks: PlanTask[]) => `${tasks.filter((t) => t.state === "done").length}/${tasks.length}`;

/** A list key unique within `keys`: a repeat of an earlier key takes its position as a suffix. */
export function uniqueKeys(keys: string[]): string[] {
  const seen = new Set<string>();
  return keys.map((k, i) => {
    const key = seen.has(k) ? `${k}#${i}` : k;
    seen.add(key);
    return key;
  });
}
