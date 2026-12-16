import { describe, expect, it } from "vitest";
import type { StateBoardRow } from "../api";
import { NO_FILTERS, PERIOD_COST, type Filters, filterRows, isDirty, isPipelineFix, projectsOf, rowKey, taskCount } from "./StateBoard";

const NOW = Date.parse("2026-01-10T00:00:00Z");
const row = (name: string, projectKey: string, state: string, updatedAt: string) => ({ name, projectKey, state, updatedAt }) as StateBoardRow;
const rows = [
  row("alpha", "p1", "STARTED", "2026-01-09T12:00:00Z"),
  row("beta", "p2", "FINISHED", "2026-01-09T00:00:00Z"),
  row("old", "p1", "FINISHED", "2025-12-01T00:00:00Z"),
];

describe("stateBoardFilter", () => {
  it("applies period, then project and search, then state", () => {
    const f = filterRows(rows, NO_FILTERS, NOW);
    expect(f.inPeriod.map((r) => r.name)).toEqual(["alpha", "beta"]);
    expect(filterRows(rows, { ...NO_FILTERS, project: "p2" }, NOW).base.map((r) => r.name)).toEqual(["beta"]);
    expect(filterRows(rows, { ...NO_FILTERS, query: " ALP " }, NOW).base.map((r) => r.name)).toEqual(["alpha"]);
    expect(filterRows(rows, { ...NO_FILTERS, states: new Set(["FINISHED"]) }, NOW).shown.map((r) => r.name)).toEqual(["beta"]);
    expect(filterRows(rows, { ...NO_FILTERS, period: "All" }, NOW).inPeriod).toHaveLength(3);
  });
  it("lists each project once: those in the period plus the chosen one", () => {
    expect(projectsOf([rows[0]], "p9")).toEqual(["p1", "p9"]);
    expect(projectsOf([rows[0], rows[2], rows[1]], "p1")).toEqual(["p1", "p2"]);
  });
  it("detects a non-default filter in each field", () => {
    expect(isDirty(NO_FILTERS)).toBe(false);
    for (const f of [{ period: "24h" }, { query: "x" }, { project: "p1" }, { states: new Set(["STARTED"]) }] as Partial<Filters>[]) expect(isDirty({ ...NO_FILTERS, ...f })).toBe(true);
  });
  it("sums each period's own cost column", () => {
    const r = { cost24h: 1, cost7d: 2, cost30d: 3, costUsd: 4 } as StateBoardRow;
    expect(Object.fromEntries(Object.entries(PERIOD_COST).map(([p, cost]) => [p, cost(r)]))).toEqual({ "24h": 1, "7d": 2, "30d": 3, All: 4 });
  });
  it("hides pipeline-fix and self-review sub-runs", () => {
    expect(isPipelineFix({ name: "pipeline-fix-x" })).toBe(true);
    expect(isPipelineFix({ name: "self-review-x" })).toBe(true);
    expect(isPipelineFix({ name: "x" })).toBe(false);
  });
  it("keys rows so no split of the same characters collides", () => {
    expect(rowKey({ projectKey: "a/b", name: "c" })).not.toBe(rowKey({ projectKey: "a", name: "b/c" }));
    expect(rowKey({ projectKey: "ab", name: "c" })).not.toBe(rowKey({ projectKey: "a", name: "bc" }));
  });
});

describe("taskCount", () => {
  it("derives both counts from the plan when present, over the stored done count", () =>
    expect(
      taskCount({
        doneTasks: 6,
        tasks: [
          { n: 1, title: "a", state: "done" },
          { n: 2, title: "b", state: "in progress" },
          { n: 3, title: "c", state: "pending" },
        ],
      }),
    ).toEqual({ done: 1, total: 3 }));
  it("leaves the total absent without a plan", () => expect(taskCount({})).toEqual({ done: 0, total: undefined }));
});
