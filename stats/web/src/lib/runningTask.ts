import type { StateBoardRow } from "../api";

/** What a running dispatch -- main's inline one first, then a subagent's -- works on: its plan task as "Task <n>: <title>"; else, only between stages (where no stage name says it), what the first dispatch does; null otherwise. */
export function runningTask(row: StateBoardRow): string | null {
  const ds = [...(row.subagents ?? [])].sort((a, b) => Number(!a.inline) - Number(!b.inline));
  for (const d of ds) {
    const n = dispatchTasks(d)[0];
    const t = n === undefined ? undefined : row.tasks?.find((t) => t.n === n);
    if (t) return `Task ${t.n}: ${t.title}`;
  }
  return ds[0] && row.currentStage === undefined ? ds[0].label : null;
}

/** Whether the open stage's agents have all finished, leaving main to wrap the stage up. */
export function agentsDone(row: StateBoardRow): boolean {
  return row.currentStage !== undefined && (row.openStageDispatches ?? 0) > 0 && (row.subagents ?? []).length === 0;
}

/** The plan task numbers a dispatch carries: its taskId's, and a task row's `part`, which holds the ids of one recorded without a taskId; each id of a `+`-joined group apart. */
export function dispatchTasks(d: { taskId?: string; kind: string; part?: string }): number[] {
  const ids = `${d.taskId ?? ""}+${d.kind === "task" ? (d.part ?? "") : ""}`.split("+").filter(Boolean).map(Number);
  return [...new Set(ids)];
}
