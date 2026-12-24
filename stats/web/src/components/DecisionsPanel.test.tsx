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
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Review: mutationopus · medium"]);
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
      "Review: primary, failure-modesnot run yet",
      "Visual check: requirednot run yet",
    ]);
  });
});

describe("DecisionsPanel with a plan-check decision", () => {
  it("shows a retired slot's replacement dispatch only when none ran under its own name", () => {
    const run = (slot: string, model: string) => ({ id: 1, label: "", kind: "panel", round: 0, slot, role: "x", model, effort: "low", startedAt: "2026-01-01T00:00:00Z" });
    const panel = ["primary", "security", "test-sanity", "mutation"].map((s) => ({ slots: [s], reason: "r" }));
    render(
      <DecisionsPanel decision={{ panel }} dispatches={[run("primary", "opus"), run("test-proof", "sonnet"), run("mutation", "haiku")]} />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Review: primaryopus · low",
      "Review: securityopus · low",
      "Review: test-sanitysonnet · low",
      "Review: mutationhaiku · low",
    ]);
  });

  it("shows the pair each point's own dispatch was given, or not run yet, with the reason as the tooltip", () => {
    const d = {
      panel: [{ slots: ["primary", "principles"], reason: "large change" }],
      visual: { verify: "required", reason: "UI changes" },
    };
    const run = (role: string, model: string, startedAt: string, extra: { kind: string; taskId?: string; slot?: string }) => ({ id: 1, label: "", role, model, effort: "low", startedAt, ...extra });
    render(
      <DecisionsPanel
        decision={d}
        dispatches={[
          run("implementer", "sonnet", "2026-01-01T00:00:00Z", { kind: "task", taskId: "2" }),
          run("x", "opus", "2026-01-01T01:00:00Z", { kind: "panel", slot: "primary+principles" }),
        ]}
      />,
    );
    const rows = screen.getAllByTestId("decision-row").map((r) => r.textContent);
    expect(rows).toEqual([
      "Task 2sonnet · low",
      "Review: primary, principlesopus · low",
      "Visual check: requirednot run yet",
    ]);
  });

  it("lists one row per task the run dispatched an implementer for, in task order, with its main and rerun pair", () => {
    const run = (taskId: string, effort: string, extra = {}) => ({ id: 1, label: "", kind: "task", taskId, role: "implementer", model: "opus", effort, startedAt: "2026-01-01T00:00:00Z", ...extra });
    render(
      <DecisionsPanel
        decision={{ implementer: { model: "sonnet", effort: "high", reason: "unused once tasks ran" } }}
        dispatches={[run("10", "low"), run("3", "low"), run("3", "high", { startedAt: "2026-01-02T00:00:00Z" }), run("1", "low", { round: 1 }), run("12", "low", { role: "reviewer" })]}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 3opus · low (main) / opus · high (rerun)", "Task 10opus · low"]);
  });

  it("lists every planned task in id order, the dispatched one with its pair, the rest not run yet, each with its title as the tooltip", () => {
    const run = { id: 1, label: "", kind: "task", taskId: "2", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z" };
    render(
      <DecisionsPanel
        decision={{ tasks: [{ id: "10" }, { id: "2" }, { id: "1" }] }}
        dispatches={[run]}
        titles={new Map([["1", "Seed once"], ["2", "Speed it up"], ["10", "Docs"]])}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual([
      "Task 1not run yet",
      "Task 2opus · low",
      "Task 10not run yet",
    ]);
  });

  it("groups a review by its repo part, counting a rerun part into its repo's group", () => {
    const run = (part: string, model: string, hour: number) => ({ id: 1, label: "", kind: "panel", slot: "primary", part, role: "x", model, effort: "low", startedAt: `2026-01-01T0${hour}:00:00Z` });
    render(<DecisionsPanel decision={{ panel: [{ slots: ["primary"], reason: "r" }] }} dispatches={[run("api", "opus", 0), run("web", "sonnet", 1), run("api-rerun", "haiku", 2)]} />);
    expect(screen.getByTestId("decision-row").textContent).toBe("Review: primaryopus · low (main) / sonnet · low (main) / haiku · low (rerun)");
  });

  it("matches the visual check to its visual-verify dispatch, and an old task row to its task by part", () => {
    const run = (kind: string, model: string, extra = {}) => ({ id: 1, label: "", kind, role: "implementer", model, effort: "low", startedAt: "2026-01-01T00:00:00Z", ...extra });
    render(<DecisionsPanel decision={{ visual: { verify: "required", reason: "r" } }} dispatches={[run("task", "opus", { part: "4" }), run("visual-verify", "sonnet")]} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 4opus · low", "Visual check: requiredsonnet · low"]);
  });

  it("keeps a prose row's reason in its title and out of the visible text", () => {
    render(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} titles={new Map([["1", "Seed once"]])} />);
    const row = screen.getByTestId("decision-row");
    expect(row.getAttribute("title")).toBe("Seed once");
    expect(screen.queryByText("Seed once")).toBeNull();
  });
});
