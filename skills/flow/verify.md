# Verify, fix and hand off

Runs after the review panel closes, or for fix instructions at `IN_PROGRESS`. Edit no source yourself.

## Verify

```bash
flow stage begin -command '/flow' -stage flow.verify <name>
vars=$(flow-guard prepare-workspace <worktree>) && env $(printf '%s' "$vars") flow-guard run-verify-list <worktree> lint,test <name>
```

Run the second line for each worktree, then the steps below in order. If the project does not declare a list, find the repo's own lint or test command and run that. When the plan asks for the full suite: the same line with `run-verify-list -full <worktree> test`. Restart a running stack whose `fingerprint` is stale.

- **Visual row**, once lint and test pass in every worktree. Pass every other worktree of the change, since only those passed are looked at; add `-full` after `run-visual` when the plan asks for the full suite:
  ```bash
  vars=$(flow-guard prepare-workspace <canonical-worktree>) && env $(printf '%s' "$vars") flow-guard run-visual -change <name> -base <base> <canonical-worktree> [<worktree>...]
  ```
- **Live check**, when `plan.md` has one: run its items against the change and write before and after figures to `<changeRoot>/live-verification.md`, the before from a detached merge-base worktree you then remove. A failure enters **The fix loop**.
- **Visual**, when the project declares `visual_verification` and `decision.json` does not say `visual.verify: skipped`: run `flow-guard visual-verdict -change <name> <canonical-worktree> check`. On exit 1 run `skills/flow/visual-verify.md` until it exits 0, limited to the screens later fixes touched if an earlier round passed. On exit 2 do what it says and re-run, or stop with `## Question`; it is never a pass.
- **QA**, when a worktree's project declares `qa`: run `skills/flow/qa.md`, whatever the diff.
- **Graph check**, when a worktree's project declares `graph_check`: run `skills/flow/graph-check.md`.

A declared section that cannot be read is fixed, never skipped.

### Failing checks

- `lint`, `defect`, a data race, a flaky test, or a test already failing on the base → **The fix loop**. If the base has fixed it since, rebase instead (never merge).
- `undecided` → `Role: general`, `Key: triage-<n>`, with the failing line and log path, answers `defect` or `environment` with a one-line reason. A `defect` enters the fix loop; a missing prerequisite stops with `## Question`.
- `visual` → **The fix loop**, unless its baselines were already stale on the base: then recapture only the failing ones, compare them with the old baselines and the mockups, commit `test(<module>): re-baseline <specs>`, re-run.

## The fix loop

`<k>` is one past the highest existing `<changeRoot>/pair-judge/fix-<k>.md`.

1. **Open.** Write `<changeRoot>/pair-judge/fix-<k>.md`: `Role: fixer`, `Key: fix-<k>`, read `skills/flow/worker-brief.md`, the defects or instructions verbatim, each worktree's `HEAD` as its fix-start sha, and `REPORT FILE: <changeRoot>/fix-<k>-report.md`. From the second round on, add `## Still holds`: every defect fixed earlier in the loop, with its test or how to reproduce it. End an open `flow.verify` with `-outcome stopped`.
2. **Fix**, under `flow.implement`: dispatch it, check the commit carries `Flow-Key: fix-<k>`, and push. Send what it left unfixed, or an earlier fix it could not keep, to the next round, or withdraw it with a reason in `<changeRoot>/visual-verification.md`. Send `undrawn:` to the designer (`skills/flow/designer-brief.md`).
3. **Verify again**, under `flow.verify`: all of **Verify**, on a fresh build. Give the visual verifiers the `## Still holds` lines that have no test.
4. **Late review**, under `flow.review`:
   - `<round>` = `flow record next-round -change <name>`; `flow-guard review-diff <changeRoot>/late-fix.diff <worktree>:<fix-start sha> …`.
   - Dispatch `Role: panel-reviewer`, `Key: fix-review-<k>`, reading `skills/flow/review-primary.md`, with `Worktree:` (or `WORKTREES:`), `RANGE:`, `DIFF:`, the fix file and `REPORT FILE: <changeRoot>/panel-report-<round>-primary.md`.
   - Before any fix goes out, record its findings for that round and slot `primary`, as `skills/flow/review-panel.md` step 3 does, with `"dispatch-seq": <the review row's seq>` since the key names no round. They open fix `<k+1>`; mark each `fixed` once it is. Defects the fix did not cause stay in the report text and open no fix.
   - A loop of several rounds ends with one late review from the first fix-start sha to `HEAD`.

## Close

Every task is ticked and every worktree is clean. If `prUrl` is set, commit what is left and push with `--force-with-lease`.

1. Append `## <YYYY-MM-DD> — <creating run | fix run>` to `<changeRoot>/narrative.md`: problems, decisions, abandoned approaches.
2. Close only the dispatch rows still open in `flow record dispatches -C <canonical-wt> -change <name>`, by each one's report: `completed` for a hand-back, with `-commit` only for a commit made during that dispatch; `aborted` for `BLOCKED` or no hand-back.
   ```bash
   flow record dispatch end -C <canonical-wt> -change <name> -key <key> -session-token <the row's> -outcome <outcome> [-commit <sha>]
   ```
3. Write state `IN_PROGRESS`, then, if `flow.verify` is still open, `flow stage end -command '/flow' -stage flow.verify -outcome completed <name>`.
4. With a `?` open, print the **Handoff**, `Next:` being `/flow <name>`, and stop. Otherwise print its blocks and continue with `skills/flow/land.md`. ❗ lists the unrelated defects named in the worker and review reports; they alone do not stop the run.
