import { describe, expect, it } from "vitest";
import { selfReviewNow, srStep } from "./selfReviewNow";

const T0 = Date.parse("2026-01-01T00:00:00Z");
const at = (min: number) => new Date(T0 + min * 60000).toISOString();

describe("srStep", () => {
  it.each([
    ["self-review-pass", "analyze"],
    ["planner", "plan"],
    ["implementer", "fix"],
    ["fixer", "fix"],
  ])("%s", (role, want) => expect(srStep({ kind: "self-review", role })).toBe(want));
  it("ignores every other kind", () => expect(srStep({ kind: "task", role: "implementer" })).toBeNull());
});

describe("selfReviewNow", () => {
  const d = (role: string, start: number, end?: number, extra = {}) => ({ kind: "self-review", label: "", role, model: "opus", startedAt: at(start), endedAt: end === undefined ? undefined : at(end), ...extra });
  it("names a running fixer with its time and model", () =>
    expect(selfReviewNow([d("planner", 0, 10), d("fixer", 11, undefined, { modelVersion: "claude-opus-5-5" })], true, T0 + 20 * 60000)).toEqual({
      text: "Fixing · for 9m · opus 5.5",
      current: "fix",
      done: false,
    }));
  it("reads main between steps after the latest dispatch ended", () =>
    expect(selfReviewNow([d("self-review-pass", 0, 5)], true, T0 + 8 * 60000)).toEqual({
      text: "Main session is between steps (last: Analyzing the change, 3m ago)",
      current: "analyze",
      done: false,
    }));
  it("reads Done once the stage closed", () => expect(selfReviewNow([d("self-review-pass", 0, 1)], false, T0).done).toBe(true));
});
