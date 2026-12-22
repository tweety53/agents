# Verify, fix and hand off

Loaded once `skills/flow/review-panel.md` closes clean, or for a fix run (`IN_PROGRESS` + fix instructions). Order: **verify → visual verify → QA → graph check → stage → write `IN_PROGRESS`**. Parent edits no source outside the fix loop.

## Verify

```bash
flow stage begin -command '/flow' -stage flow.verify <name>
flow-guard run-verify-list <worktree> lint,test <name> [<canonical-worktree>]
```

Run for each resolved worktree, as in `implement.md` §4 (`<name>` is the change, never a dispatch key). Exit 3 (undeclared) → auto-detect commands; in a comma list an undeclared list is reported `not declared` without failing the verdict, and is auto-detected the same way. If a dev stack is running and `fingerprint` is declared under `## visual verification`, restart (`## stop`, then `## run`) if stale. The full suite runs with `flow-guard run-verify-list -full <wt> test`.

### Failing checks (shared with `implement.md`)
- `VERDICT: PASS` proceeds. A comma run prints one VERDICT for all its lists; any failed list makes it `VERDICT: FAIL`.
- `lint`, `defect`, data race, traced nondeterminism, or pre-existing failing test → **The fix loop**.
- `undecided` → dispatch `Role: general`, `Key: triage-<n>` (with failing line and log path) to return `defect | environment` and a one-line reason; `defect` enters **The fix loop**, missing build prerequisite stops with `## Question`.
- **Stale snapshot baselines** (already stale on base): recapture only failing tests, inspect PNGs against old baselines/mockups, commit `test(<module>): re-baseline <spec basenames>`, re-run.

### Live check & visual verification
- **Live check** (when `plan.md` has `### Live check`): start stack, exercise items, write before/after figures to `live-verification.md` (before from a detached merge-base worktree, then removed); failure enters **The fix loop**.
- **Visual verification:** when the project declares `## visual verification` and `decision.json` does not set `visual.verify: skipped`, run `flow-guard visual-verdict -change <name> <wt> check` (it covers every change worktree whose diff touches `ui paths` or cannot be answered, and passes when none does). Exit 1: load `skills/flow/visual-verify.md` and run its loop (with an earlier PASS from the pre-panel run, limited to the screens/items the panel-fix diff touched, by step 4's scoped-re-run rule; a full run only when no earlier PASS exists), and re-run the check until it exits 0 before writing `IN_PROGRESS`. Exit 2: follow the guard's message (e.g. restore or drop a removed recorded worktree) and re-run; never treat it as a pass, and stop with `## Question` if it cannot be cleared.
- **QA:** for every worktree whose project declares `## qa`, check `flow-guard project-get <wt> qa`: exit 0 → load `skills/flow/qa.md` and run its loop unconditionally (never skipped by diff paths or `decision.json`; `Blocker`/`Major` findings enter **The fix loop**); exit 1 → skip (not configured); exit 2 → blocking (fix `## qa` and re-run).

- **Graph check:** only for a worktree whose project declares `## graph check` (none declared: skip, not configured). Capture `changed=$(git -C <wt> -c core.quotePath=false diff --name-only <merge-base>..HEAD)` first (a failed `git diff` fails the step; never a bare pipe), then `printf '%s\n' "$changed" | flow-guard check-graph-trigger <wt>`: exit 0 → load `skills/flow/graph-check.md`, create its graph worktree and dispatch its one `graph-checker` with the app running per `## run`; exit 1 → skip; exit 2 with `GRAPH-TRIGGER-NOT-CONFIGURED` → skip; any other exit 2 → blocking (the declared section cannot be read): fix it and re-run. The graph commit and `newly failing:` tests join this verify, and `flow-guard check-tmp-log <wt>` must exit 0 in every touched worktree before `IN_PROGRESS`.

## The fix loop

Fixable defects resolve in-run under **Auto-resolution** (`core.md`). `<k>` is one past existing `pair-judge/fix-<k>.md`. A fix-round handoff ends with `/flow <name>` (all fix inputs and `older-defects.md` live on disk).

1. **Open:** write fixer prompt `.flow/sdd/pair-judge/fix-<k>.md` (**Dispatch envelope**, `Role: fixer`, `Key: fix-<k>`, read `worker-brief.md` **Fix mode**, `REPORT FILE: <abs-worktree>/.flow/sdd/fix-<k>-report.md`): defect/instructions verbatim and each worktree's `HEAD` (`fix-start sha`). From `fix-2` on, add `## Still holds`, since a fixer shown only current defects can undo earlier fixes: the previous file's `## Still holds` lines plus the last round's fixes, each line giving the defect, how to reproduce it, and its regression test or `none — <why>`. A defect that breaks a `## Still holds` line is written as `broke: <line> — by fix-<k>`, `<k>` being the fix that broke it. Stop `flow.verify` (`-outcome stopped`).
2. **Fix** (under `flow.implement`): dispatch it. Commit `fix(<module>): <subject>` with `--trailer "Flow-Key: fix-<k>"` (no `Task-Id:`) and push. Unfixed items go to the next fixer or are withdrawn with reason in `visual-verification.md`; `undrawn:` goes to `designer` (`skills/flow/designer-brief.md`). Read the report: a `broken` line opens fix `<k+1>`, written as `broke:` (step 1).
3. **Re-verify** (under `flow.verify`): re-run **Verify** (`run-verify-list` for every resolved worktree) against a fresh build from HEAD. Visual verifiers also check the untested `## Still holds` lines (`skills/flow/visual-verify.md`); lines with a test are not replayed.
4. **Late review** (under `flow.review`): generate `late-fix.diff` over `<fix-start sha>` via `flow-guard review-diff` and dispatch `primary` (`Role: panel-reviewer`, `Key: fix-review-<k>`) with the latest `pair-judge/fix-<k>.md`; it flags any `## Still holds` behaviour the diff puts at risk. Only these open fix `<k+1>`: defects named in `pair-judge/fix-<k>.md`, regressions the fix diff causes, and broken `## Still holds` lines. Other defects come back on `older: <defect> — <file:line>` lines (no fix opens); append each to `<abs-worktree>/.flow/sdd/older-defects.md`, recording nothing to the store mid-loop. Multi-round loops end with one late review of `<first fix base>..HEAD`, under the same limit ("caused by the fix" = caused by any fix in the loop).

## Stage & write `IN_PROGRESS`

Confirm all tasks `[x]` and clean commit history. If `prUrl` is set, commit any uncommitted changes and push `--force-with-lease`.

1. Append `## <YYYY-MM-DD> — <creating run | fix run>` (problems, decisions, abandoned approaches) to `<changeRoot>/narrative.md`.
2. Close each open dispatch row (`flow record dispatches -C <canonical-wt>`) with its hand-back outcome, read from that dispatch's report file or the final message it returned: `flow record dispatch end -C <canonical-wt> -change <name> -key <key> -request <n> -agent-id <id> -outcome completed -commit <sha>` when the report is DONE with a full 40-hex commit (`-agent-id` only when the row lacks one), `-outcome completed` without `-commit` when the report is DONE with no commit (e.g. a parallel fixer found the lines already fixed), `-outcome aborted` (no `-commit`) only when the dispatch has no hand-back at all. A row with a hand-back is never aborted: that records a finished dispatch as a failure.
3. Re-read `<abs-worktree>/.flow/sdd/older-defects.md` against the latest fix reports and late reviews and drop any line a later round disproved or fixed; then run `flow record older -change <name> -text '<defect> — <file:line>'` once per surviving line (landing files them in Jira).
4. Write state `IN_PROGRESS` (preserving `worktrees`, `jiraIssue`, `prUrl`) and `flow stage end -command '/flow' -stage flow.verify -outcome completed <name>`.
5. If any `?` question is open, print the `core.md` handoff (summary + accepted departures + 🤖/🎨/❗ blocks + `/flow <name>`) and stop; otherwise print only 🤖 and 🎨 and continue straight into `skills/flow/land.md`.

**On land's `STOP: unfinished-work`:** finish/tick the named task or fix/withdraw the open Critical/Important finding, list dispositions under `Decisions:`, and re-run `prepare`.
