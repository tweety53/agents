# Plan

`/flow`'s planning phase, from kickoff to the plan gate.

## 1. Kickoff

Resolve Jira issue first (key in args, else ask once; **none** is valid; failures never block: `⚠ Jira: skipped — <reason>`).
Name: with an issue, resume a single `<lowercased-key>-*` match (several: ask; none: `<lowercased-key>-<slug>`); without one, kebab-case slug (`[a-z0-9-]+`, ≤48 chars). If already `STARTED`, jump to **Resuming**.
Transition issue to In Progress, begin stage, write `STARTED`, and create worktree (from here never touch the main checkout):

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
# state JSON: { "state": "STARTED", "branch": null, "worktrees": {}, "jiraIssue": "<key|null>", "prUrl": null, "updatedBy": "/flow" }
flow-guard kickoff-worktree <project> <name>
```

Exit 0 prints `worktree:` and `merge-base:`; non-zero stops.

**Resuming at `STARTED`:** say `resuming <name> at <point>` for the first missing item: worktree → kickoff worktree; `plan.md`/`tasks.md` → **2. Plan**; `flow record decisions -change <name>` → **3. Plan check**; else `skills/flow/implement.md`.

## 2. Plan

1. **Enter Plan Mode** (`EnterPlanMode` on Claude Code; in harnesses without Plan Mode, explore read-only in this warm session) for exploration and drafting.
   - **Glossary** (`core.md`): read it before exploring or drafting, and use its terms in `plan.md`/`tasks.md`; a term added or redefined gets a task that updates the glossary.
   - Fan out read-only `explorer` subagents via `core.md` **Dispatch envelope** (`Role: explorer`, `Key: explore-<n>`, pair from `flow-guard pair-judge explorer <file>` as `subagent_type: Explore`, `model: <model>`, `effort: <effort>`) when codebase exploration helps.
   - **Clarifications:** ask inline or via **AskUserQuestion** only when no option is honestly recommendable or a wrong pick is costly; otherwise take the recommended option and note it in the plan. Plans over ~15 tasks or 25 frames ask how to split (deferred slices filed as linked Stories `Split from <KEY>`).
   - Confirm approval and exit Plan Mode (`ExitPlanMode` on Claude Code; auto-taken under `## decisions: recommended`).
2. **On exit from Plan Mode, never start implementing.** Stay in `/flow` planning and write directly to `<changeRoot>` (`<worktree>/.flow/changes/<name>/`, gitignored):
   - **`plan.md`:** concise Markdown, with a `## Summary` section at its top, written last, once the rest of `plan.md` and `tasks.md` are done (at most 40 lines, no `## ` heading inside: the task as asked, goal, approach, key decisions, risk areas — security, data, concurrency, UI); with `tasks.md` it is all the judges see (`plan-check`, `pair-judge`), so keep it current. Below it: goal/context, approach, key decisions, verification (add `### Live check` if touching a running service/stored state, and `## Undrawn` if any user-visible element lacks a mockup).
   - **`tasks.md`:** column-0 `- [ ] <n>. <title>` (flat integer `<n>`), brief steps, nothing else. Cover decided behaviour with tests; user-visible/CLI/pipeline changes update `<project>/README.md`.
   - **UI & mockups:** non-empty `## Undrawn` blocks approval. With `design repo`, dispatch `designer` (`skills/flow/designer-brief.md` — `Role: designer`, `Key: designer-<k>`, pair from `flow-guard pair-judge designer <file>`); without one, resolve inline with the operator.

## 3. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.flow/sdd/decision.json
```

`skills/flow/plan-check-prompt.md` is canonical. Exit 1/2 stops with stderr. Last line of the report decides:
- **`PLAN-CHECK-CLEAN`** — proceed.
- **`PLAN-CHECK-FINDINGS <n>`** — triage inline: fix obvious defects in `plan.md`/`tasks.md`, ask the operator if a fix changes a settled decision, or record `Accepted: <finding> — <why>` in `plan.md`. Re-run `plan-check` once if files changed (at most **1 triage round**; report anything still open).
- **`PLAN-CHECK-NOT-RUN`** — note on `**Plan check:**`, never as clean.

```bash
flow record decision -change <name> -file <abs-worktree>/.flow/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

## Handoff

End here so `/flow <name>` implements on a fresh context: 2–4 line product summary, `**Decision:**` (groups · panel · visual), absolute `plan.md` and plan-check report paths (with clean/fixed/accepted/not-run status), Jira note if any, then `/clear` and `/flow <name>` in a plain fence.
