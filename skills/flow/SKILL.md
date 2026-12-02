---
name: flow
description: Single-command pipeline — plan, implement behind the decided review panel, then integrate and clean up across the same three-state pipeline, pausing only at the human gates. Re-run to resume, fix, or integrate. Use for /flow.
allowed-tools: Bash(spectre:*), Bash(flow:*)
license: MIT
---

Drive the three-state pipeline (`STARTED` → `IN_PROGRESS` → `FINISHED`) end to end in one command.
Load `skills/flow-contracts/core.md` first, then route to the phase file below.

**Arguments.** Only flag: `--base <branch>` on a creating run (recorded by `flow-guard
kickoff-worktree <project> <name> <base>` and read back by `flow-guard resolve-base-branch`; if a
recorded base is gone from origin, re-point with land's `STOP: base-mismatch` commands). Positional
argument: optional change name, description or Jira key, or fix instructions at `IN_PROGRESS`.

**Models.** Implementer groups, review panel and visual verification come from
`<abs-worktree>/.superpowers/sdd/decision.json` (**4. Plan check**, `skills/flow/plan.md`). Every
dispatch runs on the pair `flow-guard pair-judge` picks (`skills/flow-contracts/model-policy.md`).
An explicit operator instruction overrides pairs for this run only.

## Reading the state

```bash
flow state get <name-or-best-guess> -C <repo-root>
```

No state is exit 1 with `flow: no state recorded for <project>/<name>` on stderr (any other non-zero
exit stops the run).

- **No state**, or exit 0 with `"synthetic": true` → creating run (`skills/flow/plan.md`). Ends at
  the plan gate with a `/clear` handoff; the next `/flow <name>` implements (`skills/flow/implement.md`).
- **`"state": "STARTED"`** → **Resuming at `STARTED`** (`skills/flow/plan.md`).
- **`"state": "IN_PROGRESS"` + fix instructions** → fix run (**The fix loop**, `skills/flow/verify.md`),
  continuing into integrate unless a question is open.
- **`"state": "IN_PROGRESS"`, bare or change name alone** → integrate run (`skills/flow/land.md`).
- **`"state": "FINISHED"`** → wrong-state handoff (`skills/flow-contracts/core.md`); proceed only on
  an explicit override.

Never ask a planning-effort, model, or review-panel question.
