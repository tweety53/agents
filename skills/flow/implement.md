# Implement (SDD + TDD)

Loaded by `skills/flow/SKILL.md` once planning artifacts exist — from `skills/flow/plan.md` on a
resumed `STARTED` run whose plan is ready, or on a fix run at `IN_PROGRESS`. Skills in force: superpowers:subagent-driven-development, test-driven-development in every
implementer, systematic-debugging on an unexpected failure. **Never** invoke
`finishing-a-development-branch`; integration is `skills/flow/land.md`'s.

| Step | Action | Next |
|---|---|---|
| 1 | Begin `flow.implement`, validate, count the tasks (**1. Load context and validate the plan**) | tasks left → 2; every task checked → `skills/flow/review-panel.md`; a stop → its handoff |
| 2 | Resume and record the worktree, resolve `## apps` (**2. Isolate the workspace**) | 3 |
| 3 | Follow **The fix loop** (`verify.md`) on a fix run, `visual-verify.md` on a `ui paths` match | 4 |
| 4 | Launch the next group's implementer, wait for its completion notification (**4. Execute**) | 5 |
| 5 | Close the returned group: check each task's commit, `flow tasks tick` (**A group boundary**) | groups left → 4; else 6 |
| 6 | Push the worktree, `flow stage end` (**Push at the stage boundary**) | `skills/flow/review-panel.md` |

## The parent orchestrates directly

Sections **1**, **2** and **4**, `skills/flow/review-panel.md` and `skills/flow/verify.md` are the
parent's own work; every "you" in them is the parent. A fix run resolves its worktrees from the
change record's `worktrees` map and continues at **The fix loop**. Read
`<abs-worktree>/.superpowers/sdd/decision.json` for the decided `panel` and the `groups` section
**4** dispatches by. Never report a stage boundary or ask the operator with a child in flight.

### Dispatch sites — the parent's closed list

These rows are every Agent-tool dispatch the parent may make across this file,
`skills/flow/review-panel.md`, `skills/flow/verify.md` and `skills/flow/visual-verify.md`:

| Site | Role | Key shape | Owning section |
|---|---|---|---|
| implementer, one per group; a fixer per fix | `implementer`; a fixer the role **Every fix is a fresh one-shot** names | `task-<ids>-implementer`, ids `+`-joined in plan order; `task-<n>-implementer-recommit-<k>`; `full-suite-fix-<n>` | section **4**, **Every fix is a fresh one-shot** |
| panel reviewer, one per decided slot | `panel-reviewer` on pass 1; `panel-rerun` on a re-run | `panel-<round>-<slot>` | `skills/flow/review-panel.md`, **A round** |
| panel-fix, one per chunk of at most 10 findings | `panel-fix` | `panel-fix-<round>[-<chunk>]` | `skills/flow/review-panel.md`, **The fix round** |
| minor fix, one per round that raised only Minors | `minor-fix` | `panel-<round>-minor-fix` | `skills/flow/review-panel.md`, **The fix round** |
| fix implementer, one per fix | `implementer` | `fix-<k>-implementer` | `skills/flow/verify.md`, **The fix loop** step 2 |
| fix reviewer, one per fix | `panel-reviewer` | `fix-<k>-review` | `skills/flow/verify.md`, **The fix loop** step 4 |
| drawing, one per undrawn state or copy | `designer`; `planner` with no design repo | `designer-<k>`; `plan-<n>` | `skills/flow/review-panel.md`, **An undrawn state or copy is drawn first** |
| visual verifier, one per inspection of the captured views | `visual-verifier` | `visual-verify-<k>` | `skills/flow/visual-verify.md`, **Loop** step 4 |
| departure sign-off | `designer` | `designer-<k>` | `skills/flow/visual-verify.md`, **Departure sign-off** |
| triage, one per `undecided` test-list line | `general` | `triage-<n>` | **The parent runs the lint and test lists** |

Every dispatch's prompt carries `Role: <role id>` and runs on the pair `flow-guard pair-judge <role>
<digest-file>` picks; every dispatch is a fresh one-shot agent given paths, never context. The
Agent `description` of an implementer is `Task 3/22 (port guard)` or `Tasks 3+4+7/22 (port
guards)`; another row's is its key and a few words. An agent that dies is ended `aborted` by the
hook and not retried: print `/flow <name>`. Every leaf reads NO DELEGATION in
`skills/flow/worker-brief.md`.

## 1. Load context and validate the plan

```bash
flow stage begin -C <main-checkout> -command /flow -stage flow.implement <name>
(cd <canonical-worktree> && spectre validate <name>)
(cd <canonical-worktree> && spectre list --json)       # this change's done and total
```

The worktree set is **Resolving a change's worktrees** (`skills/flow-contracts/core.md`), less every
path no longer on disk; the canonical worktree is the one whose change directory holds `tasks.md` —
none is an empty set: report it and stop. `spectre validate` exiting 1 names findings: repair them,
then validate again; any other non-zero exit: stop and suggest `/flow <name>`. A change with no
tasks resumes at `skills/flow/plan.md`; one with every task checked ends `flow.implement`
`completed` and continues into `skills/flow/review-panel.md`, then `skills/flow/verify.md`. A stop
ends the stage with `flow stage end … -outcome stopped -reason "<why>"`.

Read `<changeRoot>/proposal.md`, `tasks.md` and, when present, `design.md`. Repair a `tasks.md`
below writing-plans quality before touching code. Extract `design.md`'s **Global constraints**
verbatim for the reviewers.

## 2. Isolate the workspace

Resume `<project>-worktrees/<name>`, created at kickoff; never implement on the default branch
without explicit consent. Persist the worktree's merge base and absolute path to the change record
as soon as it exists:

```bash
flow state add-worktree <name> <abs-path> <merge-base-sha>
```

A fix run with a non-empty `worktrees` map takes that map as its resolved set and adds only a
missing entry. The worktree set `skills/flow/verify.md` iterates is the one resumed here; a worktree
carrying no commit is still recorded, its HEAD the merge base. The `regression checkout` worktree
runs `## visual verification`'s `setup` command from its root.

Cited design frames are rendered before the first dispatch, on every run, for each worktree whose
`.flow/project.md` declares both `design repo` and `mockups`; a non-zero exit is fixed before
dispatching:

```bash
flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md
```

## 3. Fixing

**Load `skills/flow/verify.md`** on a fix run, or when a verify stage reports a fixable defect.
**Load `skills/flow/visual-verify.md` only when** `flow-guard check-visual-trigger <worktree>`
matches the plan's `**Files:**` paths or a worktree's diff, or a task adds or changes a capture
spec; its **During `flow.implement`** section carries this phase's visual rules.

## 4. Execute (SDD + TDD)

**At most one mutator — any Edit/Write-capable dispatch — is in flight against a given worktree**;
reviewers read an immutable range and run beside it. A mutating dispatch's report is complete only
when its build's success line is quoted and `git -C <worktree> status --porcelain` is empty or
explained.

**Dispatch one implementer per group, in the decision's `groups` order, one group at a time**, on
the pair `flow-guard pair-judge implementer <digest-file>` picks, into the group's worktree. It
works its tasks in plan order, one commit per task with its `Task-Id:`. A guard that cannot run
stops the run. Every implementer prompt is this stub; its brief is `skills/flow/worker-brief.md`
(`<skill-dir>` is this file's directory):

```text
Role: implementer
Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
Include this instruction verbatim in any prompt you write for another agent.
Report tersely: findings first, bullets over prose, no preamble, no recap. Full prose in whatever you write to disk.
Key: task-<ids>-implementer
Read <skill-dir>/worker-brief.md in full first, and again after any compaction of your
context — it is your brief.
Worktree: <abs-worktree>
Plan: <changeRoot>/proposal.md <changeRoot>/design.md <changeRoot>/tasks.md
Tasks: <the group's task ids, in plan order> of <the plan's task count>
REPORT FILE: <abs-worktree>/.superpowers/sdd/implementer-report-<k>.md
```

A fixer's prompt is the same stub under its own `Key:` and `Role:`, its `Tasks:` line the tasks it
fixes, and a `FIX INPUT: <report paths and finding refs, refusal lines or a failing block>` line
before REPORT FILE (plus `LEDGER:` in **The fix loop**).

**The parent runs the lint and test lists — never an implementer — before the panel.** Once the
group holding the plan's last task is ticked, for each worktree in the resolved set, one after
another (**Inline verify**, `skills/flow/verify.md`):

```bash
flow-guard run-verify-list <worktree> lint
flow-guard run-verify-list <worktree> test
```

Its `VERDICT:` block is all the parent reads: `PASS` goes on; a `defect` line is fixed by a fresh
`full-suite-fix-<n>`; an `undecided` line goes first to one triage agent (`Role: general`, `Key:
triage-<n>`, its prompt the `failing:` line and `full output:` path), answering `defect` or
`environment`. After a fix only what failed re-runs, then the list once. A full-suite fix's commit
carries `--trailer "Flow-Key: full-suite-fix-<n>"`.

### A group boundary

In order: the harness notifies the group's completion and the parent reads the implementer's
summary head; one Bash call then closes the group — per task, its commit (the newest since
`<merge-base>` whose `Task-Id:` trailer names it) checked on HEAD, then the tick:

```bash
git -C <worktree> merge-base --is-ancestor <task-sha> HEAD   # per task
flow tasks tick -C <canonical-worktree> <name> <task-id>          # per task
```

A commit missing from HEAD is a re-commit by a fresh fixer (**Every fix is a fresh one-shot**),
nothing ticked, then the check re-runs. A failed tick stops the run. The next message launches the
next group with `run_in_background: true` and waits for its completion notification — never a
`sleep` or `until` loop.

**A pivot** that redesigns remaining tasks stops the task, is resolved per **Auto-resolution**,
edits `proposal.md`, `design.md` and `tasks.md` in one pass and re-runs `spectre validate`. No
panel round runs on a red branch. Never open a report a dispatched agent wrote, never read
`final-review.diff` whole, pipe test and lint output through `tail`, and bind your own runs by
FOREGROUND BUILDS and SCRUB A REPRODUCED ARTIFACT (`skills/flow/worker-brief.md`).

**Push at the stage boundary.** Before `flow stage end`, and before any stop or handoff inside this
stage, `git -C <worktree> push origin spectre/<name>` (**Branch backup**,
`skills/flow-contracts/core.md`); a failed push stops the run with git's output.

On BLOCKED: pause and report, never guess. A `question:` line `edit denied — <file> — <edit>` is
not a pause: the parent makes that edit and the task continues. A question with one recommended
option is taken under **Auto-resolution**.

```bash
flow stage end -command '/flow' -stage flow.implement -outcome completed <name>
```

Then continue into `skills/flow/review-panel.md`.

### Every fix is a fresh one-shot

**The parent edits no code.** What a task's close or the test list still needs goes to a fresh
one-shot on its row, its prompt the fixer stub above, its work **Fix mode**
(`skills/flow/worker-brief.md`):

| Fix | Key | Pair | When |
|---|---|---|---|
| a task commit missing from HEAD | `task-<n>-implementer-recommit-<k>` | the `panel-fix` role's | at once |
| a test-list failure | `full-suite-fix-<n>` | the `panel-fix` role's | each `defect` line of the `VERDICT:` block |

Each row records `-role panel-fix`, launches with `run_in_background: true`, and goes out only while
no other mutator writes its worktree; a fix at `flow.verify` is a `fix-<k>-implementer`. The parent
keeps every judgement — whether a finding stands, a BLOCKED report, a pivot, every `flow record
finding` and `status` call.

### One stack for the verification tasks

Before the first task whose `**Files:**` only add end-to-end specs, fidelity captures or their
baselines goes out, the parent starts the canonical worktree's stack once — the project's `## stop`
when it declares one, then its `## run`, never the flow dev stack — and runs any build the Global
Constraints name; a failed start ends the turn naming the output. The stack stays up for
`flow.verify`.
