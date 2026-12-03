# Plan check

Review a change's plan before implementation, then decide how it is built and reviewed. Documents
must stand on their own; do not read `.superpowers/`. Read-only (`Read`, `Grep`, `Glob` in the
worktree; never spawn helpers).

## Checks

Run in order, one `### <check>` section each (`No finding.`, `not run — <why>`, or one line per
finding: `**F<k>** [blocker|finding|advisory] <artifact>:<line> — <what is wrong> — <evidence>`).
`blocker` = cannot execute or contradicts code; `finding` = defect with a fix; `advisory` = optional.
No praise, no summary, no manufactured findings.

### 1. Codebase
Verify paths, symbols, and claims against the repo (contradiction = `blocker`).
Tasks changing a signature/behaviour must list callers in `**Files:**` or explain why none change.
Search for existing equivalents before adding new helpers/files (missed reuse = `finding`).

### 2. Ambiguities and untested requirements
Every task must be unambiguous to implement. Flag choices left to the implementer, mismatched
counts/cross-references, decided behaviours lacking a `**Tests:**` entry (or hand-check note),
misplaced test files, or untested SQL/migrations/queries.

### 3. Speculative complexity
Flag unrequested abstractions (single caller), configurability, speculative cases, or wrong-layer
placement. Cheap good practice (indexes, bounded reads, timeouts) is never a finding.

### 4. UI and visual gaps
Only if user-visible output can change: flag missing mockup capture tests, elements/states/icons/copy
not in any cited frame or `## Decisions`, tasks building items still in `## Undrawn`, missing fixture
states, or comparisons ordered before their capture task.

### 5. Execution confidence
Open with `CONFIDENCE: <0-100>%` — how likely an implementer following the plan as written lands
green on the first try. Below it, list each gap lowering the score with
`closes with: plan | operator | running it` (`plan` = an edit to the artifacts closes it;
`operator` = needs an operator answer; `running it` = can only be verified by executing the work).

Last line of the report: `PLAN-CHECK-CLEAN` (zero `blocker`/`finding`) or `PLAN-CHECK-FINDINGS <count>`.

## Decision

1. **Implementer groups:** every task in exactly one group (≤3 tasks). Fill
   to cap in plan order, keeping dependent/shared-file tasks together.
2. **Review panel:** pick from **The review catalog** below only reviewers with something to read
   (`primary` always; docs-only → `primary` alone). One slot per entry.
3. **Visual verification:** `not configured` if no `## visual verification`; else `required` if
   anything user-visible can change (including consumed API responses, CORS, auth, routing; doubt →
   `required`), else `skipped`. Name no model or effort.

## Answer format

Report, then a line reading exactly `===DECISION===`, then the decision JSON alone (one-line
`reason`s, nothing after):

```json
{
  "groups": [{ "tasks": ["1", "2"], "reason": "…" }],
  "panel": [
    { "slots": ["primary"], "reason": "…" },
    { "slots": ["performance"], "reason": "…" }
  ],
  "visual": { "verify": "required", "reason": "…" }
}
```
