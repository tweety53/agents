import { describe, expect, it } from "vitest";
import type { PlanTask, StageRunDTO } from "../api";
import { mainNow, mainProgress, mainSummary } from "./mainNow";

const T0 = Date.parse("2026-01-01T00:00:00Z");
const at = (min: number) => new Date(T0 + min * 60000).toISOString();
const run = (stage: string, start: number, end?: number): StageRunDTO => ({
  stageRunId: start,
  harness: "claude-code",
  command: "/flow",
  stage,
  attempt: 1,
  startedAt: at(start),
  endedAt: end === undefined ? undefined : at(end),
});
const d = (kind: string, label: string, start: number, end?: number, extra = {}) => ({ kind, label, role: "implementer", model: "opus", startedAt: at(start), endedAt: end === undefined ? undefined : at(end), ...extra });
const review = (round: number) => d("panel", "review", 1, undefined, { round });
const fix = (part: string) => d("panel-fix", "fix", 1, undefined, { round: 2, part });
const tasks: PlanTask[] = [
  { n: 1, title: "Schema", state: "done" },
  { n: 3, title: "Run view", state: "in progress" },
];

describe("mainNow", () => {
  it("names a running implementer by its task title, time and model", () =>
    expect(mainNow([run("flow.implement", 0)], [d("task", "Implementing task 3", 5, undefined, { taskId: "3", modelVersion: "claude-opus-5-5" })], tasks, false, T0 + 17 * 60000)).toBe(
      'Implementing task 3 "Run view" · 12m · opus 5.5',
    ));
  it("names a running review round", () =>
    expect(mainNow([run("flow.review", 0)], [d("panel", "Code review round 2: primary", 1, undefined, { role: "reviewer" })], tasks, false, T0 + 3 * 60000)).toBe(
      "Code review round 2: primary · 2m · opus",
    ));
  it("names the open stage when no dispatch runs", () => expect(mainNow([run("flow.verify", 0)], [], tasks, false, T0 + 4 * 60000)).toBe("Verifying · 4m"));
  it("reads Done once the change finished", () => expect(mainNow([run("flow.cleanup", 0, 1)], [], tasks, true, T0 + 60000)).toBe("Done"));
  it("reads Done once the change finished even when a stage run or dispatch is unclosed", () =>
    expect(mainNow([run("flow.implement", 0)], [d("task", "Implementing task 3", 5, undefined, { taskId: "3" })], tasks, true, T0 + 17 * 60000)).toBe("Done"));
  it("reads main between steps after the last thing to end", () =>
    expect(mainNow([run("flow.cleanup", 0, 2)], [d("task", "Implementing task 1", 0, 1, { taskId: "1" })], tasks, false, T0 + 6 * 60000)).toBe(
      "Main session is between steps (last: Cleaning up, 4m ago)",
    ));
});

describe("mainProgress", () => {
  it("marks ran phases done, the open one current, the rest pending; Self-review between landing and cleanup", () => {
    const p = mainProgress([run("flow.plan", 0, 1), run("flow.implement", 2, 3), run("flow.review", 4)]);
    expect(p.map((x) => `${x.phase}:${x.state}`)).toEqual([
      "Planning:done",
      "Implementation:done",
      "Review:current",
      "Verification:todo",
      "Landing:todo",
      "Self-review:todo",
      "Cleanup:todo",
    ]);
  });

  it("marks ran phases done rather than current once the change finished", () => {
    const p = mainProgress([run("flow.plan", 0, 1), run("flow.implement", 2)], true);
    expect(p.map((x) => `${x.phase}:${x.state}`)).toEqual([
      "Planning:done",
      "Implementation:done",
      "Review:todo",
      "Verification:todo",
      "Landing:todo",
      "Self-review:todo",
      "Cleanup:todo",
    ]);
  });
});

describe("mainSummary", () => {
  it("counts plan ticks, review rounds and fix rounds, leaving out what is zero", () => {
    expect(mainSummary(tasks, [review(0), review(0), review(1), fix("1")])).toBe("tasks 1/2 · review rounds 2 · fix rounds 1");
    expect(mainSummary(undefined, [])).toBe("");
  });
  it("counts two chunks of one panel-fix round as one fix round", () => {
    expect(mainSummary(undefined, [fix("1"), fix("2")])).toBe("fix rounds 1");
  });
});
