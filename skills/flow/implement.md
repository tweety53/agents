# Implement (SDD + TDD)

Loaded by `skills/flow/SKILL.md` once planning artifacts exist — from `skills/flow/plan.md` on a
resumed `STARTED` run whose plan is ready, or on a fix run at `IN_PROGRESS`. Skills in force:
superpowers:writing-plans to repair a plan that is not apply-ready,
superpowers:subagent-driven-development to execute, superpowers:test-driven-development in every
implementer, superpowers:systematic-debugging on an unexpected failure or a confirmed finding,
superpowers:verification-before-completion before claiming done. **Never** invoke
`finishing-a-development-branch`; integration is `skills/flow/integrate.md`'s.

| Step | Action | Next |
|---|---|---|
| 1 | `flow-guard implement-change prepare` (**1. Load context and validate the plan**) | `NEXT: execute` → 2; `NEXT: review-panel` → `skills/flow/review-panel.md`; `STOP:` → its handoff |
| 2 | Resume and record the worktrees, resolve `## apps` (**2. Isolate the workspace**) | 3 |
| 3 | Follow **The fix loop** (`verify.md`) on a fix run, `visual-verify.md` on a `ui paths` match (**3. Fixing**) | 4 |
| 4 | Launch the next group's implementer, wait with `await-rows` (**4. Execute (SDD + TDD)**) | 5 |
| 5 | Close the returned group with `flow-guard close-task` (**A group boundary**) | groups left → 4; else 6 |
| 6 | Push every worktree, `flow stage end` (**Push at the stage boundary**) | `skills/flow/review-panel.md` |

## The parent orchestrates directly

Sections **1**, **2** and **4**, `skills/flow/review-panel.md` and `skills/flow/verify.md` are **the
parent's own work** — no subagent runs `flow.implement` through `flow.verify` on its behalf. Every
"you" in them is the parent. A fix run resolves its worktrees from the change record's `worktrees`
map and continues at **The fix loop** (`skills/flow/verify.md`). Read
`<abs-worktree>/.superpowers/sdd/decision.json` for the decided `panel` (**Plan check**,
`skills/flow/plan.md`) and the `groups` section **4** dispatches by.

**Never report a stage boundary or ask the operator with a child in flight** — wait for every child
first (**Turn discipline**).

### Dispatch sites — the parent's closed list

These rows are **every** Agent-tool dispatch the parent may make across this file,
`skills/flow/review-panel.md`, `skills/flow/review-panel-fix-round.md`, `skills/flow/verify.md` and
`skills/flow/visual-verify.md`:

| Site | Role | Key shape | Owning section |
|---|---|---|---|
| implementer, one per group; a fixer per fix | `implementer`; a fixer the role **Every fix is a fresh one-shot** names | `task-<ids>-implementer`, ids `+`-joined in plan order; `task-<n>-implementer-recommit-<k>`; `full-suite-fix-<n>`; `task-<n>-implementer-resume-<k>` | section **4**, **Every fix is a fresh one-shot** |
| panel reviewer, one per decided slot | `panel-reviewer` on pass 1; `panel-rerun` on a re-run | `panel-<round>-<slot>` | `skills/flow/review-panel.md`, **One dispatch per slot** |
| panel-fix, one per chunk of at most 10 findings | `panel-fix` | `panel-fix-<round>[-<chunk>]` | `skills/flow/review-panel.md` |
| minor fix, one per round that raised only Minors | `minor-fix` | `panel-<round>-minor-fix` | `skills/flow/review-panel.md`, **Panel re-runs** |
| fix implementer, one per fix | `implementer` | `fix-<k>-implementer` | `skills/flow/verify.md`, **The fix loop** step 2 |
| fix reviewer, one per fix | `panel-reviewer` | `fix-<k>-review` | `skills/flow/verify.md`, **The fix loop** step 4 |
| drawing, one per undrawn state or copy | `designer`; `planner` with no design repo | `designer-<k>`; `plan-<n>` | `skills/flow/review-panel-fix-round.md`, **An undrawn state or copy is drawn first** |
| departure sign-off | `designer` | `designer-<k>` | `skills/flow/visual-verify.md`, **Departure sign-off** |
| verifier, one per worktree or batch | `visual-verifier` | `visual-verify` (`-2`, `-retry`, `-rest`, `-rest-<n>`, `-fix-<k>`, `-s<i>of<n>`) | `skills/flow/visual-verify.md`, **The verifier dispatch** |
| triage, one per `undecided` test-list line | `general` | `triage-<n>` | **The parent runs the test list** |
| base conflict resolver, one per conflicting repository | `minor-fix` | `base-conflict-<k>` | **Base conflict** |

**Every dispatch's prompt carries its Role line** — `Role: <role id>` on its own line — and runs on
a pair that role's **Allowed pairs** (**Model and effort**, `skills/flow-contracts/model-policy.md`)
admit: picked by `flow-guard pair-judge <role> <digest-file>`, save `visual-verifier`, which runs
on its fixed pair (**The verifier dispatch**, `skills/flow/visual-verify.md`). **Everything else is the parent's own Bash and Read work, never
delegated** — every `flow-guard check-*`, `flow-guard run-reproducer`, `flow-guard
prepare-workspace`, `## lint`, `## test`, `flow record` and `flow stage` call, worktree add and
remove, report read and diff walk. A call that names no row above is not made. **No row is ever a
fork**: every dispatch is a fresh agent whose prompt carries paths, never the parent's context;
`flow-guard hook dispatch-tracker` denies a fork in a flow session.

**The Agent-tool `description`** of an implementer is `Task 3/22 (port guard)` or `Tasks 3+4+7/22
(port guards)`, ids in key order; any other row is its key and a few words, `panel-1-primary
correctness review`. The `flow-task-list` mod and the daemon read that first word.

**The hooks write the row's begin and end.** On a flow dispatch with no open row for its key,
`flow-guard hook dispatch-tracker` begins it — key from the prompt's `Key:` line, role from its
`Role:` line, model and effort from the Agent call — and ends it `completed` when the subagent
stops, with the commit off its final message. A row needing a flag the Agent call cannot carry
(`-request`, `-outcome blocked -cause …`) is begun or ended by its own site. A row recorded by hand
carries no `-agent-id` (the daemon stamps it) and no `-session-token`; `-key` is unique within the
session token, a `for` loop expanding only `$k`, `${k}` or a `#`/`%` strip of it. `-model` is the
model actually given, `subagent_type` `flow-<effort>` with that model passed as the Agent tool's
`model`; an unreadable model records `unknown (agent-defined)`, never a guess. **A record write
against an unreachable store stops the run** (**An unreachable flowd stops the run**,
`skills/flow-contracts/core.md`).

**Every dispatch is one-shot — a finished child is never resumed**, but for **The immediate
re-commit**: when `flow-guard close-task` exits 1 on a group whose implementer stopped under five
minutes ago, begin
`flow record dispatch begin -C <worktree> -key task-<n>-implementer-resume-<k> -role implementer -agent-id <its agent id> -model <its model> -effort <its effort>`,
send the `SendMessage` — first line `Key: task-<n>-implementer-resume-<k>` at column 0, then the
guard's lines as `FIX INPUT:` — and wait with `await-rows`. A second exit 1, or an older
implementer, goes to the fresh re-commit fixer.

**NO DELEGATION.** Every leaf reads the NO DELEGATION paragraph of `skills/flow/worker-brief.md`,
and the `flow-<effort>` agents (`agents/flow-low.md`, `agents/flow-medium.md`,
`agents/flow-high.md`, each carrying `effort:` and no `model:`) carry a `tools:` allowlist without
`Agent`, so nothing exists below these rows.

**The return.** Once `await-rows` reports a key `ENDED`, read its verdict from its final message.
**A dispatch whose agent dies is ended `aborted` by the hook, reported, and not retried**: print
`/flow <name>` — a re-run resumes from the checkboxes, the record's worktrees and the stored
findings.

## 1. Load context and validate the plan

```bash
flow-guard implement-change prepare <main-checkout> <name>
```

Its header (`stats/internal/guard/integrate/implementchange.go`) is canonical for every step it
runs — the `flow.implement` `begin` mark, the resolved worktree set, `spectre validate`, the base
check, the workspace id, the task count — and for its `NEXT:` and `STOP:` lines. `STOP: validate`
names findings in this change's artifacts: repair them before any code, then run it again. `no such
change "<name>"`: stop and suggest `/flow <name>`. `STOP: no-plan`: resume at `skills/flow/plan.md`.
`NEXT: review-panel` (every task checked) continues into `skills/flow/review-panel.md`, then
`skills/flow/verify.md` — never straight to integrate. `STOP: base-sync` is **Base conflict**.

Read `<changeRoot>/proposal.md`, `tasks.md` and, when present, `design.md` (**A change's
directory**, `skills/flow-contracts/core.md`). Repair a `tasks.md` below writing-plans quality with
superpowers:writing-plans before touching code. Extract `design.md`'s **Global constraints**
verbatim for the reviewers.

### Base conflict

**Every recorded base is compared with the branch it tracks before task 1 runs** — the driver's
`flow-guard check-base-behind`, and on its exit 1 `flow-guard sync-base-behind`, which merges the
tracked branch into the base, pushes it and syncs the worktree; never a raw `git push`. A conflict
is resolved by the run, unasked, never handed to the operator. On `STOP: base-sync` read the lines
above it:

- **`CONFLICT: <wt> — onto <sha>; unmerged: …`** — take the **Conflict** bullet of **Sync the
  branch onto the base** (`skills/flow/sync-onto-base.md`), then run the driver again.
- **`BASE-CONFLICT: <wt> — …`** — dispatch one agent per conflicting repository, `Role: minor-fix`,
  `Key: base-conflict-<k>`, its pair from `flow-guard pair-judge minor-fix <digest-file>`, carrying the baseline
  pointer and these steps: `git fetch origin`; add a detached worktree of `origin/<base>` named
  `base-sync-<name>` in that repository's worktrees directory (never a main checkout or the change
  branch); `git merge --no-edit origin/<tracked>`, resolving every path so it keeps both sides —
  never `-X ours`/`-X theirs`; run `## lint` and the targeted + smoke tests the merge touched, fixing
  what it broke; `git push origin HEAD:refs/heads/<base>`, fast-forward only, never `--force`
  (fetch, merge and repeat when `<base>` moved); remove the worktree; report the pushed sha and each
  conflicted file with what its resolution kept. It reports `BLOCKED`, pushing nothing, only where
  both sides cannot ship, the run cannot be made green, or the push is refused — that alone stops
  the run. Then, for that worktree, `git fetch origin` and `flow-guard sync-onto-base <wt>
  origin/<base> <git merge-base HEAD origin/<base>>`, and run the driver again.
- **Anything else** (exit 2, a refused push) — name its stderr in the handoff and stop.

`BASE-BEHIND-UNKNOWN:` is named in the handoff and the run continues. The handoff names the
conflicted files and what each resolution kept.

## 2. Isolate the workspace

Resume `<project>-worktrees/<name>`, created at kickoff. Never implement on the default branch
without explicit consent. **Persist each worktree's merge base and absolute path to the change
record as soon as the worktree exists** — never deferred, so an interrupted run never looks like a
creating run with no worktrees:

```bash
flow state add-worktree <name> <abs-path> <merge-base-sha>
```

It keeps every peer's entry and the state as read; exit 2 is a relative path or malformed sha,
exit 1 no `STARTED` record, writing nothing either way. The kickoff worktree is recorded at
**1. Kickoff** (`skills/flow/plan.md`); a fix run with a non-empty `worktrees` map takes that map as
its resolved set and adds only a missing entry.

**This run's resolved worktree set — the set `skills/flow/verify.md` iterates — is the worktree
resumed above plus every other worktree this change affects** (**Resolving a change's worktrees**,
`skills/flow-contracts/core.md`). **Every `## apps` entry is resolved here, before any
implementation**: an entry whose repository already holds a worktree of this change records it and
creates nothing; any other gets `flow-guard kickoff-worktree --from <this change's worktree> <that
repo> <name>` — never a bare `git worktree add` — whose header is canonical for cutting from the
recorded base, the merge base it persists, the repository's `## worktree setup` and the push. A
worktree carrying no commit is still recorded, its HEAD the merge base.

**Cross-repository changes.** A worktree created for a linked peer runs `flow-guard project-get
<that worktree> "worktree setup"` first, as `kickoff-worktree` does, then `spectre link --root
<abs-worktree>/spectre <canonical-peer>:<name>` from that repository's primary checkout; a refused
link or a failed worktree add stops the run. The `regression checkout` worktree runs `##
visual verification`'s `setup` command from its root — never a symlinked `node_modules`. The
canonical `link.md`'s `## Merge order` names every repository of the set, numbered and backticked
(`1. \`.\``, `2. \`<peer>\``), appended in `## apps` order, never reordered; each name is the
repository's in `<project>/spectre/peers`, and an undeclared one stops the run.
`kickoff-worktree --from` writes that record itself once the worktree holds `<changeRoot>`.

**This worktree's workspace id is the driver's `WORKSPACE-ID:` line** (**The workspace id**,
`skills/flow-contracts/workspace.md`).

**Cited design frames are rendered here, before the first dispatch**, on every run, a resumed or
fix run included: rendered frames are never committed. For each worktree whose `.flow/project.md`
declares both `design repo` and `mockups`, run
`flow-guard render-frames <worktree> <changeRoot>/design.md <changeRoot>/tasks.md`, passing
`design.md` only when the change carries one, and again before the next dispatch after any step
adds a frame citation. Its exit 1 or 2 is fixed before dispatching.

## 3. Fixing

**Load `skills/flow/verify.md`** on a fix run, or when a verify stage reports a fixable defect — its
**The fix loop** carries the procedure. **Load `skills/flow/visual-verify.md` only when**
`flow-guard check-visual-trigger <worktree>` matches the plan's `**Files:**` paths or a worktree's
diff, or a task adds or changes a capture spec; its **During `flow.implement`** section carries this
phase's visual rules.

## 4. Execute (SDD + TDD)

**At most one mutator — any Edit/Write-capable dispatch — is in flight against a given worktree**;
reviewers read an immutable range and run beside it, and dispatches into different worktrees run
concurrently. The one exception is up to two verifiers of one batched pass
(`skills/flow/visual-verify.md`). This overrides superpowers' parallel-dispatch guidance for
same-worktree tasks. **A mutating dispatch's report is complete only when its build's success line
is quoted and `git -C <worktree> status --porcelain` is empty or explained**; uncommitted WIP is a
finding, and a mutator finding unrelated changes stops rather than fixing around them.

**Dispatch one implementer per group, in the decision's `groups` order, one group at a time**, on
the pair `flow-guard pair-judge implementer <digest-file>` picks, into the group's worktree (a group never spans
two repositories). It works its tasks in plan order, one commit per task with its `Task-Id:`.
`<canonical-worktree>` is the member of the set whose change directory holds `tasks.md`. **A guard
that cannot run stops the run** — never a hand substitute.

**Every implementer prompt is this stub; its brief is `skills/flow/worker-brief.md`**, never
carried in the prompt. `<skill-dir>` is this file's directory; `Visual close:` is present only when
a task names a `ui paths` file (**The implementer's `Visual close:` line**,
`skills/flow/visual-verify.md`):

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
Visual close: <the line **The implementer's `Visual close:` line** (skills/flow/visual-verify.md) gives>
REPORT FILE: <abs-worktree>/.superpowers/sdd/implementer-report-<k>.md
```

**A fixer's prompt is the same stub** under its own `Key:` and `Role:`, its `Tasks:` line the tasks
it fixes, and a `FIX INPUT: <report paths and finding refs, refusal lines or a failing block>` line
before REPORT FILE (plus `LEDGER:` in **The fix loop**). Every fixer of every stage takes this shape.

**The parent runs the test list — never an implementer.** Once pass 1's dispatches have launched
(**Pass 1 runs beside the test list**, `skills/flow/review-panel.md`) — or, when the list carries
its visual tail (**The test list's visual tail**, `skills/flow/visual-verify.md`), once the group
holding the plan's last task has passed `close-task` — the parent runs
`flow-guard run-verify-list <worktree> test` (by hand in `## test` order only where that exits 3)
for each worktree in this run's resolved set, one worktree after another, as **Inline verify**
(`skills/flow/verify.md`) runs it. Its `VERDICT:` block is all the parent reads: `PASS` goes on;
a `defect` line is fixed by a fresh `full-suite-fix-<n>` (or by the round's fix beside pass 1,
**A test-list defect joins the round**, `skills/flow/review-panel-fix-round.md`); an `undecided`
line goes first to one triage agent, `Role: general`, `Key: triage-<n>`, its prompt the `failing:`
line and `full output:` path, answering `defect` or `environment`. After a fix only what failed
re-runs, then the list once. A full-suite fix's commit carries `--trailer "Flow-Key:
full-suite-fix-<n>"` (**Commits outside every task**, `skills/flow-contracts/workspace.md`).

### A group boundary

**One `ENDED`, one Bash call and one launch message**, in order:

1. The returned group's implementer commits, writes its report and ends; `await-rows` reports it
   `ENDED` and the parent reads its summary head.
2. One Bash call closes the group:

   ```bash
   flow-guard close-task <canonical-worktree> <name> <merge-base> <task-id>[:<task-sha>] …; echo "close-task: $?"
   ```

   Its header (`stats/internal/guard/integrate/closetask.go`) is canonical for its arguments; a
   cross-repository task passes `<task-id>:<worktree>=<sha>[,…]`. It ticks each task whose commit
   it finds (`flow tasks tick`), never pushes, stashes, reverts or resets. **Exit 1** is a
   re-commit, nothing ticked — **The immediate re-commit**, else the re-commit fixer — then it
   re-runs. Exit 1 with `UI-TASK-UNMEASURED: … — run: <command>` and `close-task: MEASURE` goes to
   the same fixer, which runs the printed command and fixes the flagged rows. **Exit 2 stops the
   run** — a re-commit cannot repair an inability.
3. The next message launches the next group with `run_in_background: true` and waits with
   `await-rows`.

**A pivot reconciles the three artifacts together.** A reality discovered mid-run that redesigns
remaining tasks stops the task before the colliding code is written; the redesign is resolved per
**Auto-resolution** (`skills/flow-contracts/core.md`), then `proposal.md`, `design.md` and
`tasks.md` are edited in one pass — a displaced decision overridden by a fresh entry naming the old
ID, nothing deleted — and `spectre validate` re-runs before the next dispatch.

**The last group's guard pass is the stage's last boundary.** No panel verdict is taken, and no
round after pass 1 dispatched, on a red branch.

**Turn discipline.** Independent calls share one Bash call and independent launches one message;
`flow stage begin` rides a stage's first command and `flow stage end` its last. **A wait on
children is one bounded call, never the end of the turn**: every child goes out with
`run_in_background: true`, and the parent waits with `flow-guard await-rows <abs-worktree> <key>
[<key>…]` (`-any` to act on one at a time), re-issued on `WAITING` — never a `sleep` or `until`
loop. Once a key is `ENDED`, one `test -s` settles its report; a child still running after its
report exists is stopped with `TaskStop`, its row ended by hand. A finished phase is never a stop.

**Read discipline**, cited from `skills/flow/review-panel.md` and `skills/flow/verify.md`:

- **Never open a report** a dispatched agent wrote; its verdict is its final message, and a judgement
  needing the body goes to the agent handed that path.
- **Never read `final-review.diff` or a fix diff whole** — `git diff --stat` and the hunks a
  finding names.
- **Test and lint output through `tail`**, a failing block reproduced from the log.
- **Phase files and change artifacts are read once per run**; a later need is `grep -n` for the
  heading plus a ranged read.

The parent's own runs are bound by FOREGROUND BUILDS and SCRUB A REPRODUCED ARTIFACT
(`skills/flow/worker-brief.md`), and by:

> **REPRODUCE, DON'T READ:** Where a behaviour crosses a boundary — the store, the filesystem, a
> guard, a real transcript, a real process — at least one check you make MUST exercise the real
> thing. Run it before you accept it, and run it before you reject it.

**Push at the stage boundary.** Before `flow stage end`, and before any stop or handoff inside this
stage, run `git -C <worktree> push origin spectre/<name>` once per worktree, each its own call with
its exit checked (**Branch backup**, `skills/flow-contracts/workspace.md`); a failed push stops the
run with git's output.

On BLOCKED: pause and report, never guess. A `question:` line `edit denied — <file> — <edit>` is not
a pause: the parent makes that edit and the task continues. A question with one recommended option
is taken under **Auto-resolution**; only one with none pauses the run.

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
| a `close-task` exit 1 a re-commit repairs | `task-<n>-implementer-recommit-<k>` | the `panel-fix` role's | at once, unless **The immediate re-commit** resumes the implementer |
| a test-list failure | `full-suite-fix-<n>` | the `panel-fix` role's | each `defect` line of the `VERDICT:` block |

A `full-suite-fix-<n>` repairs the test list, never the full suite (`run-verify-list -full`, run
only when the operator asks); a fix at `flow.verify` is a `fix-<k>-implementer`. Each row records
`-role panel-fix`, launched with `run_in_background: true`, and goes out only while no other
mutator writes its worktree. **The parent keeps every judgement** — whether a finding stands or is
withdrawn, a BLOCKED report or question, a pivot, every `flow record finding` and `status` call,
and whether a fixer or re-review goes out. No child dispatches, waits on or resumes another.

### One stack for the verification tasks

**Before the first task whose `**Files:**` only add end-to-end specs, fidelity captures or their
baselines goes out**, the parent starts the canonical worktree's stack once — the project's
`## stop` when it declares one, then its `## run`, never the flow dev stack — and runs any build the
Global Constraints name; a failed start ends the turn naming the output. Those tasks run against its
worktree-resolved URLs, starting nothing. The stack stays up for `flow.verify`.
