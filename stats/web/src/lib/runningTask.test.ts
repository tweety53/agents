// runningTask names a running plan task always, and a non-task dispatch only
// between stages, where no stage name already says what is happening.
import { describe, expect, it } from "vitest";
import type { StateBoardRow } from "../api";
import { agentsDone, dispatchTasks, runningTask } from "./runningTask";

const base = { projectKey: "p", name: "c", state: "IN_PROGRESS", updatedAt: "", updatedBy: "", nextCommand: "", runCount: 0, costUsd: 0, cost24h: 0, cost7d: 0, cost30d: 0 } as StateBoardRow;
const reviewer = { role: "reviewer", kind: "panel", label: "Code review round 2: primary", model: "opus", startedAt: "" };

describe("runningTask", () => {
  it("names a running plan task", () =>
    expect(
      runningTask({ ...base, currentStage: "flow.implement", tasks: [{ n: 6, title: "Fix", state: "in progress" }], subagents: [{ ...reviewer, taskId: "6" }] }),
    ).toBe("Task 6: Fix"));
  it("names a running plan task from a task row's part without a taskId", () =>
    expect(
      runningTask({ ...base, currentStage: "flow.implement", tasks: [{ n: 6, title: "Fix", state: "pending" }], subagents: [{ ...reviewer, kind: "task", part: "6" }] }),
    ).toBe("Task 6: Fix"));
  it("leaves a non-task dispatch to the open stage's name", () =>
    expect(runningTask({ ...base, currentStage: "flow.review", subagents: [reviewer] })).toBeNull());
  it("describes a non-task dispatch between stages", () =>
    expect(runningTask({ ...base, subagents: [reviewer] })).toBe("Code review round 2: primary"));
});

describe("agentsDone", () => {
  it("is true once every dispatch the open stage began has ended", () =>
    expect(agentsDone({ ...base, currentStage: "flow.review", openStageDispatches: 3 })).toBe(true));
  it("is false while one still runs", () =>
    expect(agentsDone({ ...base, currentStage: "flow.review", openStageDispatches: 3, subagents: [reviewer] })).toBe(false));
  it("is false for a stage that dispatched nothing", () => expect(agentsDone({ ...base, currentStage: "flow.verify" })).toBe(false));
});

describe("dispatchTasks", () => {
  it("splits a task group's id", () => expect(dispatchTasks({ kind: "task", taskId: "1+2+3+4" })).toEqual([1, 2, 3, 4]));
  it("reads a task row's ids off its part without a taskId", () => expect(dispatchTasks({ kind: "task", part: "5+6" })).toEqual([5, 6]));
  it("takes no task from another kind's part", () => expect(dispatchTasks({ kind: "panel-fix", part: "1" })).toEqual([]));
});
