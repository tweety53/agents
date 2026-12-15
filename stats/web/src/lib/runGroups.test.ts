import { describe, expect, it } from "vitest";
import { groupByStage, roleGroups } from "./runGroups";

const entry = (role: string, group: string) => ({ role, group, base: [], optin: [], does: "" });

describe("runGroups", () => {
  const groups = roleGroups([entry("main", "Main"), entry("planner", "Plan"), entry("loop-fix", "Fix"), entry("reviewer", "Review")]);
  it("orders groups by the table, skips main and groups pipeline-fix with the loop", () => {
    expect(groups.order).toEqual(["Plan", "Fix", "Review"]);
    expect(groups.groupOf.get("pipeline-fix")).toBe("Fix");
    expect(groups.groupOf.has("main")).toBe(false);
  });
  it("groups rows in table order, unknown roles under Other, dropping empty groups", () => {
    const rows = [{ role: "reviewer" }, { role: "mystery" }, { role: "planner" }, { role: "reviewer" }];
    expect(groupByStage(rows, groups).map((g) => [g.name, g.rows.length])).toEqual([["Plan", 1], ["Review", 2], ["Other", 1]]);
  });
});
