---
name: flow
description: Single-command pipeline — plan, implement behind the decided review panel, then integrate and clean up across the same three-state pipeline, pausing only at the human gates. Re-run to resume, fix, or integrate. Use for /flow.
allowed-tools: Bash(spectre:*), Bash(flow:*)
license: MIT
---

Drive the three-state pipeline (`STARTED` → `IN_PROGRESS` → `FINISHED`) end to end in one command.
This file is the router: it resolves state and dispatches into the phase file in force.

**Announce at start:** "Using flow for change `<name>`."

**Load `skills/flow-contracts/core.md` first** — canonical for the states, the transition table,
stage marks, guard presence and resolution, the state record, project configuration, Jira,
operator prompts and the handoff shape. **Stage keys** (`skills/flow-contracts/core.md`) names
which phase file marks each key. Load every contract and phase file with the harness's file-read
tool — Read on Claude Code — in offset chunks wherever one read cannot return the whole file,
never with `cat`, whose output cap truncates it.

**No flags.** The only argument is the optional change name or description on a creating or
resuming run, or fix instructions at `IN_PROGRESS`; report anything else rather than ignoring it.

**One exception: `--base <branch>` on a creating run** names the branch the change is cut from and
lands on, in place of the one `origin/HEAD` points at. Kickoff records it on the change's branch in
every repository (`flow-guard kickoff-worktree <project> <name> <base>`, and
`flow-guard kickoff-worktree --from <this change's worktree>` for every worktree added after kickoff), first creating it from that repository's default branch where its origin lacks it, and `flow-guard resolve-base-branch` reads
it back for every later phase, so it is never passed again.
A recorded base gone from origin — merged and deleted — is refused by name by `flow-guard resolve-base-branch`: re-point every worktree of the change at the branch that absorbed it with the three commands integrate's `STOP: base-mismatch` answer names (`skills/flow/integrate.md`), then re-run.

**Models.** The implementer groups, the review panel and visual verification are decided per
change by the plan check (**4. Plan check**, `skills/flow/plan.md`) and read from the recorded
`decision.json`. Every dispatch runs on its role's pair — the decision's for a pass-1 slot, else
picked by `flow-guard pair-judge` at dispatch time (**Model and effort**,
`skills/flow-contracts/model-policy.md`). A plain-language session instruction overrides the
pair(s) it names for this run only, never rewriting the settings store.

## Reading the state

```bash
flow state get <name-or-best-guess> -C <repo-root>
```

Run it as its own Bash call, never chained to another command. **No state** is exit 1 with
`flow: no state recorded for <project>/<name>` on stderr; an exit 1 without that line is a failure
to report, never a creating run. **This call is the health check**: its `⛔ flow: flowd
unreachable` line stops the run before anything else runs — tell the operator to run
`make -C <agents repo>/stats restart` and re-run `/flow`.

- **No state** as above, or exit 0 with `"synthetic": true` — a creating run:
  `skills/flow/plan.md`. It ends at the plan gate with a `/clear` handoff, and the next
  `/flow <name>` enters **The parent orchestrates directly** (`skills/flow/implement.md`).
- **`"state": "STARTED"`** — **Resuming at `STARTED`** (`skills/flow/plan.md`).
- **`"state": "IN_PROGRESS"`, an argument other than the change's name** — a fix run:
  `skills/flow/fix.md`; unless the run leaves an open question, it continues into integrate once it
  writes the state (**Write `IN_PROGRESS`**, `skills/flow/verify-and-handoff.md`).
- **`"state": "IN_PROGRESS"`, no argument or the change's name alone** (**Change name
  resolution (all `/flow*` commands)**, `skills/flow-contracts/core.md`) — an integrate run:
  **Deciding which run this is** (`skills/flow/integrate.md`).
- **`"state": "FINISHED"`** — the wrong-state handoff of **Wrong state for this command**
  (`skills/flow-contracts/core.md`); proceed only on an explicit override.

**Check guard presence** (**Guard presence check**, `skills/flow-contracts/core.md`).

**Every mark's `<change>` is a resolved change name** — on a creating run, deferred until
`skills/flow/plan.md` produces it. The state read above may use a best guess; a mark never does.

## Guardrails

- Never ask a planning-effort, model, or review-panel question: the panel is the recorded
  decision's (**Review panel**, `skills/flow/review-panel.md`).
- Never skip the design gate, or leave `tasks.md` a thin scaffold.
- Never advance the state past what the phase in force is entitled to write — a fix never moves
  the state; an implementation run only ever writes `IN_PROGRESS`; only run 2 (`skills/flow/cleanup.md`)
  writes `FINISHED`.
- Never end a turn mid-run over a phase file's length; read it in offset chunks and continue
  (**A run's size is never a stop.**, `skills/flow-contracts/core.md`).
- A blocking guard, hook, script, skill or contract of the flow tooling is never patched mid-run:
  stop and report `BLOCKED` (**Fewest operator actions**, `skills/flow-contracts/core.md`).
