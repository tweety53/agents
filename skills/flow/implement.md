# Implement

You coordinate and edit no code yourself.

## 1. Prepare

```bash
flow stage begin -command '/flow' -stage flow.implement <name>
```

Read `plan.md`, `tasks.md` and `decision.json`. No tasks → back to `skills/flow/plan.md`. All ticked → **3**.

In each worktree run `flow-guard prepare-workspace --create <worktree>`. Record a worktree the state lacks with `flow state add-worktree <name> <abs-path> <merge-base-sha>`. Run `visual_verification.setup` in a `visual_verification.regression_checkout` worktree.

**Leftover task branches** (`git -C <worktree> branch --list '<name>-t*'`): integrate, in `tasks.md` order, each one that holds its `Task-Id:` commit and whose task is unticked; remove every other one with its worktree.

## 2. Tasks

Only you touch a repository worktree; each implementer works in its own. `<wt>` is the worktree of the task's repo.

**Schedule.** Run one fresh implementer per task, in `tasks.md` order. A task is ready when all its `depends` are ticked and none of its `paths` equals, contains or lies inside a path of a running task in the same repo. These run alone: a task missing from `decision.json`; one that only adds e2e specs, captures or baselines (first start the canonical worktree's stack, `stop.commands` then `run.commands`, and keep it up through **3**); and a redo. Once a redo is queued, dispatch nothing new until the running tasks are integrated and the redo is done.

**Dispatch** task `<id>`:

1. `git -C <wt> worktree add <wt>-t<id> -b <name>-t<id> HEAD`, run `worktree_setup.commands` there, each line on its own, if declared, then `flow-guard prepare-workspace --create <wt>-t<id>`.
2. Dispatch `Role: implementer`, `Key: task-<id>`, description `task-<id> Task <id>/<total> (<title>)`. The brief says to read `skills/flow/worker-brief.md` first (and after compaction), work in `<wt>-t<id>` with the printed variables exported, and implement task `<id>` from the canonical worktree's `plan.md` and `tasks.md`, since the task worktree has no copy. It forbids starting the stack and taking screenshots, unless the task only adds specs or captures. `REPORT FILE: <changeRoot>/task-report-<id>.md`.

**Integrate** finished tasks in `tasks.md` order:

1. No `Task-Id:` commit → a `Role: fixer`, `Key: recommit-<id>-<attempt>` commits the work in `<wt>-t<id>`.
2. `git -C <wt> merge --no-edit <name>-t<id>`. On a conflict, `merge --abort`, remove the task worktree and queue a redo: the same role and key, implementing the task again in a new `<wt>-t<id>` from the current tip.
3. Once `git -C <wt> merge-base --is-ancestor <sha> HEAD` holds, tick it: `flow tasks tick -C <canonical-wt> <name> <id>`. A failed tick stops the run.
4. Remove the worktree (`git -C <wt> worktree remove --force <wt>-t<id>`), its branch (`git -C <wt> branch -D <name>-t<id>`) and its workspace (`workspace_isolation.remove`, if declared). Report a failed removal and go on.

When the remaining tasks need a redesign, edit `plan.md` and `tasks.md` in one pass. Never stop, ask, or close the stage while a subagent runs. If one dies, do not retry it: its dispatch row stays open and is closed in verify; stop and print `/flow <name>`.

## 3. Checks before review

Per worktree:

```bash
vars=$(flow-guard prepare-workspace <worktree>) && env $(printf '%s' "$vars") flow-guard run-verify-list <worktree> lint,test <name>
```

Handle failures as **Failing checks** in `skills/flow/verify.md` says, but fix them here with `Role: fixer`, `Key: test-fix-<n>`, trailer `Flow-Key: test-fix-<n>`, and re-run only what failed. Once lint and test pass in every worktree, do **Visual row** and then **Visual** from the same file, still inside `flow.implement` and without a late review, since the panel follows. Never open the panel on a red branch.

Push each worktree (`git -C <worktree> push origin flow/<name>`; a failure stops), also before you stop early. Then:

```bash
flow stage end -command '/flow' -stage flow.implement -outcome completed <name>
```

Continue with `skills/flow/review-panel.md`.
