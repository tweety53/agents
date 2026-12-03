# Implement (SDD + TDD)

Loaded once planning artifacts exist (from `plan.md` on a planned `STARTED` run). Never invoke
`finishing-a-development-branch`; integration is `skills/flow/land.md`.

| Step | Action | Next |
|---|---|---|
| 1 | Begin `flow.implement`, validate, count tasks | tasks left → 2; all checked → `review-panel.md`; stop → handoff |
| 2 | Resume and record worktree, render frames if configured | 3 |
| 3 | `visual-verify.md` on a `ui paths` match | 4 |
| 4 | Dispatch next group's implementer, wait for notification | 5 |
| 5 | Close returned group: check each task's commit, `flow tasks tick` | groups left → 4; else 6 |
| 6 | Run lint/test lists, push worktree, `flow stage end` | `skills/flow/review-panel.md` |

## The parent orchestrates directly

The parent runs sections **1**, **2**, **4**, `review-panel.md` and `verify.md` directly and edits
no code itself. Read `<abs-worktree>/.superpowers/sdd/decision.json` for `panel` and `groups`.
Every dispatch is a fresh one-shot subagent given file paths, never context, carrying `Role: <id>`,
the baseline pointer, and the pair `flow-guard pair-judge <role> <digest>`
picks. Implementer `description`: `Task 3/22 (port guard)` or `Tasks 3+4+7/22 (port guards)`; other
dispatches use their key and a few words. Never report a stage boundary or ask the operator with a
child in flight. A dead agent is ended `aborted` by the hook and not retried: print `/flow <name>`.

## 1. Load context and validate the plan

```bash
flow stage begin -C <main-checkout> -command /flow -stage flow.implement <name>
(cd <canonical-worktree> && spectre validate <name>)
(cd <canonical-worktree> && spectre list --json)       # this change's done and total
```

Resolve worktrees (**Change record and worktrees**, `skills/flow-contracts/core.md`), dropping paths
absent on disk; the canonical worktree holds `tasks.md` (none → stop). Repair exit-1 `spectre validate`
findings and re-validate; any other non-zero exit stops. No tasks → resume `plan.md`; all checked →
end `flow.implement` `completed` and continue into `review-panel.md`. A stop ends the stage
`-outcome stopped -reason "<why>"`.

Read `<changeRoot>/proposal.md`, `tasks.md` and `design.md` (when present).

## 2. Isolate the workspace

Resume `<project>-worktrees/<name>` and record its path and merge base:

```bash
flow state add-worktree <name> <abs-path> <merge-base-sha>
flow-guard prepare-workspace <worktree>   # export KEY=value lines if ## workspace isolation is declared
flow-guard workspace create <worktree>    # create per-worktree storage/resources when declared
```

A fix run with a non-empty `worktrees` map uses it and adds only missing entries. A worktree with no
commit is still recorded (HEAD = merge base). A `regression checkout` worktree runs `## visual
verification`'s `setup` command from its root.

If `.flow/project.md` declares both `design repo` and `mockups`, render cited frames before the
first dispatch (fix any non-zero exit before dispatching):

```bash
flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md
```

## 3. Visual work

Load `skills/flow/visual-verify.md` only when `flow-guard check-visual-trigger <worktree>` matches the
plan's `**Files:**` or diff, or a task adds/changes a capture spec.

## 4. Execute (SDD + TDD)

**At most one mutator per worktree at a time** (reviewers read an immutable range in parallel).

Dispatch one implementer per group in `decision.json`'s `groups` order, one group at a time, on
`flow-guard pair-judge implementer <digest>`:

```text
Role: implementer
Key: task-<ids>-implementer
<baseline pointer>
Read <skill-dir>/worker-brief.md in full first, and again after any compaction.
Worktree: <abs-worktree>
Plan: <changeRoot>/proposal.md <changeRoot>/design.md <changeRoot>/tasks.md
Tasks: <group's task ids in plan order> of <plan's task count>
REPORT FILE: <abs-worktree>/.superpowers/sdd/implementer-report-<k>.md
```

A fixer uses `Role: fixer` with its own `Key:`, adding before `REPORT FILE`:

```text
FIX INPUT: <report paths and finding refs, refusal lines, or failing block>
LEDGER: <fix ledger lines, or none>
```

### Group boundary

When a group finishes, read its summary head, then in one Bash call check each task's commit (newest
since `<merge-base>` with `Task-Id:`) on HEAD and tick it:

```bash
git -C <worktree> merge-base --is-ancestor <task-sha> HEAD   # per task
flow tasks tick -C <canonical-worktree> <name> <task-id>     # per task
```

A missing commit is re-committed by a fresh fixer (`Role: fixer`, `Key: task-<n>-implementer-recommit-<k>`),
nothing ticked, then re-checked. A failed tick stops the run. Launch the next group with
`run_in_background: true` and wait for its completion notification.

A pivot that redesigns remaining tasks stops the task, resolves under **Auto-resolution**, edits
`proposal.md`/`design.md`/`tasks.md` in one pass, and re-runs `spectre validate`. On `BLOCKED`:
pause and report, never guess; a question with one recommended option is taken under
**Auto-resolution**.

### Lint and test lists before the panel

Once the last task is ticked, run for each worktree in the resolved set:

```bash
flow-guard run-verify-list <worktree> lint
flow-guard run-verify-list <worktree> test
```

Read only the `VERDICT:` block: `PASS` proceeds; `defect` goes to a fresh fixer (`Role: fixer`,
`Key: full-suite-fix-<n>`, `--trailer "Flow-Key: full-suite-fix-<n>"`); `undecided` goes first to a
triage agent:

```text
Role: general
Key: triage-<n>
<baseline pointer>
Failing: <failing: line>
Output: <full output: path>
```

Triage output:

```text
verdict: defect | environment
reason: <one line>
```

After a fix, re-run only what failed, then the list once. No panel round runs on a red branch.

### Push and close stage

Before `flow stage end` (and before any stop/handoff in this stage), push `git -C <worktree> push
origin spectre/<name>` (failed push stops the run), then:

```bash
flow stage end -command '/flow' -stage flow.implement -outcome completed <name>
```

Continue into `skills/flow/review-panel.md`.

### One stack for verification tasks

Before the first task whose `**Files:**` only add end-to-end specs, fidelity captures or baselines,
start the canonical worktree's stack once (`## stop` if declared, then `## run`); failed start stops. Keep it up for `flow.verify`.
