# Verify, fix and hand off

Loaded by `skills/flow/SKILL.md` once `skills/flow/review-panel.md` closes clean, and for a fix run
(state `IN_PROGRESS` with fix instructions). Stage order: **verify → visual verification → stage →
write `IN_PROGRESS`**. Every "you" is the parent (**The parent orchestrates directly**,
`skills/flow/implement.md`).

## Verify

**Run the driver, then follow its closing line** — one Bash call, `<model>` and `<effort>` the
parent's own session pair:

```bash
flow-guard verify-change <main-checkout> <name> --model <model> --effort <effort> \
  [--key <key>] [--cache-index-claimed]
```

Its header (`stats/internal/guard/integrate/verifychange.go`) is canonical for every step it runs —
the `flow.verify` `begin` mark, the resolved worktree set, `flow-guard prepare-workspace` per
worktree, the base check, both groups of **Inline verify** per worktree under **Recording**'s keys,
the ledger render — and for its closing lines:

- `NEXT: auto-detect <worktree> <list>` — run that list's auto-detected commands by hand.
- `NEXT: live-check` — **Live check**. `NEXT: visual-verification` — **Visual verification**.
- `STOP: no-worktrees` — report the empty set (**Resolving a change's worktrees**,
  `skills/flow-contracts/core.md`) and stop.
- `STOP: prepare-workspace` — relay its lines verbatim and stop before `## lint` and `## test`,
  writing no change record (exit 1 the dropped row, exit 2 cannot answer).
- `STOP: cache-index` — claim an index per **The cache index**
  (`skills/flow-contracts/workspace.md`), then re-run the driver with `--cache-index-claimed`.
- `STOP: base-sync` — **Base conflict** (`skills/flow/implement.md`); `BASE-BEHIND-UNKNOWN:` is
  named in the handoff and the run continues.
- `MISSING: ledger — no rows for <name>` — this run recorded no dispatch; report it plainly. Any
  other `MISSING: <kind>` is reported and the run proceeds; an `⛔ flow: flowd unreachable` line
  stops the run.

`--key` is omitted on the run's first verify and is a re-run's key (**Recording**) otherwise.
**When `flow-guard` is missing on `PATH`**, stop with one message naming `setup.sh global`; never a
hand substitute. This step never calls the project's `create` command. **After the panel closes,
the parent edits no source outside the fix loop** (**The fix loop**); any other source change makes every slot's
result stale (**Panel re-runs**, `skills/flow/review-panel-fix-round.md`).

### Inline verify

`flow-guard run-verify-list <worktree> lint` and `flow-guard run-verify-list <worktree> test` are the
two groups, run at once in the driver's one Bash call; each runs its list in order without stopping
at the first failure, prints its `## Report` lines, and its header is canonical for its exit codes,
its cache skips and THE ONE RE-RUN — never a runner built by hand. A worktree with nothing outside
its change directory is skipped (`SKIPPED:`). On a change whose diff touches `ui paths`, the `test`
group ends with the project's `## visual verification` `verify` row on the specs its `specs` row
maps (`--grep @smoke` when none), unless decision.json records the visual verify skipped. **Nothing
runs these later** — integrate has no verification gate — so a non-zero exit blocks this handoff.
While a stack is up for this run, the driver starts only after `flow-guard check-dev-stack-fresh
<worktree>` exits 0 or 2; exit 1 restarts the stack (`## stop`, then `## run`) first.

The parent shows the `## Report` as this stage's output:

```text
## Report
- `<command>` — exit <n>
  <the command's output, verbatim, or its last 20 lines when longer, stated as truncated>
```

**A command that can outrun the shell tool's 10-minute limit** is started with
`flow-guard run-detached <state-dir> -- <command>`, `<state-dir>` a fresh directory under
`<abs-worktree>/.superpowers/sdd/run/`, and waited on by `flow-guard await-detached <state-dir>`,
re-issued back to back on `RUNNING` until `EXITED <code>` or `LOST` (exit 1, a `defect` unless the
log shows an `environment` cause). Never a `kill -0`, `pgrep` or `sleep` loop, never
`run_in_background`, never a re-launch of a running state-dir, and never a suite split into
hand-chosen chunks.

**Only the operator starts the full suite.** It is `flow-guard run-verify-list -full <worktree>
test`, refused unless `FLOW_OPERATOR_FULL_SUITE=1` is in its environment — set by the operator,
never by a session or subagent, whoever asks. An operator's plain-language ask covers one run, is
stored nowhere, and is one narrative line and one `Decisions:` bullet; a session whose environment
lacks the variable hands the operator `FLOW_OPERATOR_FULL_SUITE=1 flow-guard run-verify-list -full
<worktree> test` and goes on with the default list. Every other run is targeted plus smoke
(`~/.claude/rules/global.md`).

**A failing command.** `run-verify-list` re-runs a failing `test` command once and marks it
`flaky`, `defect` or `undecided` in its `VERDICT:` block; an `undecided` one is triaged by one
`general` agent (**The parent runs the test list**, `skills/flow/implement.md`), which answers
`defect` or `environment`. A failing visual `verify` row re-runs narrowed (**Narrowed visual
re-runs**, `skills/flow/fix-visual.md`). These are never environmental, whatever the re-run exits,
and take **The fix loop** — or, in a test of the flow tooling, stop the run `BLOCKED`:

- output carrying `WARNING: DATA RACE` or `race detected during execution of test` (marked
  `data race — never environmental`);
- a failure the run traced to nondeterminism in code or a test;
- a second non-zero exit of the same command — after the whole list has run, the first run's
  `result files:` and `full output:` paths on the fixer's `FIX INPUT:` line;
- a failing test this change did not introduce, unless its guard proves it pre-existing and
  unrelated (**the sweep**, `skills/flow-contracts/known-bugs.md`).

A missing build prerequisite ends the turn with `## Question` naming the command and its output.
A test runner's own timeout with no failed assertion and no race, while `uptime`'s one-minute load
exceeds `getconf _NPROCESSORS_ONLN`, is re-run, the list waiting for a heavy-run slot (THE HEAVY
SLOT; exit 5 is re-run the same way); at or under the core count it is the branch's defect. No
timeout is raised to absorb load. `flow-guard integrate-change commit` refuses a narrative line
that leaves a failing or flaky test open. **The confirm run:** after a fix round only the failing
commands re-run until they pass, then the default list runs once in full, and only that run's green
lets the change land.

**Recording.** `run-verify-list` records one `dispatches` row per worktree itself — `-role verifier
-key verify -model <model> -effort <effort> -agent-id inline`, suffixed `-<repository name>` when the
set holds more than one worktree, the same five trailing arguments on both groups; its header is
canonical for the outcomes. A `begin` the store refuses is exit 4: clear the cause, most often a
tracked modification, and run again. A re-run after a new code commit takes a key no earlier verify
row used — `verify-<k>` (`<k>` from 2) with no fix, `verify-fix-<k>` after fix `<k>` — never
`fix-<k>-verify…`, which `run-verify-list` refuses (exit 2). A command the triage traced to a
missing prerequisite is ended by hand:

```bash
flow record dispatch end -C <canonical worktree> -key verify[-<repository name>] \
  -outcome blocked -cause environment
```

### Live check

**Runs only when `design.md` carries a `### Live check` naming something to exercise**; a section
whose first line opens with `None`, `No ` or `Not applicable`, or none, skips it. Once both groups
have exited, start the stack where its URLs do not answer (**One stack for the verification
tasks**, `skills/flow/implement.md`), exercise every item the section names at the smallest
footprint that proves it — a proxy only where the item is infeasible here, or where the operator
waived the step (the cheapest safe proxy, named on the `## Report` line) — and write each
before/after figure beside the failure look to `live-verification.md` in the change's directory.
**Before the check, every earlier `HEAD:` line is removed; only once every item matched do the
record's last lines carry one column-0 `HEAD: <sha>` per worktree**, its `git -C <worktree>
rev-parse HEAD` — `flow-guard check-unfinished-work` holds the change open while a code commit
follows them. **A before figure is measured from a detached worktree at the merge base**
(`git -C <worktree> worktree add --detach <project>-worktrees/<name>-before <merge-base>`, removed
with `git worktree remove` once written), never by checking base sources out over the change
worktree; `.superpowers/sdd/live-before.md` from pass 1 is reused only while its merge base is
current. The `## Report` gains `live check — <matched | failure look>`; a failure look takes **The
fix loop**, a stack that will not start ends the turn as an environment cause. The verifier row
ends after this check. The stack stays up for **Visual verification**.

## Visual verification

```bash
flow-guard visual-verify-pass prepare <canonical-worktree> <name> <key> \
  --merge-base <worktree>=<sha> [--worktree <worktree>] [--since <worktree>=<sha>] \
  [--round-base <worktree>=<sha>] [--defects <worktree>=<frame>[,<frame>…]] [--app <worktree>:<app-root>=<resolved-url>]
```

Run it in the parent's own Bash call; its header is canonical for every argument and closing line.
`<key>` is `visual-verify`, or `visual-verify-fix-<k>` on a fix's re-run. `--worktree` names every
other worktree of the set; `--app` takes a shell-held worktree braced, `"${W}:…"`. A fix run passes
each worktree `--since <worktree>=<its fix-start sha>`, unless the change's newest verifier row
(`role` `verifier`, key starting `visual-verify`) is not `completed`. **`NEXT: skip — <why>` closes
the stage**; any other line loads `skills/flow/visual-verify.md` and is acted on there.

## The fix loop

**Every fix of the change's own code runs one loop — evidence, a fresh fixer, a re-check.** A defect
of the flow tooling is never fixed in the run: stop and report `BLOCKED` (**The flow tooling is
never patched mid-run**, `skills/flow-contracts/core.md`). A fixable defect a verify stage finds is
fixed in-run under **Auto-resolution** (`skills/flow-contracts/core.md`), one `Decisions:` entry per
defect, never asked. The fixer at every site is a fresh one-shot (**Every fix is a fresh one-shot**,
`skills/flow/implement.md`) working to **Fix mode** of `skills/flow/worker-brief.md`:

| Site | Evidence | Re-check |
|---|---|---|
| full-suite fix (`skills/flow/implement.md`) | the `VERDICT:` block's `failing:` lines and `full output:` paths | what failed, then the list once |
| panel fix round (`skills/flow/review-panel-fix-round.md`) | each surviving finding's block, naming its slot's report | the delta re-run |
| verify fix (steps below; a visual one with `skills/flow/fix-visual.md`) | the stage's final `## Report`, or the operator's message | step 3, then step 4 |

`<k>` is one more than the `fix-<k>.md` files in `<abs-worktree>/.superpowers/sdd/`. A fix run keeps
the planning run's decision: no plan check, no `flow.plan` mark. One fix runs steps 1–4; a Critical
or Important finding of step 4 opens fix `<k+1>`.

1. **Open the fix.** Write the instructions verbatim to `.superpowers/sdd/fix-<k>.md` beneath each
   worktree's **fix-start sha** (`git -C <worktree> rev-parse HEAD`). Close the failing row
   (`flow record dispatch end … -outcome blocked -cause test-failure`) and the open `flow.verify`
   mark (`flow stage end -command '/flow' -stage flow.verify -outcome stopped <name>`). A visual fix
   — one naming a mockup departure, a capture or a `ui paths` file — loads
   `skills/flow/fix-visual.md` here, its **Measuring first** binding this step.
2. **Fix it test-first** under `flow.implement` (begun when none is open): one implementer, role
   `implementer`, key `fix-<k>-implementer`, its pair from `flow-guard pair-judge implementer <digest-file>`, the
   implementer stub with a `FIX INPUT:` line naming `fix-<k>.md` (and `Measured:` when step 1 wrote
   one); a visual fix's prompt also names **The visual fix implementer's brief**
   (`skills/flow/fix-visual.md`). Its commit is `git -C <abs-worktree> commit -m "fix(<module>): <subject>" --trailer
   "Flow-Key: fix-<k>-implementer" --trailer "Invariant: <one line>" -- <the changed paths>`, no
   `Task-Id:` and no `close-task` (**Commits outside every task**,
   `skills/flow-contracts/workspace.md`), pushed per **Branch backup**
   (`skills/flow-contracts/workspace.md`). A report naming many
   visual departures is split one fixer per family, in series; a fix spanning groups amends each
   group into its one commit (`git commit --amend --no-edit -- <files>`), a resumed dispatch reading
   `git show --stat HEAD` for the groups done. Every `not-fixed:` line, and every item dismissed as
   covered by a decision, goes to the next fixer or is withdrawn with its reason in
   `visual-verification.md` before step 3; an `undrawn:` item is drawn first, never withdrawn (**An
   undrawn state or copy is drawn first**, `skills/flow/review-panel-fix-round.md`).
3. **Re-run the failing check** under `flow.verify`, under the keys `verify-fix-<k>` and
   `visual-verify-fix-<k>`. In-run: re-run the stage that reported the defect — when visual verify
   failed (including mockups-root changes handled by `NEXT: compose-only`), re-run visual
   verification (`visual-verify-fix-<k>`), running the lint/test list first when code changed since
   its last green run. On a fix run: run the lint/test list, then visual verify only when the fix
   touched `ui paths`. In either case, `verify` runs only in a worktree whose HEAD moved
   or whose tests drive the stack of one that did. A visual re-run is scoped to the fix's own diff:
   `--round-base` each worktree's HEAD after its previous verifier dispatch and `--defects` its
   `defects:` frames; a worktree with an empty round diff is not dispatched, one with no round base
   runs unscoped. `NEXT: compose-only` — a diff touching only the mockups root — dispatches no
   verifier: the parent runs `flow-guard visual-verify-pass measure` on each changed frame's spec and
   reads its flagged rows, a leftover opening the next fix. **A confirming re-run verifies a fresh
   build** from the branch HEAD and re-runs the defect's exact scenario; a defect that build exposes
   is reported as any stage-found defect. A scoped re-run with no fixable defect closes the check;
   a `-full` run is the operator's to ask for.
4. **One reviewer** under `flow.review`: `flow-guard write-panel-diff late-fix <abs-worktree>
   <worktree> <fix-start sha> […]` writes `late-fix.diff`, `flow-guard diff-groups <abs-worktree>
   <abs-worktree>/.superpowers/sdd/late-fix.diff` groups it, and the `primary` slot reads it — role
   `panel-reviewer`, key `fix-<k>-review`, its pair from `flow-guard pair-judge panel-reviewer <digest-file>`,
   rendered from `skills/flow/review-panel.md`'s placeholder table with the FIX-ROUND SCOPE paragraph.
   A clean read ends `flow.review` `completed`. The fix's `verify` re-run always follows — a code
   commit no completed or skipped verify row covers is unfinished work.

**The fix ledger: no fix silently undoes an earlier one.** The ledger is derived from git, never
stored — every fix commit since `<base>` (`branch.<current>.flowBase`, else
`refs/remotes/origin/HEAD`):

```bash
git -C <abs-worktree> log --stat --format='%h %(trailers:key=Flow-Key,valueonly,separator=%x2C) %(trailers:key=Invariant,valueonly)' --grep='^Flow-Key: fix-' <base>..HEAD
```

Every fixer and reviewer prompt of the loop carries it in full under `LEDGER:`. After each step 2
commit run `flow-guard check-fix-revert <abs-worktree>`; its exit 1 — the fix inverts more than three
lines of an earlier fix — or a fixer's `CONFLICT: <row sha> <invariant>` sends both findings to the
next fixer, which amends that fix commit rather than adding one on top.

**A loop of more than one round ends on one late review** of `<first fix round's base>..HEAD`, for
what no single round's reviewer saw — a frame value no model holds, a branch without a test, a
baseline moved without a reason — its pair from the role its work falls under in `flow policy get`;
it runs again only if its fix round added more than one commit.

## Stage

Confirm every intended checkbox is `[x]` and `git -C <worktree> log <merge-base>..HEAD --oneline`
shows one commit per task plus each fix's commits — a pushed branch takes a fix as a new commit, no
`fixup!` left unsquashed unless a PR exists — and that `git -C <worktree> status` shows nothing of
`<project>/spectre/changes/`. **When the change record holds a `prUrl`**, and only then, in this
order: `flow record render -change <name> -kind all -repo <canonical-worktree>`; **The guarded
commit chain** (`skills/flow-contracts/workspace.md`) in each worktree, `<impl-msg>` a
`fix(<module>): <what changed since the last task commit>` for the operator's unstaged gate edits;
then push `--force-with-lease`. A render's non-zero exit is reported and the commit continues.

## Write `IN_PROGRESS`

1. **Append the narrative.** To `narrative.md` in the change's directory (titled `# <name> — session
   narrative` when new) one `## <YYYY-MM-DD> — <creating run | fix run>` section: problems,
   workarounds, time sinks, environment gaps, mid-run operator decisions, and every approach
   abandoned with why — the diff shows only the winner. Gitignored; nothing stages it.
2. **Close open rows.** List them:

   ```bash
   flow record dispatches -C <canonical-worktree> \
     | jq -r '.[] | select((.outcome // "") == "") | "\(.key) \(.sessionToken) \(.agentId // "inline")"'
   ```

   **A row whose agent returned is never aborted**: one with a transcript
   (`<session folder>/subagents/agent-<agent id>.jsonl`) is closed by handing the stop hook the stop
   it missed —

   ```bash
   printf '{"hook_event_name":"SubagentStop","session_id":"%s","cwd":"%s","agent_transcript_path":"%s"}' \
     <session id> <canonical-worktree> <that transcript> | flow-guard hook dispatch-tracker
   ```

   — and only a row still open after that, or without a transcript, is ended
   `flow record dispatch end -C <canonical-worktree> -key <key> -session-token <its token> -outcome aborted`.
3. **Record the `**Summary:**` bullets** (**Summary and live-stack line, before every handoff**,
   `skills/flow-contracts/core.md`), with one `accepted departure: <ruled fields> — <composite>`
   bullet per departure a sign-off accepted (**Departure sign-off**, `skills/flow/visual-verify.md`).
4. **Unfinished work.** Run `flow-guard check-unfinished-work <worktree> <name> <canonical-worktree>
   <worktree>=<merge-base>...` once per worktree (**Run 1 — the branch is not merged**,
   `skills/flow-contracts/finish-contract-run1.md`). A missing verdict line or exit 2 is reported
   and stops the run at the state it read. On `OUTSTANDING:` follow **Finish it — never a prompt**
   below and run it again, until every worktree prints `CLEAR:` or every remaining item is recorded.
5. **Write the change record**: `IN_PROGRESS` from `STARTED`, otherwise the state exactly as read.
   Re-read the record, confirm every resolved worktree and merge base is present and add any
   missing; carry `artifactUrl` (`null`), `jiraIssue`, `prUrl` and any legacy `planningEffort` or
   `models` forward verbatim. Then `flow stage end -command '/flow' -stage flow.verify -outcome
   completed <name>`.
6. **Land straight away unless a question is open**, re-recording first any `**Summary:**` bullet
   changed after the guard. A run leaving a `?` line prints the block below and ends — an open
   question is never landed past; any other run prints only its 🤖 lines under `**Decisions:**`
   and continues at **Deciding which run this is** (`skills/flow/integrate.md`) in the same turn,
   the one chain into integrate **Command surface and transitions** sanctions.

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

This block is the whole handoff of a run stopping at `IN_PROGRESS`, printed by the parent as its
own output — no heading, no other field. `Decisions:` names every prompt the run answered itself
(**Auto-resolution**, `skills/flow-contracts/core.md`), and every planning answer the `## decisions:
recommended` mode took; `none` when there were none. A stop prints as its own rule states.

### Finish it — never a prompt

An unfinished-work verdict — here or at integrate's step 1 (`skills/flow/integrate.md`) — is work
the parent finishes itself before re-running the guard, never a stop or a question: a missing
inline verify is run and recorded, never recorded for work that did not run; a live check older
than the newest code commit runs again; a verify failure is fixed at its source. The items and
their dispositions go on the `Decisions:` lines.

### A verdict the operator calls structural

An item no change to the tree can finish — or a verdict the operator calls structural, the plan
held in another worktree with every task ticked and no open finding — is recorded once, at the
canonical worktree whichever worktree reported it (the store anchors every verdict at the plan's
project), before the landing question:

```bash
flow record verdict false-positive -change <name> -guard check-unfinished-work \
  -reason "<the operator's reason, verbatim>" -C <canonical-worktree>
```

## Guardrails

- **Never** create a second worktree for the same change.
