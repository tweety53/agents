# Model policy

flowd embeds this file's role tables; its store holds each role's allowed pairs (`flow policy get`).
Every `flow-*` dispatch carries `Role: <id>` naming a role below (default `general`).

Write the prompt to `<abs-worktree>/.flow/sdd/pair-judge/<key>.md`, then dispatch on the pair from
`flow-guard pair-judge [--harness claude|antigravity] <role> <file>`.
pair-judge prints `<model> <effort>`; the role's pair shape gives the type. Claude Code pairs:
- `<model>/flow-<effort>` → `subagent_type: flow-<effort>`, `model: <model>`, no `effort`.
- `<model>/<type>@<effort>` → `subagent_type: <type>`, `model: <model>`, `effort: <effort>`. `explorer` dispatches `subagent_type: Explore` with `effort: <effort>` (absent, it inherits the session's). `planner` is the main session, never dispatched.

Antigravity pairs: `agy/flash_lite|flash|pro|inherit` → `invoke_subagent` `Model`.
In a flow session, `flow-guard hook dispatch-tracker` denies a Claude Code dispatch whose `subagent_type`, `model` and `effort` match none of its role's allowed pairs (`model` always required). An operator who wants another pair adds it to the role's allowed pairs in the Agent roles view. An opt-in pair is dispatched by naming it on one column-0 `Pair: <model> <effort>` line of the digest (e.g. `Pair: fable high`), one pair only: pair-judge then makes no judge call and prints `<model> <effort> operator <reason>`. A Pair line that names a base pair or a pair outside the role's opt-in list, a second Pair line, or extra tokens is ignored and the judge picks as usual.

## Allowed pairs

### Planning
| Role | Does |
|---|---|
| `explorer` | Reads the codebase to answer a planner's question. |
| `designer` | Draws undrawn UI elements in the project's design repo worktree. |
| `planner` | Plans the change in the main session (not a subagent); checked against its allowed pairs at kickoff. |
| `decider` | Reviews the plan summary and tasks (`plan-check`) or interactive request diff (`review-decide`) and picks task dependencies and paths, panel, and visual verify. |

### Implementation
| Role | Does |
|---|---|
| `implementer` | Writes the code for one task, tests first. |
| `fixer` | Fixes review findings, failing tests, missing commits, and verify defects. |
| `operator-asked` | Executes one `/flow-interactive` request. |

### Review
| Role | Does |
|---|---|
| `panel-reviewer` | Reviews the branch on pass 1. |
| `panel-rerun` | Re-reviews the branch after a fix round. |

### Verification
| Role | Does |
|---|---|
| `visual-verifier` | Checks captured screenshots against mockups. |

### Self-review
| Role | Does |
|---|---|
| `self-review-pass` | Reviews a finished change and the run that built it. |

### General
| Role | Does |
|---|---|
| `general` | Triages `undecided` test failures and tasks no other role fits. |

### Pair choice
| Role | Does |
|---|---|
| `pair-judge` | Picks each dispatch's model and effort from its role's allowed pairs. |
