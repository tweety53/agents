# Verify, fix and hand off

Loaded by `skills/flow/SKILL.md` once `skills/flow/review-panel.md` closes clean, and for a fix run
(state `IN_PROGRESS` with fix instructions). Stage order: **verify → visual verification → stage →
write `IN_PROGRESS`**. Every "you" is the parent (`skills/flow/implement.md`).

## Verify

```bash
flow stage begin -C <main-checkout> -command /flow -stage flow.verify <name>
d=<worktree>/.superpowers/sdd; mkdir -p "$d"
flow-guard run-verify-list <worktree> lint <name> <key> - <model> <effort> [<canonical-worktree>] >"$d/verify-lint.out" 2>&1 & l=$!
flow-guard run-verify-list <worktree> test <name> <key> - <model> <effort> [<canonical-worktree>] >"$d/verify-test.out" 2>&1 & t=$!
wait $l; echo "lint: exit $?"; wait $t; echo "test: exit $?"
```

The set is **Resolving a change's worktrees** (`skills/flow-contracts/core.md`) less every path no
longer on disk. `<model>` and `<effort>` are the parent's own session pair; `<canonical-worktree>`
is passed for every worktree but the canonical one; `<key>` is `verify` on the first verify, else a
re-run's key (**Recording**). Read each list's output from its `verify-<list>.out`. `<list>: exit 3`
(no list declared) runs that list's auto-detected commands by hand; any other non-zero exit is **A
failing command**, `flow.verify` stays open and **The fix loop** closes it. Then **Live check** when
`design.md`'s live check names something to exercise, and **Visual verification** always. A missing
`flow-guard` stops with one message naming `setup.sh global`. After the panel closes, the parent
edits no source outside the fix loop.

### Inline verify

The `run-verify-list` header is canonical for exit codes, cache skips and the one re-run; both
groups run at once in one Bash call. On a change whose diff touches `ui paths`, the `test` group
ends with the `## visual verification` `verify` row, unless `decision.json` records the visual
verify skipped. Nothing runs these later, so a non-zero exit blocks this handoff. A running stack
is checked with `flow-guard check-dev-stack-fresh <worktree>` first; exit 1 restarts it (`## stop`,
then `## run`). The parent shows the `## Report` as this stage's output:

```text
## Report
- `<command>` — exit <n>
  <the command's output, verbatim, or its last 20 lines when longer, stated as truncated>
```

A command that can outrun the shell tool's 10-minute limit is started with `run_in_background:
true` and waited on through the completion notification. **Only the operator starts the full
suite** (`flow-guard run-verify-list -full <worktree> test`); a session without the operator's
`FLOW_OPERATOR_FULL_SUITE=1` hands the operator that command and goes on with the default list.

**A failing command.** A `test` command marked `defect` (or `undecided` and triaged `defect`)
takes **The fix loop**, as does a data race, a traced nondeterminism or a failing test this change
did not introduce; a missing build prerequisite ends the turn with `## Question`. After a fix
round only the failing commands re-run until they pass, then the default list once.

**Stale snapshot baselines.** A stale baseline on the base is re-baselined, never asked: recapture
exactly the failing tests, stage only the PNGs the failing run named, commit them as
`test(fidelity): re-baseline <spec basenames>`, re-run. **No rewritten baseline is staged unread**:
each PNG is read against its old baseline and its mockup frame. A mismatch the change's own code
causes, or any failure that is no screenshot mismatch, takes The fix loop.

**Recording.** `run-verify-list` records one `verifier` row per worktree itself. A re-run after a new
code commit takes an unused key — `verify-<k>` (`<k>` from 2), `verify-fix-<k>` after fix `<k>`.
A command the triage traced to a missing prerequisite is ended by hand:

```bash
flow record dispatch end -C <canonical worktree> -key verify[-<repository name>] \
  -outcome blocked -cause environment
```

### Live check

Runs only when `design.md` has a `### Live check` naming something to exercise: start the stack
(**One stack for the verification tasks**, `skills/flow/implement.md`), exercise each item, write
before/after figures to `live-verification.md` (a before figure from a detached worktree at the merge
base, removed once written), add `live check — <matched | failure look>` to the `## Report`; a
failure look takes **The fix loop**.

## Visual verification

```bash
git -C <worktree> diff --name-only <merge-base>..HEAD | flow-guard check-visual-trigger <worktree>
```

On exit 0, with no `visual.verify: skipped` in `decision.json`, load `skills/flow/visual-verify.md`,
run its loop, and confirm `flow-guard visual-verdict <worktree> check` exits 0 before writing
`IN_PROGRESS`. Otherwise skip.

## The fix loop

**Every fix of the change's own code runs one loop — evidence, a fresh fixer, a re-check.** A defect
of the flow tooling is never fixed in the run: stop and report `BLOCKED`. A fixable defect a verify
stage finds is fixed in-run under **Auto-resolution** (`skills/flow-contracts/core.md`), one
`Decisions:` entry per defect. The fixer at every site is a fresh one-shot working to **Fix mode**
of `skills/flow/worker-brief.md`:

| Site | Evidence | Re-check |
|---|---|---|
| full-suite fix (`skills/flow/implement.md`) | the `VERDICT:` block's `failing:` lines and `full output:` paths | what failed, then the list once |
| panel fix round (**The fix round**, `skills/flow/review-panel.md`) | each surviving finding's block, naming its slot's report | the delta re-run |
| verify fix (steps below) | the stage's final `## Report`, or the operator's message | step 3, then step 4 |

`<k>` is one more than the `fix-<k>.md` files in `<abs-worktree>/.superpowers/sdd/`. One fix runs
steps 1–4; a Critical or Important finding of step 4 opens fix `<k+1>`.

1. **Open the fix.** Write the instructions verbatim to `.superpowers/sdd/fix-<k>.md` beneath each
   worktree's fix-start sha (`git -C <worktree> rev-parse HEAD`). Close any open failing dispatch
   row (`flow record dispatch end … -outcome blocked -cause test-failure`) and the open
   `flow.verify` mark (`flow stage end -command '/flow' -stage flow.verify -outcome stopped <name>`).
2. **Fix it test-first** under `flow.implement` (begun when none is open): one implementer, key
   `fix-<k>-implementer`, its pair from `flow-guard pair-judge implementer <digest-file>`, the
   implementer stub with a `FIX INPUT:` line naming `fix-<k>.md`. Its commit is `git -C
   <abs-worktree> commit -m "fix(<module>): <subject>" --trailer "Flow-Key: fix-<k>-implementer"
   --trailer "Invariant: <one line>" -- <the changed paths>`, no `Task-Id:`, pushed per **Branch
   backup** (`skills/flow-contracts/core.md`). Every `not-fixed:` line goes to the next fixer
   or is withdrawn with its reason in `visual-verification.md`; an `undrawn:` item is drawn first
   (`skills/flow/review-panel.md`).
3. **Re-run the failing check** under `flow.verify` (key `verify-fix-<k>`). In-run: re-run the
   stage that reported the defect (visual verify directly, the lint/test list first when code
   changed). On a fix run: the lint/test list, then visual verify only when the fix touched `ui
   paths`. A confirming re-run verifies a fresh build from the branch HEAD and re-runs the defect's
   exact scenario; a `-full` run is the operator's to ask for.
4. **One reviewer** under `flow.review`: `late-fix.diff`, written over each worktree's fix-start
   sha (`skills/flow/review-panel.md`), read by the `primary` slot — role `panel-reviewer`, key
   `fix-<k>-review`, its pair from `flow-guard pair-judge panel-reviewer <digest-file>`, its prompt
   as **A round** step 2, `DIFF` that file. A clean read ends `flow.review` `completed`; the fix's
   `verify` re-run always follows.

**The fix ledger: no fix silently undoes an earlier one.** It is derived from git, never stored:

```bash
git -C <abs-worktree> log --stat --format='%h %(trailers:key=Flow-Key,valueonly,separator=%x2C) %(trailers:key=Invariant,valueonly)' --grep='^Flow-Key: fix-' <base>..HEAD
```

Every fixer and reviewer prompt of the loop carries it under `LEDGER:`. A fixer's `CONFLICT: <row
sha> <invariant>` sends both findings to the next fixer, which amends that fix commit. A loop of
more than one round ends on one late review of `<first fix round's base>..HEAD`.

## Stage

Confirm every intended checkbox is `[x]` and `git -C <worktree> log <merge-base>..HEAD --oneline`
shows one commit per task plus each fix's commits. **When the change record holds a `prUrl`**, and
only then: **The guarded commit chain** (`skills/flow-contracts/core.md`) in each worktree,
`<impl-msg>` a `fix(<module>): <what changed since the last task commit>`; then push
`--force-with-lease`.

## Write `IN_PROGRESS`

1. **Append the narrative.** To `narrative.md` in the change's directory (titled `# <name> — session
   narrative` when new) one `## <YYYY-MM-DD> — <creating run | fix run>` section: problems,
   workarounds, mid-run operator decisions, and every approach abandoned with why.
2. **Close open rows.** List them:

   ```bash
   flow record dispatches -C <canonical-worktree> \
     | jq -r '.[] | select((.outcome // "") == "") | "\(.key) \(.sessionToken) \(.agentId // "inline")"'
   ```

   A row whose agent returned (a transcript at `<session folder>/subagents/agent-<agent id>.jsonl`)
   is closed by handing the stop hook the stop it missed:

   ```bash
   printf '{"hook_event_name":"SubagentStop","session_id":"%s","cwd":"%s","agent_transcript_path":"%s"}' \
     <session id> <canonical-worktree> <that transcript> | flow-guard hook dispatch-tracker
   ```

   Only a row still open after that, or without a transcript, is ended `flow record dispatch end -C
   <canonical-worktree> -key <key> -session-token <its token> -outcome aborted`.
3. **Record the `**Summary:**` bullets** (**Handoff output**, `skills/flow-contracts/core.md`), with one `accepted
   departure: <screen> | <departure> — <designer's reason>` bullet per departure the `designer`
   ruled `accept` (`skills/flow/visual-verify.md`).
4. **Write the change record**: `IN_PROGRESS` from `STARTED`, otherwise the state as read. Confirm
   every resolved worktree and merge base is present; carry `artifactUrl` (`null`), `jiraIssue`,
   `prUrl` and any legacy `planningEffort` or `models` forward verbatim. Then `flow stage end
   -command '/flow' -stage flow.verify -outcome completed <name>`.
5. **Land straight away unless a question is open.** A run leaving a `?` line prints the block below
   and ends; any other run prints only its 🤖 lines under `**Decisions:**` and continues at
   **Deciding which run this is** (`skills/flow/land.md`) in the same turn.

````
**Summary:**
- <what this round changed for a user of the app, in product terms — a few bullets at most>
- <a line another contract requires in the handoff — a caveat, a manual check, a push command, an open defect — one bullet each>

**Decisions:** none | <one line each:>
- ? <an open question the operator must answer>
- 🤖 <question> → <the recommended option taken>

Next:
/clear
```
/flow <name>
```
````

This block is the whole handoff of a run stopping at `IN_PROGRESS`, printed by the parent as its own
output. `Decisions:` names every prompt the run answered itself, `none` when there were none.

### Finish it — never a prompt

Land's `STOP: unfinished-work` (`skills/flow/land.md`) — its `OUTSTANDING:` lines name an unticked
task or an open Critical or Important finding — is finished by the parent before re-running
`prepare`: the task done and ticked, the finding fixed or withdrawn with a reason, the items and
dispositions on the `Decisions:` lines.
