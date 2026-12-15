import { describe, expect, it } from "vitest";
import { doneOf, requestLook, uniqueKeys, workStatus } from "./taskStates";

describe("taskStates", () => {
  it("workStatus is idle without runs, running while one is open, else done", () => {
    expect(workStatus([])).toBe("idle");
    expect(workStatus([{ endedAt: "x" }, {}])).toBe("running");
    expect(workStatus([{ endedAt: "x" }])).toBe("done");
  });
  it("requestLook marks by state and outcome", () => {
    const t = { n: 1, title: "t" };
    expect(requestLook({ ...t, state: "in progress" })).toEqual({ cls: "current", mark: "●" });
    expect(requestLook({ ...t, state: "pending" })).toEqual({ cls: "queued", mark: "○" });
    expect(requestLook({ ...t, state: "done", outcome: "dropped" })).toEqual({ cls: "dropped", mark: "–" });
    expect(requestLook({ ...t, state: "done" })).toEqual({ cls: "landed", mark: "✓" });
  });
  it("doneOf counts done tasks", () => expect(doneOf([{ n: 1, title: "a", state: "done" }, { n: 2, title: "b", state: "pending" }])).toBe("1/2"));
  it("uniqueKeys suffixes only repeats", () => {
    const keys = uniqueKeys(["1", "2", "1", "1"]);
    expect(new Set(keys).size).toBe(4);
    expect(keys.slice(0, 2)).toEqual(["1", "2"]);
  });
});
