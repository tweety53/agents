# Implement

You coordinate and edit no code yourself.

## 1. Prepare

```bash
flow stage begin -command '/flow' -stage flow.implement <name>
```

Read `plan.md`, `tasks.md` and `decision.json`. No tasks → back to `skills/flow/plan.md`. All ticked → **3**.

In each worktree run `flow-guard prepare-workspace --create <worktree>`. Record a worktree the state lacks with `flow state add-worktree <name> <abs-path> <merge-base-sha>`. Run `visual_verification.setup` in a `visual_verification.regression_checkout` worktree.

**Leftover task branches** (`git -C <worktree> branch --list '<name>-t*'`): in `tasks.md` order, integrate each one that holds its `Task-Id:` commit and whose task is unticked, as **Integrate** says; remove every other one with `flow task clean -C <worktree> <name> t<id>`.

## 2. Tasks

Only you touch a repository worktree; each implementer works in its own. `<wt>` is the worktree of the task's repo.

**Schedule.** Run one fresh implementer per task, in `tasks.md` order. A task is ready when all its `depends` are ticked and none of its `paths` equals, contains or lies inside a path of a running task in the same repo. Ready tasks run in parallel, except that a task runs alone when `decision.json` marks it `serial`, when it is a redo, or when `decision.json` lacks the task or its `serial` flag. Before a task that needs the stack (one that only adds e2e specs, captures or baselines included), start the canonical worktree's stack, `stop.commands` then `run.commands`, and keep it up through **3**. Once a redo is queued, dispatch nothing new until the running tasks are integrated and the redo is done.

**Dispatch** task `<id>`:

1. `flow task checkout -C <wt> <name> t<id>` creates `<wt>-t<id>` from the current tip, sets it up and prints its variables.
2. Dispatch `Role: implementer`, `Key: task-<id>`, description `task-<id> Task <id>/<total> (<title>)`. The brief says to read `skills/flow/worker-brief.md` first (and after compaction), work in `<wt>-t<id>` with the printed variables exported, and implement task `<id>` from the canonical worktree's `plan.md` and `tasks.md`, since the task worktree has no copy. It forbids starting the stack and taking screenshots, unless the task only adds specs or captures. `REPORT FILE: <changeRoot>/task-report-<id>.md`.

**Integrate** finished tasks one at a time, in `tasks.md` order: `flow task merge -C <wt> <name> t<id>` merges the branch, ticks the task and removes its worktree, branch and workspace. By exit code:

- **0**: done.
- **1**: a step failed; fix what it printed and run it again. If the task is ticked and only a removal keeps failing, report it and go on. Otherwise stop the run.
- **3**: no `Task-Id:` commit or a dirty task worktree. A `Role: fixer`, `Key: recommit-<id>-<attempt>` commits the work in `<wt>-t<id>`; then merge again.
- **4**: conflict; the merge is undone and the task worktree and branch are gone. Queue a redo: the same role and key, implementing the task again from a new checkout at the current tip.

When the remaining tasks need a redesign, edit `plan.md` and `tasks.md` in one pass. Never stop, ask, or close the stage while a subagent runs. If one dies, do not retry it: its dispatch row stays open, for `integrate-change prepare` to end as `aborted`; stop and print `/flow <name>`.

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
