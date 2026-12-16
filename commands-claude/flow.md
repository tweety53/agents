---
model: opus
description: Single-command pipeline — plan, implement behind the decided review panel, and integrate, pausing only at the human gates
---

Use the **flow** skill (installed globally; let the harness resolve it by name) and follow it exactly.

**Input:** a change name, fix instructions, or a description or Jira key to seed a new change, from
`$ARGUMENTS` or the conversation — plus `--base <branch>` (bare branch name, no remote prefix) on a creating run, and nothing else. Report
any other argument rather than ignoring it.
