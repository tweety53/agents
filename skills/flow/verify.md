# Verify, fix and hand off

Loaded once `skills/flow/review-panel.md` closes clean, and for a fix run (`IN_PROGRESS` with fix
instructions). Order: **verify → visual verification → stage → write `IN_PROGRESS`**. Every "you"
is the parent (`skills/flow/implement.md`).

## Verify

```bash
flow stage begin -C <main-checkout> -command /flow -stage flow.verify <name>
d=<worktree>/.superpowers/sdd; mkdir -p "$d"
flow-guard run-verify-list <worktree> lint <name> <key> - <model> <effort> [<canonical-worktree>] >"$d/verify-lint.out" 2>&1 & l=$!
flow-guard run-verify-list <worktree> test <name> <key> - <model> <effort> [<canonical-worktree>] >"$d/verify-test.out" 2>&1 & t=$!
wait $l; echo "lint: exit $?"; wait $t; echo "test: exit $?"
```

Run for each worktree in the resolved set (dropping paths absent on disk). `<model>` and `<effort>`
are the parent's session pair; `<canonical-worktree>` is passed for non-canonical worktrees; `<key>`
is `verify`, else `verify-<k>` (`<k>` from 2) or `verify-fix-<k>` after fix `<k>`. Exit 3 (no list
declared) runs auto-detected commands; any other non-zero exit enters **The fix loop** (keeping
`flow.verify` open). Then **Live check** (when `design.md` names one) and **Visual verification**.
After the panel closes, the parent edits no source outside the fix loop.

On a diff touching `ui paths`, the `test` group ends with `## visual verification`'s `verify` row
unless `decision.json` skips visual verify. If a dev stack is running and `fingerprint` is declared
under `## visual verification`, check it first and restart (`## stop`, then `## run`) if stale. Show
the `## Report`:

```text
## Report
- `<command>` — exit <n>
  <output verbatim, or last 20 lines if longer, stated as truncated>
```

Start commands that can exceed 10 minutes with `run_in_background: true`. **Only the operator runs
the full suite** (`flow-guard run-verify-list -full <worktree> test` under `FLOW_OPERATOR_FULL_SUITE=1`).

- **Failing command:** A `defect` (or `undecided` triaged `defect`), data race, traced
  nondeterminism, or pre-existing failing test enters **The fix loop**; a missing build prerequisite
  ends the turn with `## Question` and closes the row:
  `flow record dispatch end -C <canonical-worktree> -key verify[-<repo>] -outcome blocked -cause environment`.
  After a fix, re-run only failing commands until green, then the default list once.
- **Stale snapshot baselines:** A stale baseline on the base is re-baselined unasked: recapture only
  the failing tests, read each PNG against its old baseline and mockup frame, stage only the named
  PNGs, commit `test(fidelity): re-baseline <spec basenames>`, re-run. Code-caused or non-screenshot
  failures enter **The fix loop**.

### Live check

When `design.md` has a `### Live check`: start the stack (**One stack for verification tasks**,
`skills/flow/implement.md`), exercise each item, write before/after figures to `live-verification.md`
(before from a detached worktree at merge base, then removed), and add `live check — <matched | failure look>`
to `## Report`; a failure look enters **The fix loop**.

## Visual verification

```bash
git -C <worktree> diff --name-only <merge-base>..HEAD | flow-guard check-visual-trigger <worktree>
```

On exit 0, unless `decision.json` records `visual.verify: skipped`, load `skills/flow/visual-verify.md`,
run its loop, and confirm `flow-guard visual-verdict <worktree> check` exits 0 before writing
`IN_PROGRESS`. Otherwise skip.

## The fix loop

Every code fix runs one loop: evidence → fresh one-shot fixer (**Fix mode**, `skills/flow/worker-brief.md`) → re-check.
Fixable verify defects are fixed in-run under **Auto-resolution** (`skills/flow-contracts/core.md`),
one `Decisions:` entry per defect. `<k>` is one past existing `fix-<k>.md` files in
`<abs-worktree>/.superpowers/sdd/`. A Critical or Important finding at step 4 opens fix `<k+1>`.

1. **Open the fix.** Write the defect/instructions verbatim to `.superpowers/sdd/fix-<k>.md` under
   each worktree's fix-start sha (`git -C <worktree> rev-parse HEAD`). Close any open failing
   dispatch (`flow record dispatch end … -outcome blocked -cause test-failure`) and open
   `flow.verify` (`flow stage end -command '/flow' -stage flow.verify -outcome stopped <name>`).
2. **Fix test-first** under `flow.implement` (begun if not open): one implementer (`Role: implementer`,
   `Key: fix-<k>-implementer`, pair from `flow-guard pair-judge implementer <digest>`, `FIX INPUT:`
   naming `fix-<k>.md`, `LEDGER:` below). Commit `fix(<module>): <subject>` with
   `--trailer "Flow-Key: fix-<k>-implementer" --trailer "Invariant: <one line>"` (no `Task-Id:`) and
   push. Every `not-fixed:` goes to the next fixer or is withdrawn with reason in
   `visual-verification.md`; `undrawn:` is drawn first (`skills/flow/review-panel.md`).
3. **Re-run the failing check** under `flow.verify` (key `verify-fix-<k>`): in-run re-runs the stage
   that failed (lint/test first if code changed); a fix run runs lint/test, then visual verify only
   if `ui paths` changed. Verify a fresh build from HEAD on the exact scenario.
4. **One reviewer** under `flow.review`: `late-fix.diff` over each worktree's fix-start sha
   (`skills/flow/review-panel.md`), read by `primary` (`Role: panel-reviewer`, `Key: fix-<k>-review`,
   pair from `flow-guard pair-judge panel-reviewer <digest>`). Clean read ends `flow.review`
   `completed`; verify re-run always follows.

**Fix ledger** (derived from git, passed under `LEDGER:` to every fixer and reviewer in the loop):

```bash
git -C <abs-worktree> log --stat --format='%h %(trailers:key=Flow-Key,valueonly,separator=%x2C) %(trailers:key=Invariant,valueonly)' --grep='^Flow-Key: fix-' <base>..HEAD
```

A fixer's `CONFLICT: <row sha> <invariant>` sends both findings to the next fixer to amend that
commit. Multi-round loops end with one late review of `<first fix round's base>..HEAD`.

## Stage

Confirm all intended checkboxes are `[x]` and `git -C <worktree> log <merge-base>..HEAD --oneline`
shows one commit per task plus fix commits. **Only when `prUrl` is set**: stage and commit any
uncommitted changes (`git -C <abs-worktree> add -A -- . && { git -C <abs-worktree> diff --cached --quiet || git -C <abs-worktree> commit -m "fix(<module>): <summary>"; }`)
and push `--force-with-lease`.

## Write `IN_PROGRESS`

1. **Append narrative.** To `<changeRoot>/narrative.md` (`# <name> — session narrative` if new), add
   `## <YYYY-MM-DD> — <creating run | fix run>`: problems, workarounds, operator decisions, and
   abandoned approaches with why.
2. **Close any still-open dispatch rows** (`flow record dispatches -C <canonical-worktree>` where
   `.outcome` is empty) with `flow record dispatch end -C <canonical-worktree> -key <key> -session-token <token> -outcome aborted`.
3. **Prepare `**Summary:**` bullets** (**Handoff output**, `skills/flow-contracts/core.md`), adding
   `accepted departure: <screen> | <departure> — <designer's reason>` for each departure `designer`
   ruled `accept` (`skills/flow/visual-verify.md`).
4. **Write the change record**: `IN_PROGRESS` from `STARTED`, else keep state; include all resolved
   worktrees/merge bases, `jiraIssue`, `prUrl`. Then `flow stage end -command '/flow' -stage flow.verify -outcome completed <name>`.
5. **Land straight away unless a question is open.** If any `?` line exists, print the block below
   and end; otherwise print only the 🤖 lines under `**Decisions:**` and continue into
   `skills/flow/land.md` in the same turn.

````
**Summary:**
- <what this round changed for a user, in product terms>
- <any caveat, manual check, push command or open defect>

**Decisions:** none | <one line each:>
- ? <open question the operator must answer>
- 🤖 <question> → <recommended option taken>

Next:
/clear
```
/flow <name>
```
````

### Finish it — never a prompt

On land's `STOP: unfinished-work` (`OUTSTANDING:` naming an unticked task or open Critical/Important
finding): finish and tick the task or fix/withdraw the finding with reason, list dispositions under
`Decisions:`, and re-run `prepare`.
