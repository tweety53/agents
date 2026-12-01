# Self-review

## After a change lands

Every change ends with one review of the run that built it, not of the product. A single agent
reads a bundle of what happened and reports under seven angles, each always present even when
empty:

| Angle | Asks |
|-------|------|
| Problems | What went wrong, and what change to the pipeline would avoid it? |
| What went well | What worked, and how is it reproduced? |
| Instruction gaps | Which missing instruction cost a review or visual-verify fix round, and what prompt update would have avoided it? |
| Cost | What spent tokens or time working or waiting, and could be cut without losing quality? |
| Automation | Which guard, hook, script or other automation would have avoided a problem or a manual step? |
| Simplify | Which instruction, guard or skill section can be made smaller without losing what it protects? |
| Cut | Which instruction, guard or skill section can be deleted: it never fires, never loads, or costs more friction than it saves? |

What happens to a finding:

- **The pass fixes and lands nothing.** It is read-only: no worktree, no branch, no fixer.
- **At most three findings are suggested**, the highest-ranked Critical or Important ones from any
  angle; you approve or decline each on the dashboard's Self-review view and plan any task yourself.
  Every other finding is recorded as noted.
- **A new or extended guard, check or hook is never built by the pass**; it is suggested.

The Simplify and Cut angles start from `flow-guard prune-candidates`: guards that never ran or
never refused, guards and hooks with repeated incidents, and skill files no session loaded in the
last 30 days, as the `flow-skill-load` hook recorded them
before its removal.

Canonical: [`skills/flow-self-review/SKILL.md`](../skills/flow-self-review/SKILL.md).

## Defects in the flow tooling found mid-run

A run blocked by the flow tooling itself, a skill, a guard, the CLI or the service, stops and reports
`BLOCKED`; the fix is a separate change. Canonical: **The flow tooling is never patched mid-run** in
[`skills/flow-contracts/core.md`](../skills/flow-contracts/core.md).
