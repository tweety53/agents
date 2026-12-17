// describeDispatch turns each documented dispatch-key shape into plain words;
// a key matching none comes back unchanged so nothing reads as invented.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { describeDispatch } from "./describeDispatch";

describe("describeDispatch", () => {
  it.each([
    ["task-3-implementer", "Implementing task 3"],
    ["plan-4", "Planning the change"],
    ["task-1+2+3-implementer", "Implementing tasks 1, 2, 3"],
    ["task-3-implementer-fix-2", "Fixing review findings on task 3, round 2"],
    ["task-3+4-reviewer", "Reviewing tasks 3, 4"],
    ["task-3-reviewer-fix-1", "Reviewing task 3 after fix 1"],
    ["panel-1-primary+mutation", "Code review round 1: primary, mutation"],
    ["panel-2-test-sanity+performance", "Code review round 2: test sanity, performance"],
    ["panel-fix-1", "Fixing code review findings, round 1"],
    ["task-3", "Implementing task 3"],
    ["task-1+2", "Implementing tasks 1, 2"],
    ["recommit-3-1", "Re-committing task 3, attempt 1"],
    ["minor-fix-1", "Fixing minor review findings, round 1"],
    ["fix-2", "Fixing defect, round 2"],
    ["fix-18-admin", "Fixing defect, round 18 · admin"],
    ["designer-1", "Designing, round 1"],
    ["triage-1", "Triaging a failing check, round 1"],
    ["fix-review-2", "Reviewing fix round 2"],
    ["test-fix-2", "Fixing test failures, round 2"],
    ["full-suite-fix-2", "Fixing the full test suite, round 2"],
    ["self-review-kan-1048-rework-pass", "Self-review: review pass"],
    ["self-review-kan-1048-rework-plan", "Self-review: planning fixes"],
    ["self-review-kan-1048-rework-fix-g2", "Self-review: fixing the plan, group 2"],
    ["self-review-kan-1048-rework-fix-v1", "Self-review: verify fix round 1"],
    ["self-review-kan-1048-rework-fix", "Self-review: fixing the plan"],
    ["self-review-kan-1048-rework-review-1", "Self-review: review round 1"],
    ["self-review-kan-1048-rework-fix-2", "Self-review: fix round 2"],
    ["pipeline-fix-3-review-2", "Pipeline fix 3: reviewing, round 2"],
    ["visual-verify-gymie", "Checking the UI · gymie"],
    ["visual-verify-fix-1-full", "Checking the UI in full after fix 1"],
    ["verify-fix-2-gymie-frontend", "Running lint and tests after fix 2 · gymie-frontend"],
    ["verify", "Running lint and tests"],
    ["explore-1", "Exploring the code"],
    ["something-else", "something-else"],
  ])("%s", (key, want) => {
    expect(describeDispatch(key, "implementer")).toBe(want);
  });

  it("falls back to the role without a key", () => {
    expect(describeDispatch(undefined, "explorer")).toBe("explorer");
  });

  // An agent the hook begins under `agent-<tool_use_id>` names no work in its key: its role does.
  it("reads an agent-<tool_use_id> key by its role", () => {
    expect(describeDispatch("agent-toolu_01P2eN2pd5fcPuAz7bNrWFU5", "explorer")).toBe("Exploring the code");
    expect(describeDispatch("agent-toolu_01P2eN2pd5fcPuAz7bNrWFU5", "general")).toBe("general");
  });
});

// The Go category table (stats/internal/records/category.go) reads the same
// key grammar; both sides run over one shared fixture so neither drifts.
it("describeDispatch agrees with the shared key fixture", () => {
  const rows: { key: string; role: string; describe: string }[] = JSON.parse(
    readFileSync(`${process.cwd()}/../internal/records/testdata/dispatch-keys.json`, "utf8"),
  );
  expect(rows.length).toBeGreaterThan(0);
  for (const r of rows) expect(describeDispatch(r.key, r.role), r.key).toBe(r.describe);
});
