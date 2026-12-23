# Plan

## 1. Kickoff

Jira key from args, else ask once (optional; a Jira failure never blocks: `⚠ Jira: skipped — <reason>`).
**Base first:** the issue description's very first line must be `Base: <branch>` (bare branch name). Present → that branch is `<base>` for every repo of the change. Absent, unreadable, or no Jira issue → before anything else in planning (no explorer, no kickoff), ask the operator once which branch the change is cut from and lands on; never default to origin/HEAD silently.
Name `<lowercased-key>-<slug>`, or `<slug>` without a key (slug `[a-z0-9-]+`, ≤48 chars); resume an existing `<lowercased-key>-*` match, ask if several. `STARTED` → **Resuming**.
Transition issue to In Progress, begin stage, write `STARTED`, and create worktree (from here never touch the main checkout):

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
# state JSON: { "state": "STARTED", "branch": null, "worktrees": {}, "jiraIssue": "<key|null>", "prUrl": null, "updatedBy": "/flow" }
flow-guard kickoff-worktree [-C <dir>] [--create-base] <project> <name> [<base>]
```

`<base>`: the bare branch name (no remote prefix: `feature/x`, never `origin/feature/x`) the change is cut from and lands on, when it is not origin/HEAD's (e.g. the Jira issue names a feature branch); it is recorded as the branch's `flowBase`, and the new `flow/<name>` branch never tracks it. A base missing on origin exits 2; pass `--create-base` only when the operator asked to create it from the default branch. `-C <dir>`: the change's project (as `flow state -C` resolves it; default `<project>`), so another repository's worktree joins the existing record and, with `<base>` omitted, is cut from the change's recorded base (an explicit `<base>` wins; a base its origin lacks exits 2). Exit 0 prints `worktree:` and `merge-base:`; non-zero stops.

**Resuming at `STARTED`:** say `resuming <name> at <point>` for the first missing item: worktree → kickoff worktree; `plan.md`/`tasks.md` → **2. Plan**; `flow record decisions -change <name>` → **3. Plan check**; else `skills/flow/implement.md`.

## 2. Plan

1. **Plan read-only**: explore the codebase with `explorer` subagents, draft the plan, write no files until the operator confirms, except the prompt file each dispatch's `pair-judge` reads (`<abs-worktree>/.flow/sdd/pair-judge/<key>.md`).
   - Use the **Glossary**'s (`core.md`) terms in `plan.md`/`tasks.md`; a term added or redefined gets a task that updates the glossary.
   - Dispatch `explorer` subagents (`core.md` **Dispatch envelope**; `Role: explorer`, `Key: explore-<n>`, `subagent_type: Explore`) for every codebase question.
   - **Design tree:** map the open decisions, each branching into those that hang off it. Look up facts (`explorer` dispatch for codebase facts); ask only for those no tool may reach (e.g. production state).
   - **Rounds:** ask every open decision whose prerequisites are settled (no cap per round), each with a recommended answer so "yes" accepts it; dependent ones wait for a later round.
     - Every planning question is plain text, never **AskUserQuestion**: put the whole round in one message and end the turn.
     - **Format:** questions first, numbered across the round. Each starts `❓ <n>.` then the question body in plain text: no separate title, no word limit, as many short paragraphs as needed to understand, without prior context, what is decided and why. The lettered options `a.`, `b.` … are part of the body, one per line, the recommended one first and marked `✅` (no other option carries an emoji); at most one `💡 Why:` line. Close with `👉 Reply "yes" for all recommended, or e.g. "2b, 7b".` "yes" accepts every `✅` option. Status lines (`✅ 🔄 🔍 ⏳ ⛔`) go after the questions.
   - Plans over ~15 tasks or 25 frames ask how to split (after the confirmation, file deferred slices as linked Stories `Split from <KEY>`).
   - After approval, record each answer in `plan.md`'s key decisions below `## Summary`, which is capped at 40 lines.
   - **Done** when no decision in the design tree is open and nothing is assumed; act only after the operator confirms the shared understanding.
   - That confirmation, given on a summary of the decisions, approves the plan. Write no `<changeRoot>` files before it.
2. After the confirmation, write directly to `<changeRoot>` (`<worktree>/.flow/changes/<name>/`, gitignored):
   - **`plan.md`:** concise Markdown, with a `## Summary` section at its top, written last, once the rest of `plan.md` and `tasks.md` are done (at most 40 lines, no `## ` heading inside: the task as asked, goal, approach, key decisions, risk areas — security, data, concurrency, UI); with `tasks.md` it is all the judges see (`plan-check`, `pair-judge`), so keep it current. Below it: verification (add `### Live check` if touching a running service/stored state, `### QA checklist` — a concise bullet list of user flows, edge cases, reload/back-stack, and connected screens to exercise in a real browser — whenever the project declares `## qa`, and `## Undrawn` if any user-visible element lacks a mockup).
   - **`tasks.md`:** column-0 `- [ ] <n>. <title>` (flat integer `<n>`), brief steps, nothing else; each task's steps name the exact files it creates or edits (repo-relative) and the existing tests its change will break (a schema, DTO or signature change breaks tests that build the old shape), so implementers do not rediscover paths. A task whose steps touch about 20 or more files, or span several unrelated layers or concerns, is split at natural seams into smaller tasks. A multi-repo change puts its tasks under `## <repo>` headings (`<repo>` = the main checkout's basename); every repo with a heading gets its worktree now, before **3. Plan check**: `flow-guard kickoff-worktree -C <main checkout of the change's project> [--create-base] <repo main checkout> <name>`; a task's steps name paths relative to that repo, with no `Repo:` lines and no absolute or `../` paths. A single-repo change has no headings. Cover each decided behaviour with a lasting test, named in its task (`skills/flow/lasting-tests.md`); user-visible/CLI/pipeline changes update `<project>/README.md`. No task compares a screen with a frame or fixes drift (implementers never render frames): visual verification does, so cite each such frame as `<mockups root>/<tag>/<frame id>.png` in `plan.md` or `tasks.md`, where `render-frames` finds it.
   - **UI & mockups:** non-empty `## Undrawn` blocks ending planning. With `design repo`, dispatch `designer` (`skills/flow/designer-brief.md` — `Role: designer`, `Key: designer-<k>`, pair from `flow-guard pair-judge designer <file>`); without one, resolve inline with the operator.

## 3. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.flow/sdd/decision.json
```

Exit 1/2 whose cause is in `plan.md`/`tasks.md` (e.g. `tasks-outside-repo-headings`, or a decision rejected for a task naming no paths): fix it as stderr says and re-run `plan-check`. Any other exit 1/2 stops with stderr. Last line of the report decides:
- **`PLAN-CHECK-CLEAN`** — proceed.
- **`PLAN-CHECK-FINDINGS <n>`** — triage inline: fix obvious defects that choose nothing in `plan.md`/`tasks.md`; ask the operator about every other finding, recording one they accept as `Accepted: <finding> — <why>` in `plan.md`. Re-run `plan-check` when the fixes change tasks, their order or their paths; otherwise continue.
- **`PLAN-CHECK-NOT-RUN`** — note on `**Plan check:**`, never as clean.

Before running the commands below (also on resume here), leave nothing open: ask about each finding still unresolved, and if any decision (including UI and designer frames) was made or changed after the confirmation, the operator confirms an updated summary.

```bash
flow record decision -change <name> -file <abs-worktree>/.flow/sdd/decision.json
flow change save -C <abs-worktree> <name> || echo 'warning: plan not saved to flowd'
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

The plan save keeps `tasks.md` in flowd so the dashboard still lists the tasks if the worktree loses it; a failed save only warns and the stage still ends.

## Handoff

End here so `/flow <name>` implements on a fresh context. The `core.md` **Handoff output** carries: a 2–4 line product summary, `**Decision:**` (tasks · panel · visual), the `plan.md` and plan-check report paths (with clean/fixed/accepted/not-run status) and any Jira note; `Next:` is `/flow <name>`.
