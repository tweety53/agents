import type { PlanTask } from "../api";

/** Rows a collapsed plan shows. */
export const LATEST_ROWS = 5;

/**
 * The rows a collapsed plan shows, in plan order: every current task, then the finished ones with the highest numbers
 * until `LATEST_ROWS`. Pending tasks are left out.
 */
export function latestTasks(tasks: PlanTask[], isCurrent: (t: PlanTask) => boolean): PlanTask[] {
  const current = tasks.filter(isCurrent);
  const room = Math.max(0, LATEST_ROWS - current.length);
  const finished = tasks
    .filter((t) => !isCurrent(t) && t.state === "done")
    .sort((a, b) => b.n - a.n)
    .slice(0, room);
  const shown = new Set([...current, ...finished]);
  return tasks.filter((t) => shown.has(t));
}
