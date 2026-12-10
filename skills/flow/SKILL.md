---
name: flow
description: Single-command pipeline — plan, implement behind the decided review panel, then integrate and clean up across the same three-state pipeline, pausing only at the human gates. Re-run to resume, fix, or integrate. Use for /flow.
allowed-tools: Bash(flow:*)
license: MIT
---

Load `skills/flow-contracts/core.md` first, run `flow state find <name-or-best-guess>` (records in more than one project: stop and name them, never pick one; exactly one: that project's repo root is `-C`), check state with `flow state get <name-or-best-guess> -C <repo-root>` (exit 1 `no state recorded` = no state; other non-zero stops), and route per the state table in `core.md`. A mistaken or stale record is retired with `flow state set` to `state: FINISHED`.

Task dependencies and paths, review panel, and visual verification come from `<abs-worktree>/.flow/sdd/decision.json`; every dispatch uses `flow-guard pair-judge` (`skills/flow-contracts/model-policy.md`). An operator who wants another pair adds it to the role's allowed pairs in the Agent roles view. Never ask a planning-effort, model, or review-panel question.
