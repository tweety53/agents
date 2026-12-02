# Review panel

Loaded once `flow.implement` closes. The panel is the `panel` slots of
`<abs-worktree>/.superpowers/sdd/decision.json` (on `/flow-interactive`, `review-decide`'s pick).
Reviewer contract and lenses: `skills/flow/reviewers.md`.

```bash
flow stage begin -command '/flow' -stage flow.review <name>
```

Run the decided panel. Only an explicit operator instruction adds a slot (recorded with
`flow record pass -round <round> -note '<slot> added: <operator words>'`). `plan-check` adds
`security` automatically when `**Files:**` matches `## security paths`.

## A round

1. **Number and diff.** Round = `flow record next-round -change <name>`; first ref =
   `flow record next-ref`. Write every resolved worktree's diff in one Bash call:

   ```bash
   d=<abs-worktree>/.superpowers/sdd; mkdir -p "$d"; rm -f "$d/late-fix.diff"; : >"$d/final-review.diff"
   { echo "# worktree: <worktree> — merge base <merge-base>"; git -C <worktree> -c core.quotePath=false diff --irreversible-delete <merge-base> -- . <excludes>; } >>"$d/final-review.diff" || echo "DIFF-FAILED: <worktree>"
   ```

   `<excludes>` is one `':(glob,exclude)<glob>'` per line inside `flow-guard project-get <worktree> "panel diff exclude"`
   (none on exit 1); `DIFF-FAILED:` stops the run. `late-fix.diff` uses `<fix-start sha>` (no `rm`);
   `fix-round-<N>.diff` uses `<fix-base>..HEAD`.
2. **Prompts.** Each slot's prompt:

   ```text
   Role: panel-reviewer            (panel-rerun on a fix round)
   <baseline pointer + report-tersely line>
   Read <skill-dir>/reviewers.md: The contract and the <id> lens, then review.
   SLOT: <id>    PANEL: <every id this round runs>
   DIFF: <abs path>    RANGE: <merge-base> (pass 1) | <fix-base>..HEAD (re-run)
   WORKTREE: <worktree> [WORKTREES: <each worktree> <its range>]
   ARTIFACTS: <proposal.md, design.md, tasks.md abs paths, or request brief>     (primary)
   STANDARDS: <regular files under project root from project-get standards|none> (principles)
   COPIES: <throwaway copies>    TESTS: <plan **Tests:** and touched test files> (mutation)
   FINDINGS: <its F<n> rows>    FIX REPORT: <panel-fix-report paths>             (re-run)
   REPORT FILE: <abs-worktree>/.superpowers/sdd/panel-report-<round>-<id>.md
   ```

   Pair-judge digest (`<abs-worktree>/.superpowers/sdd/pair-judge/panel-<round>-<id>.md`) is this
   prompt plus `git -C <worktree> diff --stat <RANGE>`.
3. **Dispatch.** One fresh subagent per slot, description `panel-<round>-<id>`, on
   `flow-guard pair-judge <role> <digest>` (`/flow-interactive` pass 1: `review-decide`'s), in
   parallel, **at most three at once**. Pass 1 starts on a green branch; measure any live check's
   before figures into `<abs-worktree>/.superpowers/sdd/live-before.md` first.
4. **Record.** A failed or unparsable slot is `not run`, never clean; a missing report file is
   written as `no verbatim report captured — <reason>`. Write all finding lines to
   `findings-<round>.jsonl` and record in one call:

   ```bash
   flow record finding -change <name> -from <abs-worktree>/.superpowers/sdd/findings-<round>.jsonl
   ```

   Duplicates across roles: record each after the first with `-supersedes F<first>`, fixed once.
   Mark fixes with `flow record status -change <name> -ref F<n> -status fixed` (or `'withdrawn <reason>'`).

```jsonl
{"round":0,"slot":"primary","dispatch-seq":38,"status":"open","task":"2","severity":"Critical","location":"skills/flow/review-panel.md:40","reproducer":"none — read from the prose","note":"the diff line writes each worktree with `>`, so a second worktree overwrites the first's section and a two-repository panel reads one repository"}
{"round":0,"slot":"failure-modes","dispatch-seq":39,"status":"open","severity":"Important","location":"stats/internal/guard/plans/reviewdecide.go:51","reproducer":"none — read from the code","note":"a decider call that times out leaves no pick file, so the dispatch records no pair"}
{"round":0,"slot":"principles","dispatch-seq":40,"status":"open","severity":"Minor","location":"skills/flow/review-panel.md:30","reproducer":"none — prose","note":"the paragraph names the diff file but not the exclude list it applies"}
```

**Mutation** takes one of the first three slots. Create detached copies (`git -C <worktree> worktree
add --detach <worktree>-mutation-<round>`, one per repo); after it closes, copy its
`panel-report-*.md` and `reproducers/` into `.superpowers/sdd/` and remove each copy
(`git -C <worktree> worktree remove --force <worktree>-mutation-<round>`). Never re-runs after a fix.

## The fix round

**Every finding is fixed; Minors alone never open a round.** Critical/Important (or a test-list
`defect`) opens a fix round carrying all findings; Minors alone go to one `minor-fix` subagent
(`Role: minor-fix`, `Key: panel-<round>-minor-fix`, pair from `flow-guard pair-judge minor-fix <digest>`),
one commit per worktree (`fix(<module>): review Minors`, `Flow-Key: flow.review-panel`), pushed,
no slot re-run. Withdraw a Minor that lacks a concrete *given X, location does Y; should Z* at HEAD
(`withdrawn names no defect: <missing half>`, or `withdrawn <mechanism>`).

1. **Confirm.** Verify any Critical whose premise is about external code against its source/docs;
   withdraw if unsupported.
2. **Fix.** Record `FIX_BASE` per worktree. Send findings in chunks of ≤10 (`F<n>`, slot, severity,
   `file:line`, theme, report path) to `Role: panel-fix`, keys `panel-fix-<round>`, `panel-fix-<round>-2`, …
   (`<round>` = round fixed + 1), pair from `flow-guard pair-judge panel-fix <digest>`,
   `REPORT FILE: <abs-worktree>/.superpowers/sdd/panel-fix-report-<round>[-<n>].md`, reading
   `worker-brief.md` and `superpowers:systematic-debugging`. Push fixes as new commits with
   `Flow-Key:`. On `/flow-interactive`, the request's executor fixes.
3. **Verify.** Fix diff touches a named path with a non-comment change (or is test-only,
   comment-only for a comment finding, or history repair for a commit finding). Fixed
   Critical/Important findings leave a tracked regression test; draw/geometry fixes land a
   `PIXEL PROBE`.
4. **Re-run.** Write `fix-round-<N>.diff`, then re-run only slots that raised a fixed finding on
   `Role: panel-rerun` (with `FINDINGS` and `FIX REPORT`; test-list defect also re-runs `primary`;
   skip if delta is empty). No round cap.

**Undrawn UI** goes to `designer` (`skills/flow/designer-brief.md`), or the operator if no design
repo; a fixer's `undrawn:` keeps its finding open.

**Not converging:** decide each finding under **Auto-resolution** (`flow record pass -round <round>
-note 'auto-decided F<n>: another round — <defect>'` or `'… withdrawn — <reason>'`); escalate only
findings you cannot judge or needing an irreversible/outward-facing action.

## Close

Close with zero open findings and no stale slot (`review Minors` and fixes for other slots' findings
leave a slot current):

```bash
flow stage end -command '/flow' -stage flow.review -outcome completed <name>
```

Continue into `skills/flow/verify.md`.
