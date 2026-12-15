import { describe, expect, it } from "vitest";
import { barWidth, requestCosts, topCosts } from "./histogram";

describe("histogram", () => {
  it("topCosts drops free and unpriced entries, sorts, and folds the rest", () => {
    const by = new Map([["a", 1], ["b", 5], ["c", 3], ["d", 0], ["e", 9]]);
    const r = topCosts(by, new Set(["e"]), 2);
    expect(r.shown).toEqual([["b", 5], ["c", 3]]);
    expect(r.rest).toEqual([["a", 1]]);
    expect(r.max).toBe(5);
  });
  it("requestCosts sums per request, costliest first", () => {
    const r = requestCosts([{ request: 1, cost: 1 }, { request: 2, cost: 4 }, { request: 1, cost: 2 }, { cost: 9 }, { request: 3, cost: null }]);
    expect(r).toEqual({ bars: [[2, 4], [1, 3]], max: 4 });
  });
  it("barWidth is zero against an empty max", () => {
    expect(barWidth(1, 0)).toBe(0);
    expect(barWidth(1, 4)).toBe(25);
  });
});
