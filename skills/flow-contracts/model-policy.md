# Model policy

The role catalogue is `stats/internal/modelpolicy/roles.go`; flowd's store holds each role's allowed pairs (`flow policy get`).
Every `flow-*` dispatch carries `Role: <id>` naming a role below (default `general`).

Write the prompt to `<abs-worktree>/.flow/sdd/pair-judge/<key>.md`, then dispatch on the pair from
`flow-guard pair-judge [--harness claude|antigravity] <role> <file>`.
pair-judge prints `<model> <effort>`; the role's pair shape gives the type. Claude Code pairs:
- `<model>/flow-<effort>` → `subagent_type: flow-<effort>`, `model: <model>`, no `effort`.
- `<model>/<type>@<effort>` → `subagent_type: <type>`, `model: <model>`, `effort: <effort>`. `explorer` dispatches `subagent_type: Explore` with `effort: <effort>` (absent, it inherits the session's). `planner` is the main session, never dispatched.

Antigravity pairs: `agy/flash_lite|flash|pro|inherit` → `invoke_subagent` `Model`.
In a flow session, the dispatch-tracker hook (`flow-guard-hook`) denies a Claude Code dispatch whose `subagent_type`, `model` and `effort` match none of its role's allowed pairs (`model` always required). A role's base pairs are always allowed; its opt-in pairs only when the dispatch prompt carries the operator's explicit ask, so the hook allows an opt-in pair only when one column-0 `Pair: <model> <effort>` line of the prompt names exactly that pair, and its deny lists base pairs only. An operator who wants a pair outside both lists adds it to the role's allowed pairs in the Agent roles view. An opt-in pair is dispatched by naming it on one column-0 `Pair: <model> <effort>` line of the digest (e.g. `Pair: fable high`), one pair only: pair-judge then makes no judge call and prints `<model> <effort> operator <reason>`. A Pair line that names a base pair or a pair outside the role's opt-in list, a second Pair line, or extra tokens is ignored and the judge picks as usual.

## Roles

`explorer`, `designer`, `planner`, `decider`, `implementer`, `fixer`, `operator-asked`, `panel-reviewer`, `panel-rerun`, `visual-verifier`, `qa-tester`, `graph-checker`, `self-review-pass`, `general`, `pair-judge`.
