import { describe, expect, it } from "vitest";
import type { PlanTask } from "../api";
import { latestTasks } from "./latestTasks";

const task = (n: number, state: PlanTask["state"]): PlanTask => ({ n, title: `t${n}`, state });
const ns = (ts: PlanTask[]) => ts.map((t) => t.n);
const plan = (done: number, current: number[], pending: number) => [
  ...Array.from({ length: done }, (_, i) => task(i + 1, "done")),
  ...current.map((n) => task(n, "in progress")),
  ...Array.from({ length: pending }, (_, i) => task(done + current.length + i + 1, "pending")),
];
const inProgress = (t: PlanTask) => t.state === "in progress";

describe("latestTasks", () => {
  it("always shows the current tasks", () => expect(ns(latestTasks(plan(9, [10, 11, 12, 13, 14, 15, 16], 0), inProgress))).toEqual([10, 11, 12, 13, 14, 15, 16]));
  it("fills up to five with the finished tasks of highest number, in plan order", () => expect(ns(latestTasks(plan(9, [10], 5), inProgress))).toEqual([6, 7, 8, 9, 10]));
  it("hides pending tasks", () => expect(ns(latestTasks(plan(1, [2], 9), inProgress))).toEqual([1, 2]));
  it("shows every non-pending task when fewer than five", () => expect(ns(latestTasks(plan(3, [], 4), inProgress))).toEqual([1, 2, 3]));
  it("takes current from the predicate, not the task state", () => expect(ns(latestTasks(plan(8, [], 0), (t) => t.n === 2))).toEqual([2, 5, 6, 7, 8]));
});
