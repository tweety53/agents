// @vitest-environment jsdom
// The run's latest recorded decision, one line per role: the model and
// effort it was given, its reason on hover.
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DecisionsPanel } from "./DecisionsPanel";

/** Renders the panel and expands it: rows are hidden until the header toggle is clicked. */
function renderOpen(ui: React.ReactElement) {
  render(ui);
  fireEvent.click(screen.getByRole("button", { name: /show/i }));
}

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
  it("is collapsed by default and its toggle expands the rows", () => {
    render(<DecisionsPanel decision={decision} />);
    const toggle = screen.getByRole("button", { name: /show/i });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryAllByTestId("decision-row")).toHaveLength(0);
    fireEvent.click(toggle);
    expect(screen.getByRole("button", { name: /hide/i }).getAttribute("aria-expanded")).toBe("true");
    expect(screen.getAllByTestId("decision-row").length).toBeGreaterThan(0);
  });

  it("lists each role's model and effort, its reason as the tooltip", () => {
    renderOpen(<DecisionsPanel decision={decision} />);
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
    renderOpen(<DecisionsPanel decision={{ panel: [{ slots: ["mutation"], pair: "opus/flow-medium", reason: "r" }] }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Review: mutationopus · medium"]);
  });

  it("falls back to the implementer when the run dispatched no task implementer", () => {
    renderOpen(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" } }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });

  it("ignores an overrides object", () => {
    renderOpen(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" }, overrides: {} }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });
  it("ignores an override whose pairs is prose, not a list", () => {
    renderOpen(<DecisionsPanel decision={{ implementer: { model: "opus", effort: "high", reason: "seam" }, overrides: [{ pairs: "planner → opus/flow-planner@xhigh", instruction: "use xhigh planner" }] }} />);
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Implementeropus · high"]);
  });

  it("lists a plan-check decision's review bundles and visual check with their reasons", () => {
    renderOpen(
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
    const run = (key: string, model: string) => ({ id: 1, key, role: "x", model, effort: "low", startedAt: "2026-01-01T00:00:00Z" });
    const panel = ["primary", "security", "test-sanity", "mutation"].map((s) => ({ slots: [s], reason: "r" }));
    renderOpen(
      <DecisionsPanel decision={{ panel }} dispatches={[run("panel-0-primary", "opus"), run("panel-0-test-proof", "sonnet"), run("panel-0-mutation", "haiku")]} />,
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
    const run = (key: string, model: string, effort: string, startedAt: string) => ({ id: 1, key, role: "x", model, effort, startedAt });
    renderOpen(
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
      "Review: primary, principlesopus · low",
      "Visual check: requirednot run yet",
    ]);
  });

  it("lists one row per task the run dispatched an implementer for, in task order, with its main and rerun pair", () => {
    const run = (key: string, effort: string, startedAt = "2026-01-01T00:00:00Z", role = "implementer") => ({ id: 1, key, role, model: "opus", effort, startedAt });
    renderOpen(
      <DecisionsPanel
        decision={{ implementer: { model: "sonnet", effort: "high", reason: "unused once tasks ran" } }}
        dispatches={[run("task-10", "low"), run("task-3-implementer", "low"), run("task-3", "high", "2026-01-02T00:00:00Z"), run("task-1-implementer-fix-1", "low"), run("task-12", "low", undefined, "reviewer")]}
      />,
    );
    expect(screen.getAllByTestId("decision-row").map((r) => r.textContent)).toEqual(["Task 3opus · low (main) / opus · high (rerun)", "Task 10opus · low"]);
  });

  it("lists every planned task in id order, the dispatched one with its pair, the rest not run yet, each with its title as the tooltip", () => {
    const run = { id: 1, key: "task-2-implementer", role: "implementer", model: "opus", effort: "low", startedAt: "2026-01-01T00:00:00Z" };
    renderOpen(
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

  it("keeps a prose row's reason in its title and out of the visible text", () => {
    renderOpen(<DecisionsPanel decision={{ tasks: [{ id: "1" }] }} titles={new Map([["1", "Seed once"]])} />);
    const row = screen.getByTestId("decision-row");
    expect(row.getAttribute("title")).toBe("Seed once");
    expect(screen.queryByText("Seed once")).toBeNull();
  });
});
