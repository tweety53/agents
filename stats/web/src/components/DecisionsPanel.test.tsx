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

  it("lists one row per task the run dispatched an implementer for, in task order, with its latest pair", () => {
    const run = (key: string, effort: string, startedAt = "2026-01-01T00:00:00Z", role = "implementer") => ({ id: 1, key, role, model: "opus", effort, startedAt });
    render(
      <DecisionsPanel
        decision={{ implementer: { model: "sonnet", effort: "high", reason: "unused once tasks ran" } }}
        dispatches={[run("task-10", "low"), run("task-3-implementer", "low"), run("task-3", "high", "2026-01-02T00:00:00Z"), run("task-1-implementer-fix-1", "low"), run("task-12", "low", undefined, "reviewer")]}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 3opus · high", "Task 10opus · low"]);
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

  it("shows a task's pair-judge reason without its source label and spend, none for an undispatched task", () => {
    const run = (key: string, pairPick: string) => ({ id: 1, key, role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z", pairPick });
    render(
      <DecisionsPanel
        decision={{ tasks: [{ id: "1" }, { id: "2" }, { id: "3" }] }}
        dispatches={[run("task-1-implementer", "judge: Task 1 is mechanical. Fits a cheap model. (judge 6.9s, $0.0328)"), run("task-2-implementer", "fallback: judge unavailable")]}
        titles={new Map([["1", "Wire"], ["2", "Docs"], ["3", "Later"]])}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Task 1opus · lowWireTask 1 is mechanical. Fits a cheap model.",
      "Task 2opus · lowDocsjudge unavailable",
      "Task 3not run yetLater",
    ]);
  });

  it("keeps a reason that starts with another word and a colon", () => {
    const run = { id: 1, key: "task-1-implementer", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z", pairPick: "judge: note: keep this (judge 1.0s, $0.01)" };
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} dispatches={[run]} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 1opus · lownote: keep this"]);
  });
});
