// Plain-words names for the pipeline's stage ids, for the board's cards and
// stage column;
// an id not listed falls back to itself.
const LABELS: Record<string, string> = {
  "flow.plan": "Planning the change",
  "flow.implement": "Implementing",
  "flow.review": "Reviewing",
  "flow.verify": "Verifying",
  "flow.land": "Landing the change",
  "flow.self-review": "Self-review",
  "flow.cleanup": "Cleaning up",
};

export function stageLabel(stage: string): string {
  return LABELS[stage] ?? stage;
}
