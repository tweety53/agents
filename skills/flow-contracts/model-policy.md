# Model policy

flowd embeds this file's role tables; its store holds each role's allowed pairs (`flow policy get`).
Every `flow-*` dispatch carries `Role: <id>` naming a role below; no role fits → `general`.

## Model and effort

Write the prompt to `<abs-worktree>/.superpowers/sdd/pair-judge/<key>.md`, then dispatch on the pair
printed by:

```bash
flow-guard pair-judge [--harness claude|antigravity] <role> <abs-worktree>/.superpowers/sdd/pair-judge/<key>.md
```

Claude Code pairs (`opus/flow-low` → `subagent_type: flow-low`, `model: opus`; `@medium` adds
`effort: medium`) are used on Claude Code; Antigravity CLI tiers (`agy/flash_lite`, `agy/flash`,
`agy/pro`, `agy/inherit` → `invoke_subagent` `Model`, no effort) are used on Antigravity CLI (picked
by Claude's headless `pair-judge`/`decider` from the role's `agy/*` base list). An explicit operator
instruction overrides the pair.

## Allowed pairs

### Planning

| Role | Does |
|---|---|
| `explorer` | Reads the codebase to answer a planner's question. |
| `designer` | Draws, in a worktree of the project's design repo and in its own style, every element the planner's design lists as undrawn. |
| `planner` | Writes the design and the task plan. |
| `decider` | Reviews a compact summary of the plan (headless, tool-less `plan-check`) and decides the implementer groups, the review panel's slots and visual verification; on `/flow-interactive`, each request's review panel and its pairs (headless, `review-decide`). |

### Implementation

| Role | Does |
|---|---|
| `implementer` | Writes the code for a group of tasks, tests first. |
| `fixer` | Fixes review findings, failing tests, missing commits and verify defects. |
| `operator-asked` | Runs a task the operator asked a subagent for, in their own words, inside a /flow-interactive request. |

### Review

| Role | Does |
|---|---|
| `panel-reviewer` | Reviews the whole branch, first pass. |
| `panel-rerun` | Re-reviews the branch after a fix round. |

### Verification

| Role | Does |
|---|---|
| `visual-verifier` | Reads the captured views against their mockups and returns each view's verdict and defects. |

### Self-review

| Role | Does |
|---|---|
| `self-review-pass` | Reviews a finished change and the run that built it. |

### General

| Role | Does |
|---|---|
| `general` | Triages a failing test `flow-guard run-verify-list` marks `undecided`, and any task no other role fits; the operator adds pairs in the Agent roles view. |

### Pair choice

| Role | Does |
|---|---|
| `pair-judge` | Picks each dispatch's model and effort from its role's allowed pairs. |
