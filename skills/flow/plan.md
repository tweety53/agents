# Plan

## 1. Kickoff

Jira key from args, else ask once (optional; a Jira failure never blocks: `⚠ Jira: skipped — <reason>`).
Name `<lowercased-key>-<slug>`, or `<slug>` without a key (slug `[a-z0-9-]+`, ≤48 chars); resume an existing `<lowercased-key>-*` match, ask if several. `STARTED` → **Resuming**.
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
   - Use the **Glossary**'s (`core.md`) terms in `plan.md`/`tasks.md`; a term added or redefined gets a task that updates the glossary.
   - Fan out read-only `explorer` subagents (`core.md` **Dispatch envelope**; `Role: explorer`, `Key: explore-<n>`, `subagent_type: Explore`) when codebase exploration helps.
   - **Design tree:** map the open decisions, each branching into those that hang off it. Never ask what you can look up (`explorer` dispatch for codebase facts); ask only for facts no tool may reach (e.g. production state), never assume them.
   - **Architectural** decisions (data model/schema, module or service boundaries, public interfaces/wire contracts, new dependencies or infrastructure, concurrency/consistency, security model, irreversible migrations): **always ask**. Ask any other only when no option is honestly recommendable or a wrong pick is costly; otherwise take the recommended option and note it in the plan.
   - **Rounds:** the frontier is every decision to ask whose prerequisites are settled. Ask all of it, numbered, each with a recommended answer and worded so "yes" accepts it; wait for the answers, then recompute until it is empty. A question depending on an open one waits for a later round.
     - Every planning question is plain text, never **AskUserQuestion**: put the whole round in one numbered message and end the turn.
   - Plans over ~15 tasks or 25 frames ask how to split (deferred slices filed as linked Stories `Split from <KEY>`).
   - Record each answer in `plan.md`'s key decisions below `## Summary`, which is capped at 40 lines.
   - The operator approves the plan and you exit Plan Mode (`ExitPlanMode` on Claude Code); if anything was asked, the approval carries the summary of what was decided. Write no `<changeRoot>` files before it.
2. After Plan Mode, write directly to `<changeRoot>` (`<worktree>/.flow/changes/<name>/`, gitignored):
   - **`plan.md`:** concise Markdown, with a `## Summary` section at its top, written last, once the rest of `plan.md` and `tasks.md` are done (at most 40 lines, no `## ` heading inside: the task as asked, goal, approach, key decisions, risk areas — security, data, concurrency, UI); with `tasks.md` it is all the judges see (`plan-check`, `pair-judge`), so keep it current. Below it: verification (add `### Live check` if touching a running service/stored state, and `## Undrawn` if any user-visible element lacks a mockup).
   - **`tasks.md`:** column-0 `- [ ] <n>. <title>` (flat integer `<n>`), brief steps, nothing else. Cover decided behaviour with tests; user-visible/CLI/pipeline changes update `<project>/README.md`.
   - **UI & mockups:** non-empty `## Undrawn` blocks approval. With `design repo`, dispatch `designer` (`skills/flow/designer-brief.md` — `Role: designer`, `Key: designer-<k>`, pair from `flow-guard pair-judge designer <file>`); without one, resolve inline with the operator.

## 3. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.flow/sdd/decision.json
```

Exit 1/2 stops with stderr. Last line of the report decides:
- **`PLAN-CHECK-CLEAN`** — proceed.
- **`PLAN-CHECK-FINDINGS <n>`** — triage inline: fix obvious defects in `plan.md`/`tasks.md`, ask the operator if a fix changes a settled decision, or record `Accepted: <finding> — <why>` in `plan.md`. Re-run `plan-check` once if files changed (at most **1 triage round**; report anything still open).
- **`PLAN-CHECK-NOT-RUN`** — note on `**Plan check:**`, never as clean.

```bash
flow record decision -change <name> -file <abs-worktree>/.flow/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

## Handoff

End here so `/flow <name>` implements on a fresh context. The `core.md` **Handoff output** carries: a 2–4 line product summary, `**Decision:**` (groups · panel · visual), the `plan.md` and plan-check report paths (with clean/fixed/accepted/not-run status) and any Jira note; `Next:` is `/flow <name>`.
