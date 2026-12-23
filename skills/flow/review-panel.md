# Review panel

Loaded once `flow.implement` closes. Panel slots come from `decision.json` (on `/flow-interactive`, `review-decide`). Reviewer contract and lenses: `skills/flow/reviewers.md`.

```bash
flow stage begin -command '/flow' -stage flow.review <name>
```

A `decision.json` slot with no `skills/flow/reviewers/<id>.md` is a retired one: run `test-proof` for `mutation` or `test-sanity`, `primary` for any other, each once.

Run the decided panel (only an explicit operator instruction adds a slot, recorded via `flow record pass -round <round> -note '<slot> added: <words>'`).

## A round

1. **Number and diff.** `<round>` = `flow record next-round -change <name>`. Generate diff:
   ```bash
   rm -f <abs-worktree>/.flow/sdd/late-fix.diff
   flow-guard review-diff <abs-worktree>/.flow/sdd/final-review.diff <wt1>:<merge-base1> [<wt2>:<merge-base2> ...]
   ```
   (Use `late-fix.diff` over `<fix-start sha>` and `fix-round-<N>.diff` over `<fix-base>..HEAD`.)
2. **Dispatch.** One fresh subagent per slot (in parallel, **at most three at once**, pass 1 on a green branch) using `core.md`'s **Dispatch envelope**:
   - `Role: panel-reviewer` (or `panel-rerun` on re-run), `Key: panel-<round>-<id>`, baseline pointer
   - Pair-judge digest includes the prompt + `git -C <wt> diff --stat <RANGE>` (`/flow-interactive` pass 1 uses `review-decide`'s pair).
   - Point it to `reviewers.md` (contract + flow enrichment) and `skills/flow/reviewers/<id>.md` (plus `common.md`), the diff file, range, worktree, plus role inputs (`plan.md`/`tasks.md` and `<changeRoot>/visual-verification.md` when present for `primary`, so visual defects already ruled on are not re-raised; `COPIES:`/`TESTS:` for `test-proof`; prior `FINDINGS:`/`FIX REPORT:` for `panel-rerun`).
3. **Record.** A failed/unparsable slot is `not run`, never clean (missing report written as `no verbatim report captured — <reason>`). Write findings to `findings-<round>.jsonl` and record in one call:
   ```bash
   flow record finding -change <name> -from <abs-worktree>/.flow/sdd/findings-<round>.jsonl
   ```

```jsonl
{"round":0,"slot":"primary","status":"open","task":"2","severity":"Critical","location":"path/to/file:40","reproducer":"none — read from code","note":"<one-sentence defect>"}
```
   `round` is the `<round>` of the slot's dispatch key and `slot` the slot that raised it: the store links each finding to the one dispatch keyed `panel-<round>-…` that ran that slot (a warning names any it cannot link).
   Record a finding at an already-open location (any role or round) with `-supersedes F<first>`; only unsuperseded findings go to fixers (the fix round's step 2 chunks). Mark fixes with `flow record status -change <name> -ref F<n> -status fixed` (or `'withdrawn <reason>'`). The land gate refuses while a panel report declares more findings than the store holds for its round and slot.

**Test-proof** runs code only in a copy. Create detached copies (`git -C <worktree> worktree add --detach <worktree>-mutation-<round>`, one per repo). Warm each copy as `implement.md` warms a task worktree. After it closes, copy its `panel-report-*.md` and `reproducers/` into `.flow/sdd/` and remove each copy (`git -C <worktree> worktree remove --force <worktree>-mutation-<round>`). A fixed `[mutation]` finding never re-runs it; a fixed `[tests]` finding does, in a fresh copy (Fix round step 4).

## Fix round

**Every finding is fixed; Minors alone never open a re-review round.** Critical/Important (or test-list `defect`) opens a fix round carrying all findings; Minors alone go to one `Role: fixer` (`Key: minor-fix-<round>`, commit `fix(<module>): review Minors`, `Flow-Key: flow.review-panel`, pushed, no re-run). Withdraw Minors lacking a concrete *given X, location does Y; should Z* at HEAD.

1. **Confirm** external-code Criticals against source/docs; withdraw if unsupported.
2. **Fix:** record `FIX_BASE` per worktree; send findings in chunks of ≤10 to `Role: fixer` (`Key: panel-fix-<round>[-<n>]`, reading `worker-brief.md`, report at `.flow/sdd/fix-report-<round>[-<n>].md`). Push new commits with `Flow-Key:`. On `/flow-interactive`, the request's executor fixes.
3. **Verify:** fix diff touches a named path with a real change; fixed Critical/Important findings leave a tracked regression case, or an uncaught mutant closed as `skills/flow/lasting-tests.md` allows.
4. **Re-run:** write `fix-round-<N>.diff` via `flow-guard review-diff`, re-run only slots that raised a fixed finding on `Role: panel-rerun` (skip if delta is empty). No round cap.

**Undrawn UI** goes to `designer` (`skills/flow/designer-brief.md`) or operator; `undrawn:` keeps the finding open. **Not converging:** decide under **Auto-resolution** (`flow record pass -round <round> -note 'auto-decided F<n>: …'`); escalate only what you cannot judge or needs confirmation.

## Close

Close with zero open findings and no stale slot (`flow stage end -command '/flow' -stage flow.review -outcome completed <name>`), then continue into `skills/flow/verify.md`.
