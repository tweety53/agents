import type { StateBoardRow } from "../api";

/** The run view's phases in pipeline order -- each named by its first stage's place in internal/stages/names.go's Table. */
export const PHASES = ["Planning", "Implementation", "Review", "Verification", "Landing", "Self-review", "Cleanup"] as const;
export type Phase = (typeof PHASES)[number];

/** Every stage key the store can record (internal/stages/names.go's Table), each in exactly one phase. */
export const STAGE_PHASE: Record<string, Phase> = {
  "flow.plan": "Planning",
  "flow.implement": "Implementation",
  "flow.review": "Review",
  "flow.verify": "Verification",
  "flow.land": "Landing",
  "flow.self-review": "Self-review",
  "flow.cleanup": "Cleanup",
};

/** The phase a stage belongs to. */
export const stagePhase = (stage: string): Phase | undefined => STAGE_PHASE[stage];


/** A change's phase in plain words, derived from its stored state and the stages it ran: STARTED splits into Planning and Implementing; IN_PROGRESS is Integrating while a stage is open (it runs straight on into self-review and landing), Ready for review once none is. */
export function phase(row: Pick<StateBoardRow, "state" | "currentStage" | "lastStage" | "doneTasks">): string {
  switch (row.state) {
    case "IN_PROGRESS":
      return row.currentStage === undefined ? "Ready for review" : "Integrating";
    case "FINISHED":
      return "Finished";
    case "STARTED": {
      const stage = row.currentStage ?? row.lastStage;
      return stage === undefined || (stagePhase(stage) === "Planning" && row.doneTasks === undefined) ? "Planning" : "Implementing";
    }
    default:
      return row.state;
  }
}
