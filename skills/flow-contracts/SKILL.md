---
name: flow-contracts
description: The flow pipeline itself plus its contract definitions — the three states and their transitions, the change record's shape, project configuration, Jira integration, and the git boundaries. Load the one file you need; each is canonical for its own contract.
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
| [model-policy.md](model-policy.md) | Pair choice and the role tables flowd embeds |
| [artifacts-registry.md](artifacts-registry.md) | What each artifact is removed by |
| [workspace.md](workspace.md) | Allowed git actions, branch backup, `Flow-Key:`, the guarded commit chain |
| [project-configuration-visual.md](project-configuration-visual.md) | `## visual verification` tables and tagged design-repo frames |
