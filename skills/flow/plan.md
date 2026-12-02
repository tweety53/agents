# Plan

`/flow`'s planning phase, from kickoff to the plan gate. Loaded by `skills/flow/SKILL.md` on a
creating run and on a run finding `STARTED`.

## 1. Kickoff

Resolve the linked Jira issue first (a key in the arguments, else ask once; **none** is valid), then
the change name (**Change name resolution**, **Jira integration**, `skills/flow-contracts/core.md`):
with an issue, exactly one candidate starting `<lowercased-key>-` is this change, resumed at its
recorded state (several: an **AskUserQuestion**; none: `<lowercased-key>-<slug>`); without one, the
kebab-cased slug, and with neither given the candidates whose planning artifacts are incomplete. A name already at `STARTED`
continues at **Resuming at `STARTED`**. Transition the issue to In Progress (a failure is one
skipped-with-reason line). Then mark the stage and write `STARTED`
(**The change record**, `skills/flow-contracts/core.md`):

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
```

```json
{ "state": "STARTED", "branch": null, "worktrees": {}, "artifactUrl": null,
  "jiraIssue": "<resolved key, or null>", "prUrl": null, "updatedBy": "/flow" }
```

**Create the worktree before any file is read or written**; from here no phase touches the main checkout.

```bash
flow-guard kickoff-worktree <project> <name> [<base>]
```

`<base>` is the run's `--base <branch>`, omitted when none was given. Exit 0 prints `worktree:
<abs-worktree>` and `merge-base: <sha>`; exit 1 or 2 ends the turn naming the command and output.

## Resuming at `STARTED`

Take the first point that holds on disk (`<sdd>` is `<abs-worktree>/.superpowers/sdd`), saying
"resuming `<name>` at `<point>`": no worktree — kickoff's worktree step; no explicit approve in
`<sdd>/planner/draft.md`'s `## Answers` — `## Answers` empty: relay its `## Questions`, else the next design round; no `flow record decisions -change
<name>` — a final planner, then **4. Plan check**; otherwise `skills/flow/implement.md`.

## 2. Design

**A `planner` dispatch brainstorms and writes the plan, never the parent.** Write the ticket (Jira
issue or the request verbatim) to `<sdd>/planner/ticket.md`. Each planner dispatch is fresh,
`subagent_type: flow-planner`, pair from the `planner` role (`skills/flow-contracts/model-policy.md`),
description `plan-<n>` (this run's count from 1), no `fork`; its prompt carries `Role: planner`, the
two baseline sentences, the report-tersely line, the change name, the absolute worktree, this file's
path and **"Dispatch no agent: read the code yourself with Read, Grep, Glob and Bash."**

**A design round** reads the ticket, the code and `<sdd>/planner/draft.md`, rewrites the draft in
place and asks nothing: `## Facts` (each with `path:line`); the design with `### Settled` (answers,
verbatim); `## Questions` (each `### Q<n>.`, plain sentences, two to four options with a one-line
consequence, one marked recommended where honest, the convergence confirm last); `## Auto-taken`
(`<decision id>: <chosen> — <over what>`); `## Undrawn`; `## Answers` (the parent's alone, moved into
`### Settled` each round).

**Asking.** Ask when no option can honestly be recommended or a wrong pick is costly to undo;
otherwise take the recommended option under `## Auto-taken`. A design over about 15 tasks or 25
frames asks which slices to split into; each other slice becomes its own Story opening `Split from
<KEY>`, moved to **Slice queue** (**Jira integration**). Settle a non-empty `## Undrawn` first,
print the draft's path, ask `## Questions` verbatim (four per **AskUserQuestion**) and append the
answers under `## Answers`. A round ends on **Anything unclear before I move on?** with **Approve
the design and move on** *(recommended)* and **Another round — I have something**, the approve
option's `preview` carrying the design; only an explicit approve ends the rounds (taken unasked under
`## decisions: recommended`).

### UI and mockups

When the change can alter what a user sees (`skills/flow-contracts/project-configuration-visual.md`),
`## Undrawn` lists each element, state, icon, copy string and variant no declared mockup draws, and each icon the icon set lacks; the
design is not approvable while it holds one. With a `design repo` row the parent dispatches **The
designer** (`skills/flow/designer-brief.md`) for the list; without one each item goes to the operator
until a mockup or description lands in `## Answers` and a `## Decisions` entry.

## 3. Artifacts and plan

One final planner dispatch after the approve:

```bash
spectre new "<name>"   # in the worktree; exit 1 `already exists` on a resume: revise in place, never --force
```

It fills `<changeRoot>` (`<project>-worktrees/<name>/spectre/changes/<name>/`, gitignored):

- **`proposal.md`** — `## Why`, `## What changes`.
- **`design.md`** — `## Context`; `## Decisions`, each `### <decision>` with its `**ID:**`
  (kebab-case, assigned once) and one line: the choice and why; `## Verification` — how the change
  is proven, each new or changed query's bound and index, a `### Live check` for a change touching a running
  service or stored state; `## Undrawn` while it holds an item. An overturned decision gets a new
  entry naming the old ID, never an edit.
- **`tasks.md`** — superpowers:writing-plans quality (newest
  `~/.claude/plugins/cache/*/superpowers/*/skills/writing-plans/SKILL.md`), spectre's shape: a
  column-0 `- [ ] <n>. <title>`, `<n>` a flat integer, steps `  - [ ] **Step N: …**` beneath; each
  task carries column-0 `**Files:**` (repo-relative, backticked), `**Tests:**` (backticked, or
  `none`) and `**Commit:**` (subject, scope the module its files carry).

Each decided behaviour is pinned by a named test; each task's verify step runs its own lint and tests; a user-visible, command, flag, file-format or
pipeline change plans a task naming `<project>/README.md`; a multi-repository plan sorts tasks
under `## <repository>`.

It runs `spectre validate "<name>"`, repairs every exit-1 finding (exit 2 stops the plan), and
returns `PLAN-WRITTEN` — or `QUESTIONS` the moment writing surfaces an ambiguity **2. Design**
would ask, written to `## Questions`; the parent relays and a fresh final dispatch takes the
answers. A failure is redispatched once; a second stops the run.

## 4. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.superpowers/sdd/decision.json
```

`skills/flow/plan-check-prompt.md` is canonical for the checks and the decision (groups, panel
slots, visual verification, no model). Exit 1 and 2 stop the run with its stderr. The report's last
line decides:

- **`PLAN-CHECK-CLEAN`** — go on.
- **`PLAN-CHECK-FINDINGS <n>`** — one fresh final planner, its prompt naming the report, triages: it
  fixes each finding with one obvious fix; a finding whose fix would change a `## Decisions` entry
  returns `QUESTIONS` quoting it beside the options; each finding left standing goes into
  `design.md`'s `## Decisions` as `Accepted: <finding> — <why>`, a contest naming the `path:line`
  it rests on. It re-runs `spectre validate` and returns `PLAN-WRITTEN`.
- **`PLAN-CHECK-NOT-RUN`** — say so on the `**Plan check:**` line, never as clean.

**A `tasks.md` changed after the check re-runs it once**, before the decision is recorded; its
findings are reported on the `**Plan check:**` line, not triaged again. An operator's plan change goes to `## Answers` for a fresh final planner, then one re-check and the handoff again.

```bash
flow record decision -change <name> -file <abs-worktree>/.superpowers/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

## The `STARTED` handoff block

`/flow` has no gate question: the run ends here and `/flow <name>` implements on a fresh context.
The block is the run's final message, whole; a conditional line prints only when its condition holds.

````text
## Plan ready

<2–4 lines: what the plan implements, in product terms, from `proposal.md`'s `## What changes`>

**Decision:** <groups as task lists> · panel <slot, …> · visual <verify>
**Design:** <absolute path of design.md>
**Plan check:** <absolute path of the report — clean | <n> fixed, <n> accepted | not run>[ · re-run: <clean | <n> findings | not run> — only when the check re-ran]
**Jira:** <the skip reason, or the line appended to the description — only when a Jira call failed or the run appended>

Next:
/clear
```
/flow <name>
```
````
