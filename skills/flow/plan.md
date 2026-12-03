# Plan

`/flow`'s planning phase, from kickoff to the plan gate.

## 1. Kickoff

Resolve the linked Jira issue first (key in args, else ask once; **none** is valid; Jira never
blocks — a failed call is `⚠ Jira: skipped — <reason>`). Change name: with an issue, one candidate
starting `<lowercased-key>-` resumes at its state (several: ask; none: `<lowercased-key>-<slug>`);
without one, the kebab-cased slug (`[a-z0-9-]+`, ≤48 chars). A name already at `STARTED` continues
at **Resuming at `STARTED`**. Transition the issue to In Progress, then mark the stage and write
`STARTED`:

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
```

```json
{ "state": "STARTED", "branch": null, "worktrees": {},
  "jiraIssue": "<resolved key, or null>", "prUrl": null, "updatedBy": "/flow" }
```

Create the worktree before reading or writing any file; from here no phase touches the main checkout:

```bash
flow-guard kickoff-worktree <project> <name> [<base>]
```

Exit 0 prints `worktree: <abs-worktree>` and `merge-base: <sha>`; non-zero stops the run.

## Resuming at `STARTED`

Take the first point that holds on disk (`<sdd>` is `<abs-worktree>/.superpowers/sdd`), saying
"resuming `<name>` at `<point>`": no worktree → kickoff's worktree step; no explicit approve in
`<sdd>/planner/draft.md`'s `## Answers` → if `## Answers` is empty relay `## Questions`, else next
design round; no `flow record decisions -change <name>` → final planner then **4. Plan check**;
otherwise `skills/flow/implement.md`.

## 2. Design

**A `planner` dispatch brainstorms and writes the plan, never the parent.** Write the ticket (Jira
issue or request verbatim) to `<sdd>/planner/ticket.md`. Each planner dispatch is fresh,
`subagent_type: flow-planner`, pair from `planner` (`skills/flow-contracts/model-policy.md`),
description `plan-<n>`, no `fork`:

```text
Role: planner
Key: plan-<n>
<baseline pointer>
Mode: design-round | final-plan | triage-plan-check
Change: <name>
Worktree: <abs-worktree>
Instructions: <skill-dir>/plan.md
Ticket: <sdd>/planner/ticket.md
Draft: <sdd>/planner/draft.md
Report: <plan-check report path>   # triage-plan-check only
```

Planner output (exact lines):

```text
status: DRAFT-UPDATED | PLAN-WRITTEN | QUESTIONS | BLOCKED
draft: <abs path to draft.md>      # design-round / QUESTIONS
change-root: <changeRoot>          # PLAN-WRITTEN
reason: <one line>                 # BLOCKED only
```

**A design round** reads the ticket, code and `<sdd>/planner/draft.md`, rewrites the draft in place
and asks nothing: `## Facts` (`path:line`); design with `### Settled` (answers verbatim);
`## Questions` (`### Q<n>.`, plain sentences, 2–4 options with a one-line consequence, one marked
recommended where honest, convergence confirm last); `## Auto-taken` (`<id>: <chosen> — <over what>`);
`## Undrawn`; `## Answers` (parent's alone, folded into `### Settled` each round).

**Asking.** Ask when no option can honestly be recommended or a wrong pick is costly to undo;
otherwise take the recommended option under `## Auto-taken`. A design over ~15 tasks or 25 frames
asks which slices to split into; each deferred slice is filed as a linked Story (`Split from <KEY>`).
Settle a non-empty `## Undrawn` first, print the draft's path, ask
`## Questions` verbatim (four per **AskUserQuestion**) and append answers under `## Answers`. A
round ends on **Anything unclear before I move on?** with **Approve the design and move on**
*(recommended, preview carrying the design)* and **Another round — I have something**; only an
explicit approve ends the rounds (taken unasked under `## decisions: recommended`).

### UI and mockups

When the change can alter what a user sees, `## Undrawn` lists every element, state, icon, copy
string and variant no declared mockup draws, and every missing icon; the design is not approvable
while non-empty. With a `design repo` row, dispatch **The designer** (`skills/flow/designer-brief.md`);
without one, ask the operator until each item lands in `## Answers` and a `## Decisions` entry.

## 3. Artifacts and plan

One final planner dispatch after approve:

```bash
spectre new "<name>"   # in the worktree; exit 1 `already exists` on resume: revise in place, never --force
```

It fills `<changeRoot>` (`<project>-worktrees/<name>/spectre/changes/<name>/`, gitignored):

- **`proposal.md`** — `## Why`, `## What changes`.
- **`design.md`** — `## Context`; `## Decisions` (each `### <decision>` with kebab-case `**ID:**`
  and one line: choice and why; overturned decisions get a new entry naming the old ID);
  `## Verification` (proof, each new/changed query's bound and index, `### Live check` if touching a
  running service or stored state); `## Undrawn` while non-empty.
- **`tasks.md`** — column-0 `- [ ] <n>. <title>`
  (flat integer `<n>`), steps `  - [ ] **Step N: …**` beneath; column-0 `**Files:**` (repo-relative,
  backticked), `**Tests:**` (backticked, or `none`) and `**Commit:**` (subject, scope the module).

Each decided behaviour is pinned by a named test; each task's verify step runs its own lint and
tests; user-visible, command, flag, file-format or pipeline changes plan a task naming
`<project>/README.md`.

Run `spectre validate "<name>"`, repair exit-1 findings (exit 2 stops the plan), and return
`PLAN-WRITTEN` — or `QUESTIONS` if an ambiguity arises, written to `## Questions` for the parent to
relay to a fresh final dispatch. A failure is redispatched once; a second stops the run.

## 4. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.superpowers/sdd/decision.json
```

`skills/flow/plan-check-prompt.md` is canonical. Exit 1/2 stops the run with its stderr. The report's
last line decides:

- **`PLAN-CHECK-CLEAN`** — go on, unless `CONFIDENCE < 90%` or any **Execution confidence** gap has
  `closes with: plan` (in which case auto-raise below).
- **`PLAN-CHECK-FINDINGS <n>`** (or auto-raising confidence) — one fresh final planner
  (`Mode: triage-plan-check`) naming the report triages: fixes findings with an obvious fix; closes
  every **Execution confidence** gap marked `closes with: plan` in the artifacts (never deferred as
  `Accepted`); returns `QUESTIONS` if a fix would change a `## Decisions` entry or a gap has
  `closes with: operator`; records remaining non-`plan` findings left standing in `design.md`'s
  `## Decisions` as `Accepted: <finding> — <why>` (citing `path:line` if contested); re-runs
  `spectre validate` and returns `PLAN-WRITTEN`.
- **`PLAN-CHECK-NOT-RUN`** — say so on `**Plan check:**`, never as clean.

If `tasks.md` or `design.md` changed after the check (including confidence auto-raising), re-run
`plan-check`. A re-check that carries a `[blocker]` or `[finding]`, or a gap with `closes with: plan`,
gets another triage as above and another re-check, up to **2 triage rounds** in all; advisories and
low confidence alone start no further round. Record the decision from the last check, and report its
score and findings on `**Confidence:**` and `**Plan check:**` (what the second round leaves is
reported, not triaged). An operator's plan change goes to `## Answers` for a fresh final planner, one
re-check, and the handoff again.

```bash
flow record decision -change <name> -file <abs-worktree>/.superpowers/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

## The `STARTED` handoff block

End the run here so `/flow <name>` implements on a fresh context (omit conditional lines when absent):

````text
## Plan ready

<2–4 lines: what the plan implements, in product terms, from `proposal.md`'s `## What changes`>

**Decision:** <groups as task lists> · panel <slot, …> · visual <verify>
**Confidence:** <n>%[ → <n>%]
**Design:** <absolute path of design.md>
**Plan check:** <absolute path of the first report — clean | <n> fixed, <n> accepted | not run>[ · <rounds> rounds, last: <clean | <n> findings | not run>]
**Jira:** <skip reason, or line appended to description>

Next:
/clear
```
/flow <name>
```
````
