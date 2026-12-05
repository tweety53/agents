# Implement (SDD + TDD)

Loaded from `plan.md` on a planned `STARTED` run. Parent orchestrates directly and edits no code itself. Never invoke `finishing-a-development-branch`; integration is `skills/flow/land.md`.

## 1. Load & validate

```bash
flow stage begin -command '/flow' -stage flow.implement <name>
```

Resolve worktrees (`core.md`), find the canonical one holding `<changeRoot>/tasks.md` (none → stop). Read `plan.md`, `tasks.md`, and `<abs-worktree>/.flow/sdd/decision.json`. Count `- [ ]`/`- [x]` tasks: zero tasks → resume `plan.md`; all checked → `flow stage end … -outcome completed <name>` and go to `skills/flow/review-panel.md`. On any stop, end stage `-outcome stopped -reason "<why>"`.

## 2. Prepare workspace

Resume `<project>-worktrees/<name>`, record `flow state add-worktree <name> <abs-path> <merge-base-sha>` (fix runs add only missing entries), and run `flow-guard prepare-workspace --create <worktree>` (export printed lines). Run `## visual verification`'s `setup` in any `regression checkout` worktree. If both `design repo` and `mockups` are declared, run `flow-guard render-frames <worktree> <changeRoot>/plan.md <changeRoot>/tasks.md` (fix non-zero exit first).

Load `skills/flow/visual-verify.md` only if `flow-guard visual-verdict -change <name> <worktree> check` exits 1, `decision.json` requires visual verification, or a task adds/changes a capture spec.

## 3. Execute groups

**At most one mutator per worktree at a time.** Never report a stage boundary or ask the operator with a child in flight; a dead agent is ended `aborted` by the hook (print `/flow <name>`, don't retry).

Before the first task that only adds e2e specs/captures/baselines, start the canonical worktree's stack once (`## stop` if declared, then `## run`; keep up for `flow.verify`).

Dispatch one fresh implementer per group in `decision.json`'s `groups` order (background, `description: Task 3/22 (…)` or `Tasks 3+4/22 (…)`), using `core.md`'s **Dispatch envelope**:
- `Role: implementer`, `Key: task-<ids>`, baseline pointer
- Tell it to read `<skill-dir>/worker-brief.md` first (and after compaction), work in `<abs-worktree>`, implement `<group's task ids> of <total>` from `plan.md`/`tasks.md`, tick change `<name>` in `<canonical-wt>`, and write its report to `<abs-worktree>/.flow/sdd/task-report-<k>.md`.

When a group finishes, check each task's `Task-Id:` commit is an ancestor of HEAD (`git -C <wt> merge-base --is-ancestor <sha> HEAD`). Missing commit → untick that task if ticked, then fresh `Role: fixer` (`Key: recommit-<n>-<k>`) to re-commit, re-check. Then run `grep -n '^- \[ \]' <changeRoot>/tasks.md` and tick each of the group's tasks it still prints whose commit checked out (`flow tasks tick -C <canonical-wt> <name> <id>`); failed tick stops. Report a task ticked only once the grep no longer prints it.

Pivots redesigning remaining tasks resolve under **Auto-resolution** and edit `plan.md`/`tasks.md` in one pass. On `BLOCKED`: take a recommended option under **Auto-resolution**, else pause and report.

## 4. Pre-panel verify, push & close

Once all tasks are ticked, run for each resolved worktree:

```bash
flow-guard run-verify-list <worktree> lint,test <name> [<canonical-worktree>]
```

Handle failures per **Failing checks** (`skills/flow/verify.md`, fixing defects with `Role: fixer`, `Key: test-fix-<n>`, `--trailer "Flow-Key: test-fix-<n>"`); re-run only what failed. Never open a panel on a red branch.

Push before closing or stopping (`git -C <worktree> push origin flow/<name>` — failure stops), then:

```bash
flow stage end -command '/flow' -stage flow.implement -outcome completed <name>
```

Continue into `skills/flow/review-panel.md`.
