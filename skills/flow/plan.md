# Plan

## 1. Kickoff

- **Issue:** the Jira key from the arguments, else ask once; it is optional. A Jira failure never blocks: report `⚠ Jira: skipped — <reason>`.
- **Base:** `--base`, else the issue description's first line `Base: <branch>`, else ask, before anything else in planning. It is a bare branch name; the change is cut from it and lands on it in every repo.
- **Name:** `<lowercased-key>-<slug>`, or `<slug>` without a key (`[a-z0-9-]+`, at most 48 characters). Resume an existing `<lowercased-key>-*` change; ask if there are several.

Move the issue to In Progress, mark the stage, write the state, and create the worktree:

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
# state JSON: { "state": "STARTED", "branch": null, "worktrees": {}, "jiraIssue": "<key|null>", "prUrl": null, "updatedBy": "/flow" }
flow-guard kickoff-worktree <project> <name> <base>
```

Add `--create-base` only when the operator asked for a new base branch. For a second repo, pass `-C <main checkout of the change's project>` and that repo as `<project>`. From here on, never touch a main checkout.

**Resuming:** say `resuming <name> at <point>`, the first thing missing: the worktree → kickoff; `plan.md` → `flow change file -C <abs-worktree> <name> plan.md` (write it only on exit 0), else **2**; `tasks.md` → **2**; `flow record decisions -change <name>` → **3**; nothing → `skills/flow/implement.md`. Before resuming at **2** or **3**, or planning again after the gate, begin `flow.plan` unless it is open.

## 2. Plan

Until the operator confirms a summary of the decisions, write nothing but dispatch prompts. That confirmation approves the plan.

- **Look up facts, ask for decisions.** Dispatch `Role: explorer`, `Key: explore-<n>` for codebase questions. Ask the operator only for decisions, and for facts no tool may reach.
- **Ask in rounds.** Each round holds every open decision whose prerequisites are settled; the ones that depend on them wait for the next.
- **Format:** one plain-text message, never **AskUserQuestion**: numbered questions that make sense without prior context, each with lettered options, the recommended one first and marked ✅. Close with `👉 Reply "yes" for all recommended, or e.g. "2b, 7b".`
- **Split:** for more than about 15 tasks or 25 frames, ask how to split; once confirmed, file the deferred parts as linked Stories, `Split from <KEY>`.
- **Done** when no decision is open and nothing is assumed.

Then write to `<changeRoot>`:

- **`plan.md`** holds the plan, and the judges read it whole with `tasks.md`, so keep it current:
  - the task as asked and the approach;
  - the approved decisions with the operator's answers;
  - risks: security, data, concurrency, UI;
  - verification, with `### Live check` when the change touches a running service or stored state;
  - `### QA checklist` when the project declares `qa`: user flows, edge cases, reload and back, connected screens;
  - `## Undrawn` for every user-visible element without a mockup;
  - each mockup frame, cited as `<mockups root>/<tag>/<frame id>.png`.
- **`tasks.md`** holds `- [ ] <n>. <title>` at column 0 with brief steps. Each task names the exact files it edits and the existing tests it will break, and covers decided behaviour with tests. Split a task at about 20 files, or when it spans unrelated layers. User-visible, CLI and pipeline changes update the README; a new or redefined term updates the glossary. No task compares a screen with a frame; visual verification does.
- **Several repos:** one `## <repo>` heading per repo (the main checkout's basename) with paths relative to it, and a kickoff worktree for each before **3**.

`## Undrawn` must be empty before planning ends: with a `visual_verification.design_repo`, dispatch `Role: designer`, `Key: designer-<k>` (`skills/flow/designer-brief.md`); without one, settle each item with the operator.

## 3. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <changeRoot>/decision.json
```

If it exits 2 over a defect in `plan.md` or `tasks.md`, fix that and re-run; on any other cause, an unusable answer included, stop and report the printed cause. Otherwise the report's last line decides:

- `PLAN-CHECK-CLEAN`: go on.
- `PLAN-CHECK-FINDINGS <n>`: fix the defects that involve no choice; ask about the rest, and record an accepted one in `plan.md` as `Accepted: <finding> — <why>`. Re-run when tasks, their order or their paths changed.

Once no finding is unresolved and the operator has confirmed every decision made or changed since the first confirmation, run (also when resuming here):

```bash
flow record decision -change <name> -file <changeRoot>/decision.json
flow change save -C <abs-worktree> <name> || echo 'warning: plan not saved to flowd'
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

End with the **Handoff**, so that `/flow <name>` implements in a fresh context. Add `**Decision:**` (tasks, panel, visual) and the plan-check result with its report path.
