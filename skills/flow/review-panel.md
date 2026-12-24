# Review panel

Loaded once `flow.implement` closes. The slots come from `decision.json` (on `/flow-interactive`, from `review-decide`). Only the operator adds one, recorded with `flow record pass -round <round> -note '<slot> added: <words>'`.

```bash
flow stage begin -command '/flow' -stage flow.review <name>
```

On `/flow-interactive`, both marks of this file take `-command '/flow-interactive' -request <n>`; end the stage before the executor fixes and begin it again for a re-run.

| Slot | Prompt | Extra inputs |
|---|---|---|
| `primary` | `skills/flow/review-primary.md` | `plan.md`, `tasks.md`, and `<changeRoot>/visual-verification.md` when present |
| `test-proof` | `skills/flow/review-test-proof.md` | `COPIES:`, `TESTS:` |

## A round

1. **Number and diff.** `<round>` = `flow record next-round -change <name>`.
   ```bash
   rm -f <changeRoot>/late-fix.diff
   flow-guard review-diff <changeRoot>/final-review.diff <wt1>:<merge-base1> [<wt2>:<merge-base2> ...]
   ```
   A late review writes `late-fix.diff` over `<fix-start sha>`; a fix round writes `fix-round-<N>.diff` over `<fix-base>..HEAD`.
2. **Dispatch** one subagent per slot by your skill's **Dispatch** section, in parallel, the first pass on a green branch. The brief carries:
   - `Role: panel-reviewer` (`panel-rerun` on a re-run) and `Key: panel-<round>-<slot>`
   - the slot's prompt file to read, `Worktree:` (or `WORKTREES:`), `RANGE:`, `DIFF:` and the slot's extra inputs; a re-run adds `FINDINGS:` and `FIX REPORT:`
   - `REPORT FILE: <changeRoot>/panel-report-<round>-<slot>.md`; for `test-proof`, `<first copy>/.flow/changes/<name>/panel-report-<round>-<slot>.md`

   The pair-judge digest is the prompt plus `git -C <wt> diff --stat <RANGE>`; on `/flow-interactive`, `review-decide` names the slot and `pair-judge` its pair, as for any dispatch.
3. **Record.** A failed or unparsable slot is `not run`, never clean: write its report as `no verbatim report captured — <reason>`. Write all findings to `<changeRoot>/findings-<round>.jsonl` and record them in one call:
   ```bash
   flow record finding -change <name> -from <changeRoot>/findings-<round>.jsonl
   ```
   ```jsonl
   {"round":0,"slot":"primary","status":"open","task":"2","severity":"Critical","location":"path/to/file:40","reproducer":"none — read from code","note":"<one-sentence defect>"}
   ```
   - `round` and `slot` are those of the dispatch key that raised the finding; the store warns about any it cannot link.
   - A finding at an already-open location, whatever its role or round, is recorded with `-supersedes F<first>`; only unsuperseded findings go to fixers.
   - Close a finding with `flow record status -change <name> -ref F<n> -status fixed` (or `'withdrawn <reason>'`).
   - Landing is refused while a report declares more findings than the store holds for its round and slot.

**Copies for `test-proof`.** Per repo, `git -C <worktree> worktree add --detach <worktree>-mutation-<round>`, warmed as `skills/flow/implement.md` warms a task worktree. When the reviewer ends, copy its report and any `reproducers/` into `<changeRoot>`, then remove each copy: `git -C <worktree> worktree remove --force <worktree>-mutation-<round>`.

## Fix round

**Every finding is fixed.** A Critical or Important finding, or a `defect` from the test list, opens a fix round carrying all findings. Minors alone go to one `Role: fixer` (`Key: minor-fix-<round>`, commit `fix(<module>): review Minors`, `Flow-Key: flow.review-panel`), pushed without a re-run. Withdraw a Minor that cannot be stated as *given X, location does Y; should Z* at HEAD.

1. **Confirm** Criticals about external code against its source or docs, else withdraw them.
2. **Fix.** Record `FIX_BASE` per worktree. Send findings in chunks of ≤10 to `Role: fixer` (`Key: panel-fix-<round>[-<n>]`, reading `skills/flow/worker-brief.md`, `REPORT FILE: <changeRoot>/fix-report-<round>[-<n>].md`). Push the new commits (`Flow-Key:` trailer). On `/flow-interactive`, the request's executor fixes.
3. **Check** that the fix diff really changes a named path and that each fixed Critical or Important finding leaves a tracked regression test.
4. **Re-run** as `Role: panel-rerun`, `Key: panel-<round>-<slot>` with a new `<round>` from step 1 of **A round**, on `fix-round-<N>.diff`, only the slots that raised a fixed finding; skip when the diff is empty. A fixed `[mutation]` finding never re-runs `test-proof`; a fixed `[tests]` finding does, in a fresh copy. No round cap.

`undrawn:` keeps its finding open and goes to `designer` (`skills/flow/designer-brief.md`) or the operator. When rounds do not converge, decide under **Auto-resolution** and record `flow record pass -round <round> -note 'auto-decided F<n>: …'`; escalate only what you cannot judge or needs confirmation.

## Close

With zero open findings and no stale slot, run `flow stage end -command '/flow' -stage flow.review -outcome completed <name>` and continue with `skills/flow/verify.md`.
