# Verify, fix and hand off

Loaded once `skills/flow/review-panel.md` closes clean, or for a fix run (`IN_PROGRESS` + fix instructions). Order: **verify → visual verify → stage → write `IN_PROGRESS`**. Parent edits no source outside the fix loop.

## Verify

```bash
flow stage begin -command '/flow' -stage flow.verify <name>
flow-guard run-verify-list <worktree> lint,test <name> [<canonical-worktree>]
```

Run for each resolved worktree (`<name>` = the change, recorded on the guard run as lint & test time, never a dispatch; pass `<canonical-worktree>` for non-canonical worktrees). Check the canonical worktree first: its passing visual row on specs it mapped records `<root> <HEAD> <base>` of the sibling they were filled from (with the row directory's HEAD, both trees clean before and after; each canonical visual tail first removes the previous record, and failing to remove it fails the list), and only that sibling, clean, at exactly that HEAD and base, with the row directory clean at the recorded HEAD, prints `- visual verify — not run here`; any other worktree, or one checked first, runs its own row. Exit 3 (undeclared) → auto-detect commands; in a comma list an undeclared list is reported `not declared` without failing the verdict, and is auto-detected the same way. If a dev stack is running and `fingerprint` is declared under `## visual verification`, restart (`## stop`, then `## run`) if stale. **Only the operator runs the full suite** (`FLOW_OPERATOR_FULL_SUITE=1 flow-guard run-verify-list -full <wt> test`).

### Failing checks (shared with `implement.md`)
- `VERDICT: PASS` proceeds. A comma run prints one VERDICT for all its lists; any failed list makes it `VERDICT: FAIL`.
- `lint`, `defect`, data race, traced nondeterminism, or pre-existing failing test → **The fix loop**.
- `undecided` → dispatch `Role: general`, `Key: triage-<n>` (with failing line and log path) to return `defect | environment` and a one-line reason; `defect` enters **The fix loop**, missing build prerequisite stops with `## Question`.
- **Stale snapshot baselines** (already stale on base): recapture only failing tests, inspect PNGs against old baselines/mockups, commit `test(<module>): re-baseline <spec basenames>`, re-run.

### Live check & visual verification
- **Live check** (when `plan.md` has `### Live check`): start stack, exercise items, write before/after figures to `live-verification.md` (before from a detached merge-base worktree, then removed); failure enters **The fix loop**.
- **Visual verification:** when the project declares `## visual verification` and `decision.json` does not set `visual.verify: skipped`, run `flow-guard visual-verdict -change <name> <wt> check` (it covers every change worktree whose diff touches `ui paths` or cannot be answered, and passes when none does). Exit 1: load `skills/flow/visual-verify.md` and run its loop (with an earlier PASS from the pre-panel run, limited to the screens/items the panel-fix diff touched, by step 5's scoped-re-run rule; a full run only when no earlier PASS exists), and re-run the check until it exits 0 before writing `IN_PROGRESS`. Exit 2: follow the guard's message (e.g. restore or drop a removed recorded worktree) and re-run; never treat it as a pass, and stop with `## Question` if it cannot be cleared.

## The fix loop

Fixable verify defects resolve in-run under **Auto-resolution** (`core.md`). `<k>` is one past existing `pair-judge/fix-<k>.md`. Whenever a fix round stops for a handoff, include `/clear` above `/flow <name>` so subsequent fix runs start without stale prior-round context (all fix inputs and `older-defects.md` live on disk).

1. **Open:** write fixer prompt `.flow/sdd/pair-judge/fix-<k>.md` (**Dispatch envelope**, `Role: fixer`, `Key: fix-<k>`, read `worker-brief.md` **Fix mode**, `REPORT FILE: <abs-worktree>/.flow/sdd/fix-<k>-report.md`): defect/instructions verbatim and each worktree's `HEAD` (`fix-start sha`). From `fix-2` on, add `## Still holds`, since a fixer shown only current defects can undo earlier fixes: the previous file's `## Still holds` lines plus the last round's fixes, each line giving the defect, how to reproduce it, and its regression test or `none — <why>`. A defect that breaks a `## Still holds` line is written as `broke: <line> — by fix-<k>`, `<k>` being the fix that broke it. Stop `flow.verify` (`-outcome stopped`).
2. **Fix** (under `flow.implement`): dispatch it. Commit `fix(<module>): <subject>` with `--trailer "Flow-Key: fix-<k>"` (no `Task-Id:`) and push. Unfixed items go to the next fixer or are withdrawn with reason in `visual-verification.md`; `undrawn:` goes to `designer` (`skills/flow/designer-brief.md`). Read the report: a `broken` line opens fix `<k+1>`, written as `broke:` (step 1).
3. **Re-verify** (under `flow.verify`): re-run **Verify** (`run-verify-list` for every resolved worktree) against a fresh build from HEAD. Visual verifiers also check the untested `## Still holds` lines (`skills/flow/visual-verify.md`); lines with a test are not replayed.
4. **Late review** (under `flow.review`): generate `late-fix.diff` over `<fix-start sha>` via `flow-guard review-diff` and dispatch `primary` (`Role: panel-reviewer`, `Key: fix-review-<k>`) with the latest `pair-judge/fix-<k>.md`; it flags any `## Still holds` behaviour the diff puts at risk. Only these open fix `<k+1>`: defects named in `pair-judge/fix-<k>.md`, regressions the fix diff causes, and broken `## Still holds` lines. A defect the diff did not cause is not a finding: the reviewer reports it on an `older: <defect> — <file:line>` line, no fix opens for it, and the dispatcher appends each line to `<abs-worktree>/.flow/sdd/older-defects.md` (a file, so a `/clear` or resume still has it); nothing is recorded to the store mid-loop. When unsure whether the diff caused it, the reviewer counts it as in scope. Multi-round loops end with one late review of `<first fix base>..HEAD`, under the same limit ("caused by the fix" = caused by any fix in the loop).

## Stage & write `IN_PROGRESS`

Confirm all tasks `[x]` and clean commit history. If `prUrl` is set, commit any uncommitted changes and push `--force-with-lease`.

1. Append `## <YYYY-MM-DD> — <creating run | fix run>` (problems, decisions, abandoned approaches) to `<changeRoot>/narrative.md`.
2. Close each open dispatch row (`flow record dispatches -C <canonical-wt>`) with its hand-back outcome, read from that dispatch's report file or the final message it returned: `flow record dispatch end -C <canonical-wt> -change <name> -key <key> -request <n> -agent-id <id> -outcome completed -commit <sha>` when the report is DONE with a full 40-hex commit (`-agent-id` only when the row lacks one), `-outcome aborted` (no `-commit`) only when the dispatch has no hand-back at all. A row with a hand-back is never aborted: that records a finished dispatch as a failure.
3. Re-read `<abs-worktree>/.flow/sdd/older-defects.md` against the latest fix reports and late reviews and drop any line a later round disproved or fixed; then run `flow record older -change <name> -text '<defect> — <file:line>'` once per surviving line (landing files them in Jira).
4. Write state `IN_PROGRESS` (preserving `worktrees`, `jiraIssue`, `prUrl`) and `flow stage end -command '/flow' -stage flow.verify -outcome completed <name>`.
5. If any `?` question is open, print the `core.md` handoff (summary + accepted departures + `?`/`🤖` decisions + `/clear` + `/flow <name>`) and stop; otherwise print only 🤖 decisions and continue straight into `skills/flow/land.md`.

**On land's `STOP: unfinished-work`:** finish/tick the named task or fix/withdraw the open Critical/Important finding, list dispositions under `Decisions:`, and re-run `prepare`.
