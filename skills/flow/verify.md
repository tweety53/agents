# Verify, fix and hand off

Loaded once `skills/flow/review-panel.md` closes clean, or for a fix run (`IN_PROGRESS` + fix instructions). Order: **verify → visual verify → stage → write `IN_PROGRESS`**. Parent edits no source outside the fix loop.

## Verify

```bash
flow stage begin -command '/flow' -stage flow.verify <name>
flow-guard run-verify-list <worktree> lint,test <name> <key> - <model> <effort> [<canonical-worktree>]
```

Run for each resolved worktree (`<model>`/`<effort>` = parent's pair; `<key>` = `verify`, `verify-<k>`, or `verify-fix-<k>`; pass `<canonical-worktree>` for non-canonical worktrees; use `run_in_background: true` if >10m). Exit 3 (undeclared) → auto-detect commands. If a dev stack is running and `fingerprint` is declared under `## visual verification`, restart (`## stop`, then `## run`) if stale. **Only the operator runs the full suite** (`FLOW_OPERATOR_FULL_SUITE=1 flow-guard run-verify-list -full <wt> test`).

### Failing checks (shared with `implement.md`)
- `VERDICT: PASS` proceeds.
- `defect`, data race, traced nondeterminism, or pre-existing failing test → **The fix loop**.
- `undecided` → dispatch `Role: general`, `Key: triage-<n>` (with failing line and log path) to return `defect | environment` and a one-line reason; `defect` enters **The fix loop**, missing build prerequisite stops with `## Question` and closes the row (`flow record dispatch end -C <canonical-wt> -key verify[-<repo>] -outcome blocked -cause environment`).
- **Stale snapshot baselines** (already stale on base): recapture only failing tests, inspect PNGs against old baselines/mockups, commit `test(<module>): re-baseline <spec basenames>`, re-run.
- After a fix, re-run only what failed — never the whole list again.

### Live check & visual verification
- **Live check** (when `plan.md` has `### Live check`): start stack, exercise items, write before/after figures to `live-verification.md` (before from a detached merge-base worktree, then removed); failure enters **The fix loop**.
- **Visual verification:** if `git -C <wt> diff --name-only <merge-base>..HEAD | flow-guard check-visual-trigger <wt>` exits 0 and `decision.json` does not set `visual.verify: skipped`, load `skills/flow/visual-verify.md`, run its loop, and confirm `flow-guard visual-verdict <wt> check` exits 0 before writing `IN_PROGRESS`.

## The fix loop

Fixable verify defects resolve in-run under **Auto-resolution** (`core.md`). `<k>` is one past existing `fix-<k>.md` in `.flow/sdd/`.

1. **Open:** write defect/instructions verbatim to `.flow/sdd/fix-<k>.md` with each worktree's `HEAD` (`fix-start sha`). Close any open failing dispatch (`-outcome blocked -cause test-failure`) and stop `flow.verify` (`-outcome stopped`).
2. **Fix** (under `flow.implement`): dispatch `Role: fixer`, `Key: fix-<k>` (reading `worker-brief.md` **Fix mode**, pointing at `fix-<k>.md`). Commit `fix(<module>): <subject>` with `--trailer "Flow-Key: fix-<k>"` (no `Task-Id:`) and push. Unfixed items go to the next fixer or are withdrawn with reason in `visual-verification.md`; `undrawn:` goes to `designer` (`skills/flow/designer-brief.md`).
3. **Re-verify** (under `flow.verify`, key `verify-fix-<k>`): re-run only the failed check (lint/test first if code changed; on a fix run, lint/test then visual verify if `ui paths` changed) against a fresh build from HEAD.
4. **Late review** (under `flow.review`): generate `late-fix.diff` over `<fix-start sha>` via `flow-guard review-diff` and dispatch `primary` (`Role: panel-reviewer`, `Key: fix-review-<k>`). Critical/Important opens fix `<k+1>`; multi-round loops end with one late review of `<first fix base>..HEAD`.

## Stage & write `IN_PROGRESS`

Confirm all tasks `[x]` and clean commit history. If `prUrl` is set, commit any uncommitted changes and push `--force-with-lease`.

1. Append `## <YYYY-MM-DD> — <creating run | fix run>` (problems, decisions, abandoned approaches) to `<changeRoot>/narrative.md`.
2. Close any open dispatch rows (`flow record dispatches -C <canonical-wt>`) with `-outcome aborted`.
3. Write state `IN_PROGRESS` (preserving `worktrees`, `jiraIssue`, `prUrl`) and `flow stage end -command '/flow' -stage flow.verify -outcome completed <name>`.
4. If any `?` question is open, print the `core.md` handoff (summary + accepted departures + `?`/`🤖` decisions + `/clear` + `/flow <name>`) and stop; otherwise print only 🤖 decisions and continue straight into `skills/flow/land.md`.

**On land's `STOP: unfinished-work`:** finish/tick the named task or fix/withdraw the open Critical/Important finding, list dispositions under `Decisions:`, and re-run `prepare`.
