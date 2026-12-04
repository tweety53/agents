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

Take the first point that holds on disk, saying "resuming `<name>` at `<point>`": no worktree →
kickoff's worktree step; `<changeRoot>/plan.md` or `<changeRoot>/tasks.md` absent → **2. Plan**;
no `flow record decisions -change <name>` → **3. Plan check**; otherwise `skills/flow/implement.md`.

## 2. Plan

Plan in this **single warm session** — explore the worktree directly (or fan out read-only
`Explore`/`research` helpers when useful), clarify inline in the same context, and write the plan
directly to `<changeRoot>` (`<project>-worktrees/<name>/spectre/changes/<name>/`, gitignored).

**Clarifications.** Ask inline or via **AskUserQuestion** in this same session when no option can
honestly be recommended or a wrong pick is costly to undo; otherwise take the recommended option
and note it in `plan.md`. A plan over ~15 tasks or 25 frames asks which slices to split into; each
deferred slice is filed as a linked Story (`Split from <KEY>`). End with an approval confirmation
(taken unasked under `## decisions: recommended`).

**Files.** Write two files in `<changeRoot>`:

- **`plan.md`** — relaxed, concise Markdown (like built-in plan mode): goal/context, approach and
  key decisions, and how it will be verified (include `### Live check` if touching a running service
  or stored state, and `## Undrawn` if any user-visible element lacks a declared mockup). No rigid
  section boilerplate.
- **`tasks.md`** — lightweight checklist for downstream grouping and ticking:
  - Column-0 `- [ ] <n>. <title>` (flat integer `<n>`)
  - `**Files:**` (backticked repo-relative paths, or `none`)
  - Optional `**Tests:**`, `**Commit:**` (scope = module), and brief steps. Each decided behaviour
    should be covered by a test; user-visible/CLI/pipeline changes include a `<project>/README.md`
    update.

### UI and mockups

When the change can alter what a user sees, `## Undrawn` in `plan.md` lists every element, state,
icon, copy string and variant no declared mockup draws, and every missing icon; the plan is not
approvable while non-empty. With a `design repo` row, dispatch **The designer**
(`skills/flow/designer-brief.md`); without one, ask the operator inline until resolved in `plan.md`.

## 3. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.superpowers/sdd/decision.json
```

`skills/flow/plan-check-prompt.md` is canonical (tool-less `decider` reviewing a compact summary of
`plan.md` and `tasks.md`). Exit 1/2 stops the run with its stderr. The report's last line decides:

- **`PLAN-CHECK-CLEAN`** — go on, unless `CONFIDENCE < 90%` or any **Execution confidence** gap has
  `closes with: plan` (in which case auto-raise below).
- **`PLAN-CHECK-FINDINGS <n>`** (or auto-raising confidence) — triage directly in this warm session:
  fix findings with an obvious fix; close every **Execution confidence** gap marked `closes with: plan`
  in `plan.md`/`tasks.md` (never deferred as accepted); ask the operator inline if a fix would change
  a settled decision or a gap has `closes with: operator`; record remaining non-`plan` findings left
  standing in `plan.md` as `Accepted: <finding> — <why>`.
- **`PLAN-CHECK-NOT-RUN`** — say so on `**Plan check:**`, never as clean.

If `tasks.md` or `plan.md` changed after the check (including confidence auto-raising), re-run
`plan-check`. A re-check that carries a `[blocker]` or `[finding]`, or a gap with `closes with: plan`,
gets another triage in this session and another re-check, up to **2 triage rounds** in all; advisories
and low confidence alone start no further round. Record the decision from the last check, and report
its score and findings on `**Confidence:**` and `**Plan check:**` (what the second round leaves is
reported, not triaged). An operator's plan change updates `plan.md`/`tasks.md` in this session, runs
one re-check, and hands off again.

```bash
flow record decision -change <name> -file <abs-worktree>/.superpowers/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

## The `STARTED` handoff block

End the run here so `/flow <name>` implements on a fresh context (omit conditional lines when absent):

````text
## Plan ready

<2–4 lines: what the plan implements, in product terms, from `plan.md`>

**Decision:** <groups as task lists> · panel <slot, …> · visual <verify>
**Confidence:** <n>%[ → <n>%]
**Plan:** <absolute path of plan.md>
**Plan check:** <absolute path of the first report — clean | <n> fixed, <n> accepted | not run>[ · <rounds> rounds, last: <clean | <n> findings | not run>]
**Jira:** <skip reason, or line appended to description>

Next:
/clear
```
/flow <name>
```
````
