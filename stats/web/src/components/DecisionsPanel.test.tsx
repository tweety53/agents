// @vitest-environment jsdom
// The run's latest recorded decision, one line per role: the model and
// effort it was given, its reason on hover.
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DecisionsPanel } from "./DecisionsPanel";

const decision = {
  class: "big",
  execution: "sdd",
  implementer: { model: "opus", effort: "low", reason: "effort roll 20 < 90 → low" },
  fixer: { model: "opus", effort: "low", reason: "fixes named findings" },
  panel: {
    dispatches: [{ model: "opus", effort: "low", slots: ["primary", "principles"], reason: "pass-1 panel always opus" }],
    rerun_dispatch: { model: "sonnet", effort: "low", reason: "re-run reads a delta" },
  },
  extra_dispatch: { model: "sonnet", effort: "low", slots: ["test-sanity", "performance"], reason: "roll 17" },
  overrides: [{ from: "opus/flow-planner@medium", to: "opus/flow-planner@xhigh", pairs: ["planner"], instruction: "xhigh effort is advised for planning" }],
};

describe("DecisionsPanel", () => {
  it("lists each role's model and effort, its reason as the tooltip", () => {
    render(<DecisionsPanel decision={decision} />);
    const rows = screen.getAllByTestId("decision-row").map((r) => r.textContent);
    expect(rows).toEqual([
      "Planneropus · xhigh",
      "Implementeropus · low",
      "Fixeropus · low",
      "Review: primary, principlesopus · low",
      "Review re-runsonnet · low",
      "Review: test-sanity, performancesonnet · low",
    ]);
    expect(screen.getByText("Fixer").closest("[data-testid=decision-row]")!.getAttribute("title")).toBe("fixes named findings");
    expect(screen.getByRole("region", { name: "Decisions" })).toHaveTextContent("big · sdd");
  });

  it("shows the pair a plan-check decision names before its dispatch runs", () => {
    render(<DecisionsPanel decision={{ panel: [{ slots: ["mutation"], pair: "opus/flow-medium", reason: "r" }] }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Review: mutationopus · mediumr"]);
  });

  it("falls back to the implementer when the run dispatched no task implementer", () => {
    render(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" } }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });

  it("ignores an overrides object", () => {
    render(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" }, overrides: {} }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });
  it("ignores an override whose pairs is prose, not a list", () => {
    render(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" }, overrides: [{ pairs: "planner → opus/flow-planner@xhigh", instruction: "use xhigh planner" }] }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });

  it("lists a plan-check decision's review bundles and visual check with their reasons", () => {
    render(
      <DecisionsPanel
        decision={{
          panel: [{ slots: ["primary", "failure-modes"], reason: "new I/O" }],
          visual: { verify: "required", reason: "the SPA changes" },
          overrides: [],
        }}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Review: primary, failure-modesnot run yetnew I/O",
      "Visual check: requirednot run yetthe SPA changes",
    ]);
  });
});

describe("DecisionsPanel with a plan-check decision", () => {
  it("shows the pair each point's own dispatch was given, or not run yet, with the reason beneath", () => {
    const d = {
      panel: [{ slots: ["primary", "principles"], reason: "large change" }],
      visual: { verify: "required", reason: "UI changes" },
    };
    const run = (key: string, model: string, effort: string, startedAt: string) => ({ id: 1, key, role: "x", model, effort, startedAt });
    render(
      <DecisionsPanel
        decision={d}
        dispatches={[
          run("task-2-implementer", "sonnet", "low", "2026-01-01T00:00:00Z"),
          run("panel-1-primary+principles", "opus", "low", "2026-01-01T01:00:00Z"),
        ]}
      />,
    );
    const rows = screen.getAllByTestId("decision-row").map((r) => r.textContent);
    expect(rows).toEqual([
      "Task 2sonnet · low",
      "Review: primary, principlesopus · lowlarge change",
      "Visual check: requirednot run yetUI changes",
    ]);
  });

  it("a review slot the run regrouped shows the pair of every dispatch that covered it", () => {
    const run = (key: string, effort: string) => ({ id: 1, key, role: "x", model: "opus", effort, startedAt: "2026-01-01T00:00:00Z" });
    render(
      <DecisionsPanel
        decision={{ panel: [{ slots: ["test-sanity", "failure-modes"], reason: "r1" }, { slots: ["performance"], reason: "r2" }, { slots: ["mutation"], reason: "r3" }] }}
        dispatches={[run("panel-0-test-sanity+performance", "medium"), run("panel-0-failure-modes", "high"), run("panel-0-mutation", "high")]}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Review: test-sanity, failure-modesopus · medium / opus · highr1",
      "Review: performanceopus · mediumr2",
      "Review: mutationopus · highr3",
    ]);
  });

  it("the visual check shows the pair of a visual verifier dispatched per repository", () => {
    const run = (key: string, startedAt: string) => ({ id: 1, key, role: "visual-verifier", model: "sonnet", effort: "low", startedAt });
    render(<DecisionsPanel decision={{ visual: { verify: "required", reason: "UI" } }} dispatches={[run("visual-verify-gymie", "2026-01-01T00:00:00Z")]} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Visual check: requiredsonnet · lowUI"]);
  });

  it("lists one row per task the run dispatched an implementer for, in task order, with its main and rerun pair", () => {
    const run = (key: string, effort: string, startedAt = "2026-01-01T00:00:00Z", role = "implementer") => ({ id: 1, key, role, model: "opus", effort, startedAt });
    render(
      <DecisionsPanel
        decision={{ implementer: { model: "sonnet", effort: "high", reason: "unused once tasks ran" } }}
        dispatches={[run("task-10", "low"), run("task-3-implementer", "low"), run("task-3", "high", "2026-01-02T00:00:00Z"), run("task-1-implementer-fix-1", "low"), run("task-12", "low", undefined, "reviewer")]}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 3opus · low (main) / opus · high (rerun)", "Task 10opus · low"]);
  });

  it("lists every planned task in id order, the dispatched one with its pair, the rest not run yet, each with its title", () => {
    const run = { id: 1, key: "task-2-implementer", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z" };
    render(
      <DecisionsPanel
        decision={{ tasks: [{ id: "10" }, { id: "2" }, { id: "1" }] }}
        dispatches={[run]}
        titles={new Map([["1", "Seed once"], ["2", "Speed it up"], ["10", "Docs"]])}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Task 1not run yetSeed once",
      "Task 2opus · lowSpeed it up",
      "Task 10not run yetDocs",
    ]);
  });

  it("keeps a dispatched task the decision does not list", () => {
    const run = { id: 1, key: "task-5", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z" };
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} dispatches={[run]} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 1not run yet", "Task 5opus · low"]);
  });

  it("shows a dispatched task's pair and title, not the pair-judge pick", () => {
    const run = { id: 1, key: "task-1-implementer", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z", pairPick: "judge: Task 1 is mechanical. (judge 6.9s, $0.0328)" };
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} dispatches={[run]} titles={new Map([["1", "Wire"]])} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 1opus · lowWire"]);
  });

  const at = (key: string, model: string, startedAt: string, role = "implementer") => ({ id: 1, key, role, model, effort: "low", startedAt });
  const texts = () => screen.getAllByTestId("decision-row").map((r) => r.textContent);

  it("a task dispatched twice shows the first pair as main and the later one as rerun", () => {
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} dispatches={[at("task-1-implementer", "sonnet", "2026-01-02T00:00:00Z"), at("task-1-implementer", "opus", "2026-01-01T00:00:00Z")]} />);
    expect(texts()).toEqual(["Task 1opus · low (main) / sonnet · low (rerun)"]);
  });

  it("a review's re-run and later-round panels are the rerun, not the main", () => {
    render(
      <DecisionsPanel
        decision={{ panel: [{ slots: ["primary"], reason: "r" }] }}
        dispatches={[at("panel-2-primary", "sonnet", "2026-01-03T00:00:00Z", "panel-reviewer"), at("panel-1-primary-rerun", "sonnet", "2026-01-02T00:00:00Z", "panel-rerun"), at("panel-1-primary", "opus", "2026-01-01T00:00:00Z", "panel-reviewer")]}
      />,
    );
    expect(texts()).toEqual(["Review: primaryopus · low (main) / sonnet · low (rerun)r"]);
  });

  it("a repo-suffixed re-run key still joins its group", () => {
    render(
      <DecisionsPanel
        decision={{ panel: [{ slots: ["primary"], reason: "r" }] }}
        dispatches={[at("panel-1-primary-gymie", "opus", "2026-01-01T00:00:00Z", "panel-reviewer"), at("panel-1-primary-gymie-rerun", "sonnet", "2026-01-02T00:00:00Z", "panel-rerun")]}
      />,
    );
    expect(texts()).toEqual(["Review: primaryopus · low (main) / sonnet · low (rerun)r"]);
  });

  it("the visual check dispatched twice shows the first as main", () => {
    render(<DecisionsPanel decision={{ visual: { verify: "required", reason: "UI" } }} dispatches={[at("visual-verify", "sonnet", "2026-01-02T00:00:00Z", "visual-verifier"), at("visual-verify", "opus", "2026-01-01T00:00:00Z", "visual-verifier")]} />);
    expect(texts()).toEqual(["Visual check: requiredopus · low (main) / sonnet · low (rerun)UI"]);
  });

  it("a point dispatched once shows the bare pair", () => {
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} dispatches={[at("task-1-implementer", "opus", "2026-01-01T00:00:00Z")]} />);
    expect(texts()).toEqual(["Task 1opus · low"]);
  });
});
