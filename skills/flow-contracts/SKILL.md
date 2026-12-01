---
name: flow-contracts
description: The flow pipeline itself plus its contract definitions — the three states and their transitions, the state file shape, project configuration, Jira integration, follow-up issues, and workspace isolation. Load the one file you need; each is canonical for its own contract. The reasoning behind them lives in docs/rationale/.
allowed-tools: Bash(jq:*), Bash(git:*)
license: MIT
metadata:
  author: gymie
  version: "2.0"
---

# flow contracts

Load `core.md` first for any `/flow*` command; load another file only where a skill names it. Each
file is canonical for its own contract.

| File | Covers |
|------|--------|
| [core.md](core.md) | States, transitions, handoffs, stage marks, the state record, project configuration, Jira, operator prompts and auto-resolution |
| [finish-contract-run1.md](finish-contract-run1.md) | Integrate run 1, the self-review pass, base resolution, resolving worktrees |
| [finish-contract-run2.md](finish-contract-run2.md) | Cleanup run 2 and worktree cleanup |
| [git-boundaries.md](git-boundaries.md) | Allowed git actions per command, branch backup, `Flow-Key:` |
| [git-boundaries-commit-chain.md](git-boundaries-commit-chain.md) | The guarded commit chain |
| [model-policy.md](model-policy.md) | Pair choice and the role tables flowd embeds |
| [artifacts-registry.md](artifacts-registry.md) | What each artifact is removed by |
| [known-bugs.md](known-bugs.md) | **The sweep** — defects found in the project's own code |
| [workspace-isolation.md](workspace-isolation.md) | A worktree's own database, cache index, bucket and ports |
| [project-configuration-standards.md](project-configuration-standards.md) | `## standards` resolution and containment |
| [project-configuration-isolation.md](project-configuration-isolation.md) | `## workspace isolation` tables |
| [project-configuration-visual.md](project-configuration-visual.md) | `## visual verification` tables and the `mockups` sidecar |
