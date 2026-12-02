# Model policy

flowd embeds this file's role tables; its store holds each role's allowed pairs (`flow policy get`).
Every `flow-*` dispatch carries `Role: <id>` naming a role below; no role fits → `general`.

## Model and effort

Write the prompt to `<abs-worktree>/.superpowers/sdd/pair-judge/<key>.md`, then dispatch on the pair
printed by:

```bash
flow-guard pair-judge <role> <abs-worktree>/.superpowers/sdd/pair-judge/<key>.md
```

`opus/flow-low` is `subagent_type: flow-low`, `model: opus`; `@medium` adds `effort: medium`. An
explicit operator instruction overrides the pair.

## Allowed pairs

### Planning

| Role | Does |
|---|---|
| `explorer` | Reads the codebase to answer a planner's question. |
| `plan-designer` | Proposes a design or plan for the planner to choose from. |
| `designer` | Draws, in a worktree of the project's design repo and in its own style, every element the planner's design lists as undrawn. |
| `planner` | Writes the design and the task plan. |
| `decider` | Reviews the approved plan and decides the implementer groups, the review panel's slots and visual verification (headless, `plan-check`); on `/flow-interactive`, each request's review panel and its pairs (headless, `review-decide`). |

### Implementation

| Role | Does |
|---|---|
| `implementer` | Writes the code for a group of tasks, tests first. |
| `no-progress-fixer` | Takes over a fix loop that made no progress — any loop's fixer, with every earlier round's report. |
| `operator-asked` | Runs a task the operator asked a subagent for, in their own words, inside a /flow-interactive request. |

### Review

| Role | Does |
|---|---|
| `panel-reviewer` | Reviews the whole branch, first pass. |
| `panel-rerun` | Re-reviews the branch after a fix round. |
| `panel-fix` | Fixes what the review panel found. |
| `minor-fix` | Fixes a review round's Minors when the round raised nothing worse. |

### Verification

| Role | Does |
|---|---|
| `visual-verifier` | Reads the captured views against their mockups and returns each view's verdict and defects. |

### Self-review

| Role | Does |
|---|---|
| `self-review-pass` | Reviews a finished change and the run that built it. |

### Fix loop

| Role | Does |
|---|---|
| `loop-plan` | Plans the fixes of a loop change; no skill dispatches it since the self-review pass became read-only. |
| `loop-fix` | Makes one planned fix. |
| `loop-review-1` | First review of that fix. |
| `loop-review-r` | Re-review once that fix is corrected. |

### General

| Role | Does |
|---|---|
| `general` | Triages a failing test `flow-guard run-verify-list` marks `undecided`, and any task no other role fits; the operator adds pairs in the Agent roles view. |

### Pair choice

| Role | Does |
|---|---|
| `pair-judge` | Picks each dispatch's model and effort from its role's allowed pairs. |
