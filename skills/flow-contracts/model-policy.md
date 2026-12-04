# Model policy

flowd embeds this file's role tables; its store holds each role's allowed pairs (`flow policy get`).
Every `flow-*` dispatch carries `Role: <id>` naming a role below (default `general`).

Write the prompt to `<abs-worktree>/.flow/sdd/pair-judge/<key>.md`, then dispatch on the pair from
`flow-guard pair-judge [--harness claude|antigravity] <role> <file>`.
Claude Code pairs: `opus/flow-low` → `subagent_type: flow-low`, `model: opus` (`@medium` adds `effort: medium`).
Antigravity pairs: `agy/flash_lite|flash|pro|inherit` → `invoke_subagent` `Model`. An explicit operator instruction overrides the pair.

## Allowed pairs

### Planning
| Role | Does |
|---|---|
| `explorer` | Reads the codebase to answer a planner's question. |
| `designer` | Draws undrawn UI elements in the project's design repo worktree. |
| `planner` | Plans the change in the main session (not a subagent); checked against its allowed pairs at kickoff. |
| `decider` | Reviews the plan summary and tasks (`plan-check`) or interactive request diff (`review-decide`) and picks groups, panel, and visual verify. |

### Implementation
| Role | Does |
|---|---|
| `implementer` | Writes the code for a group of tasks, tests first. |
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
