# Implement (SDD + TDD)

Loaded from `plan.md` on a planned `STARTED` run. Parent orchestrates directly and edits no code itself. Never invoke `finishing-a-development-branch`; integration is `skills/flow/land.md`.

## 1. Load & validate

```bash
flow stage begin -command '/flow' -stage flow.implement <name>
```

Resolve worktrees (`core.md`), find the canonical one holding `<changeRoot>/tasks.md` (none → stop). Read `plan.md`, `tasks.md`, and `<abs-worktree>/.flow/sdd/decision.json`. Count `- [ ]`/`- [x]` tasks: zero tasks → resume `plan.md`; all checked → `flow stage end … -outcome completed <name>` and go to `skills/flow/review-panel.md`. On any stop, end stage `-outcome stopped -reason "<why>"`.

## 2. Prepare workspace

Resume `<project>-worktrees/<name>`, record `flow state add-worktree <name> <abs-path> <merge-base-sha>` (fix runs add only missing entries), and run `flow-guard prepare-workspace --create <worktree>` (export printed lines). Run `## visual verification`'s `setup` in any `regression checkout` worktree. If both `design repo` and `mockups` are declared, run `flow-guard render-frames <worktree> <changeRoot>/plan.md <changeRoot>/tasks.md` (fix non-zero exit first).

**Resume task worktrees:** for each repository worktree, list `git -C <worktree> branch --list '<name>-t*'`. A task branch whose task is unticked and that holds its `Task-Id:` commit is merged, checked and ticked as in §3 (in `tasks.md` order); every other one (ticked, or no commit) is removed as in §3. Then continue in §3.

Load `skills/flow/visual-verify.md` only for §4's visual step (`check` exits 1 and visual verification is not skipped) or when a task adds/changes a capture spec.

## 3. Execute tasks

**Only you touch a repository worktree; each implementer works in its own task worktree.** Never report a stage boundary or ask the operator with a child in flight; a dead agent is ended `aborted` by the hook (print `/flow <name>`, don't retry).

Before the first task that only adds e2e specs/captures/baselines, start the canonical worktree's stack once (`## stop` if declared, then `## run`; keep up through §4's visual step).

**Scheduling.** One fresh implementer per task, at most 3 in flight. A task's repository is the `## <repo>` heading it sits under in `plan.md`/`tasks.md` (none → the one repository); `<wt>` below is that repository's worktree. A task is ready when it is unticked, every id in its `decision.json` `depends` is ticked, and none of its `paths` equals, contains or lies inside a path of an in-flight task of the same repository. Three kinds run alone (nothing else in flight): a task `decision.json` `tasks` does not list, a task that only adds e2e specs/captures/baselines (it uses the canonical worktree's stack), and a redo. Once a redo is queued, nothing new is dispatched: in-flight tasks finish and integrate, then the redo runs. Otherwise dispatch ready tasks in `tasks.md` order while fewer than 3 are in flight, the rest waiting in that order and re-checked each time one finishes.

**Dispatch** task `<id>`:
- Create its worktree from `<wt>`'s tip: `git -C <wt> worktree add <wt>-t<id> -b <name>-t<id> HEAD`. Warm it: run `## worktree setup` if declared, and symlink read-only dependency dirs present in `<wt>` but missing in the copy (`node_modules` at root and subpackages, `.venv`/`venv`; never writable build dirs). Then `flow-guard prepare-workspace --create <wt>-t<id>` and put the printed lines in the brief.
- Dispatch it with `description: Task <id>/<total> (…)`, using `core.md`'s **Dispatch envelope**: `Role: implementer`, `Key: task-<id>`, baseline pointer. Tell it to read `<skill-dir>/worker-brief.md` first (and after compaction), work in `<wt>-t<id>` with those variables exported, implement task `<id> of <total>` from `<changeRoot>/plan.md` and `<changeRoot>/tasks.md` (absolute paths in the canonical worktree; the task worktree has no `.flow/changes/`), and write its report to `<canonical-wt>/.flow/sdd/task-report-<id>.md`. Tell it not to start the stack or capture screenshots; visual verification runs once after all tasks (§4).

**Integrate** finished tasks in `tasks.md` order: a finished task waits until every earlier dispatched task is integrated. For each:
1. Its `Task-Id:` commit missing → fresh `Role: fixer`, `Key: recommit-<id>-<attempt>`, to commit the task's work in `<wt>-t<id>` (dispatching continues); re-check.
2. `git -C <wt> merge --no-edit <name>-t<id>`. A conflict means the plan's `paths` were wrong: `git -C <wt> merge --abort`, remove the task worktree (step 4), and queue a redo: fresh `Role: fixer`, `Key: recommit-<id>-<attempt>`, re-implementing the task in a new `<wt>-t<id>` from the current tip, run alone as **Scheduling** says.
3. Check the commit is an ancestor of HEAD (`git -C <wt> merge-base --is-ancestor <sha> HEAD`), then tick it (`flow tasks tick -C <canonical-wt> <name> <id>`; failed tick stops) and confirm `grep -n '^- \[ \]' <changeRoot>/tasks.md` no longer prints it.
4. Remove its worktree: `git -C <wt> worktree remove --force <wt>-t<id>`, `git -C <wt> branch -D <name>-t<id>`, and the `## workspace isolation` `remove` command for its `WORKSPACE_ID` if declared. A failed removal is reported and does not stop the run; landing's cleanup removes leftovers.

Pivots redesigning remaining tasks resolve under **Auto-resolution** and edit `plan.md`/`tasks.md` in one pass. On `BLOCKED`: resolve under **Auto-resolution** and continue; pause and report only for a guard refusal, production, or anything outside the change.

## 4. Pre-panel verify, push & close

Once all tasks are ticked, run for each resolved worktree:

```bash
flow-guard run-verify-list <worktree> lint,test <name> [<canonical-worktree>]
```

Check the canonical worktree first. Its run records a passing visual row (`## visual verification`'s `verify` row) when it exits 0 on specs its `specs` row mapped (not the smoke fallback, not `-full`): `<root> <HEAD> <base>` of the one sibling the specs were filled from, read before the specs were mapped, followed by the row directory (the canonical worktree, or its `regression checkout` worktree) and its HEAD, unmoved after the row, with both trees clean (untracked files included) before and after the row; every canonical visual tail first removes the previous record, and a record that cannot be removed fails the list. A sibling prints `- visual verify — not run here` and skips its own row only when that record names exactly its own path, HEAD and base, its tree is clean, and the row directory is still clean at the recorded HEAD; with no record, an unreadable one, or any difference it runs its own row, so a sibling checked before the canonical worktree costs a second visual run, never a dropped one. A failed record write fails the list. Re-run the canonical worktree after a fix lands in a sibling it covers.

Handle failures per **Failing checks** (`skills/flow/verify.md`, fixing defects with `Role: fixer`, `Key: test-fix-<n>`, `--trailer "Flow-Key: test-fix-<n>"`); re-run only what failed. Never open a panel on a red branch.

If `flow-guard visual-verdict -change <name> <worktree> check` exits 1 and `decision.json` does not set `visual.verify: skipped`, run `skills/flow/visual-verify.md`'s loop (fix loop included) on the canonical worktree now, inside `flow.implement`: no `flow.verify` stage, no late review (the panel follows), and re-run `check` until it exits 0. Exit 2: follow the guard's message as `skills/flow/verify.md` says; never treat it as a pass.

Push before closing or stopping (`git -C <worktree> push origin flow/<name>` — failure stops), then:

```bash
flow stage end -command '/flow' -stage flow.implement -outcome completed <name>
```

Continue into `skills/flow/review-panel.md`.
