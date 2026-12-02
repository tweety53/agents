# Review panel

Loaded by `skills/flow/SKILL.md` once `flow.implement` closes. The panel is the `panel` slots of
this run's newest decision (`<abs-worktree>/.superpowers/sdd/decision.json`, **4. Plan check**,
`skills/flow/plan.md`); on `/flow-interactive` it is `review-decide`'s pick (**4b. Review**). What
a reviewer reads and returns is `skills/flow/reviewers.md`.

```bash
flow stage begin -command '/flow' -stage flow.review <name>
```

| id | Slot |
|---|---|
| `primary` | **Primary** — plan alignment and senior code review |
| `principles` | **Principles** — the engineering principles and the project's hard invariants |
| `test-sanity` | **Test-sanity** — would each test the diff adds or changes fail if its behaviour broke |
| `performance` | **Performance** — call and query cost: repeats, second instance, N+1, unbounded reads, over-fetch, indexes, transactions, writes, timeouts, caching, blocking, locks, memory, payload, frontend |
| `failure-modes` | **Failure-modes** — error return, timeout, partial write, concurrent re-entry |
| `security` | **Security** — injection, authorisation, secrets, trust boundary |
| `mutation` | **Mutation** — sabotage-proofing |

**A panel runs as decided.** Only an explicit operator instruction adds a slot, from the round it
was asked in, recorded `flow record pass -round <round> -note '<slot> added: <the operator's
words>'`. `plan-check` adds `security` when a task's `**Files:**` matches `## security paths`.

## A round

1. **Number and diff.** The first round is the number `flow record next-round -change <name>`
   prints; its first finding ref is the one `flow record next-ref` prints. Write the diff of every
   worktree of the set (**Resolving a change's worktrees**, `skills/flow-contracts/core.md`) in one
   Bash call — the first line empties the file, then one line per worktree appends its section:

   ```bash
   d=<abs-worktree>/.superpowers/sdd; mkdir -p "$d"; rm -f "$d/late-fix.diff"; : >"$d/final-review.diff"
   { echo "# worktree: <worktree> — merge base <merge-base>"; git -C <worktree> -c core.quotePath=false diff --irreversible-delete <merge-base> -- . <excludes>; } >>"$d/final-review.diff" || echo "DIFF-FAILED: <worktree>"
   ```

   `<excludes>` is one `':(glob,exclude)<glob>'` per line inside the fence `flow-guard project-get
   <worktree> "panel diff exclude"` prints (none on exit 1); `DIFF-FAILED:` stops the run.
   `late-fix.diff` is the same line over `<fix-start sha>` (no `rm`), `fix-round-<N>.diff` over
   `<fix-base>..HEAD`.
2. **Prompts.** Each slot's prompt is these lines and nothing else:

   ```text
   Role: panel-reviewer            (panel-rerun on a fix round)
   <the baseline pointer, verbatim>
   Read <skill-dir>/reviewers.md: The contract and the <id> lens, then review.
   SLOT: <id>    PANEL: <every id this round runs>
   DIFF: <abs path>    RANGE: <merge-base> (pass 1) | <fix-base>..HEAD (re-run)
   WORKTREE: <worktree> [WORKTREES: <each worktree> <its range>]
   ARTIFACTS: <proposal.md, design.md, tasks.md abs paths, or the request brief>   (primary)
   STANDARDS: <paths, or none>                                                     (principles)
   COPIES: <throwaway copies>    TESTS: <the plan's **Tests:** and touched test files>  (mutation)
   FINDINGS: <its F<n> rows>    FIX REPORT: <panel-fix-report paths>               (re-run)
   REPORT FILE: <abs-worktree>/.superpowers/sdd/panel-report-<round>-<id>.md
   ```

   `PRINCIPLES` is the absolute path of `engineering-principles.md` beside this file; `STANDARDS`
   is `flow-guard project-get <worktree> standards`, regular files under the project root only.
   The pair-judge digest `<abs-worktree>/.superpowers/sdd/pair-judge/panel-<round>-<id>.md` is this
   prompt plus `git -C <worktree> diff --stat <RANGE>`; the reviewer never sees the stat.
3. **Dispatch.** One fresh subagent per slot, description `panel-<round>-<id>`, on the pair
   `flow-guard pair-judge <role> <digest>` picks (`/flow-interactive` pass 1: `review-decide`'s),
   `model` explicit, in parallel, **at most three at once** across every round and request. Pass 1
   starts on a green branch (`skills/flow/implement.md`); a live check's before figures (**Live
   check**, `skills/flow/verify.md`) are measured at the merge base into
   `<abs-worktree>/.superpowers/sdd/live-before.md` first.
4. **Bracket.** `git -C <worktree> status --porcelain` before launch and before any report is read
   must match, `.superpowers/` aside; a mismatch stops the round.
5. **Record.** A slot that failed or returned nothing parsable is `not run`, never clean; a missing
   report file is written as `no verbatim report captured — <reason>`. Turn every finding line into
   one object of `findings-<round>.jsonl` and record them in one call:

   ```bash
   flow record finding -change <name> -from <abs-worktree>/.superpowers/sdd/findings-<round>.jsonl
   ```

   `-note` is the reviewer's sentence; `-dispatch-seq` the slot's `recorded: dispatch <seq>`. **A defect several
   roles raise** is recorded per role, each after the first with `-supersedes F<first>`, fixed
   once, every linked row taking the first's status in one call. A fix is marked by `flow record
   status -change <name> -ref F<n> -status fixed` alone; `-status 'withdrawn <reason>'`.

A worked `findings-0.jsonl`, one line per severity:

```jsonl
{"round":0,"slot":"primary","dispatch-seq":38,"status":"open","task":"2","severity":"Critical","location":"skills/flow/review-panel.md:40","reproducer":"none — read from the prose","note":"the diff line writes each worktree with `>`, so a second worktree overwrites the first's section and a two-repository panel reads one repository"}
{"round":0,"slot":"failure-modes","dispatch-seq":39,"status":"open","severity":"Important","location":"stats/internal/guard/plans/reviewdecide.go:51","reproducer":"none — read from the code","note":"a decider call that times out leaves no pick file, so the dispatch records no pair"}
{"round":0,"slot":"principles","dispatch-seq":40,"status":"open","severity":"Minor","location":"skills/flow/review-panel.md:30","reproducer":"none — prose","note":"the paragraph names the diff file but not the exclude list it applies"}
```

**Mutation** takes one of the first three places. The parent creates its copies — `git -C
<worktree> worktree add --detach <worktree>-mutation-<round>`, one per repository — and, once the
slot closes, copies its `panel-report-*.md` and `reproducers/` into the worktree's `.superpowers/sdd/`
and removes each copy with `git -C <worktree> worktree remove --force <worktree>-mutation-<round>`,
as its own Bash call. It never re-runs after a fix.

## The fix round

**Every finding is fixed; a Minor never opens a round.** A round with a Critical or Important, or a
test-list `defect`, opens a fix round carrying all its findings; Minors alone are fixed by one
`minor-fix` subagent, key `panel-<round>-minor-fix`, one commit per worktree `git -C <worktree>
commit -m "fix(<module>): review Minors" -m "Flow-Key: flow.review-panel" -- <paths>`, re-running no
slot; the parent pushes it (**Branch backup**, `skills/flow-contracts/workspace.md`) and the row
ends with it as `-commit`. A Minor names a defect only when it completes *given X, `<location>`
does Y; it should Z* with Y true at HEAD; else it is withdrawn `withdrawn names no defect: <the
half it lacks>`, or `withdrawn <mechanism>` when no change can resolve it. A Minor whose Y is a
run-time result carries one test that fails without it.

1. **Confirm.** A Critical whose premise is what something outside the change does is checked
   against that thing's documentation or source; unsupported, it is withdrawn.
2. **Fix.** Record `FIX_BASE` per worktree. Findings go to the fixer as blocks — `F<n>`, slot,
   severity, `file:line`, theme, report path — in chunks of at most 10, keys `panel-fix-<round>`,
   `panel-fix-<round>-2`, …, in order, on the `panel-fix` pair; `<round>` is one above the round
   fixed. The stub is `Role: panel-fix`, `FIX INPUT:` the blocks, `REPORT FILE:
   <abs-worktree>/.superpowers/sdd/panel-fix-report-<round>[-<n>].md`; it reads
   `skills/flow/worker-brief.md` and, per defect, superpowers:systematic-debugging. A pushed branch
   takes the fix as a new commit with the round's `Flow-Key:` trailer. On `/flow-interactive` the
   request's executor is the fixer.
3. **Verify.** The fix diff touches a path the finding named with a non-comment change, or is
   test-only, comment-only for a comment finding, or a history repair for a commit finding. Every
   fixed Critical or Important leaves a tracked regression test; a draw or geometry fix lands a
   PIXEL PROBE (`skills/flow/worker-brief.md`).
4. **Re-run.** Write `fix-round-<N>.diff` (step 1), then re-run only the slots that raised a
   finding the round fixed (a `-supersedes` row counts as its first's) on role `panel-rerun`, each
   with its `FINDINGS` and `FIX REPORT`; a test-list defect also re-runs `primary`; an empty delta
   is not dispatched. **No round cap.**

**An undrawn state or copy is drawn first**: a fix needing a UI element no frame draws goes to the
designer (`skills/flow/designer-brief.md`), or the operator with no design repo; a fixer's
`undrawn:` line keeps its finding open.

**Not converging**, the run decides each finding, recorded `flow record pass -round <round> -note
'auto-decided F<n>: another round — <defect>'` or `'… withdrawn — <reason>'`; only a finding it
cannot judge, or a fix needing an irreversible or outward-facing action, reaches the operator
(**Operator prompts**, `skills/flow-contracts/core.md`).

## Close

The panel closes with zero open findings at any severity and no stale slot (due a re-run, or source
changed after its last read; the `review Minors` commit and a fix of findings a slot did not raise leave it current). End the stage, a panel
that raised nothing included:

```bash
flow stage end -command '/flow' -stage flow.review -outcome completed <name>
```

Then `skills/flow/verify.md`.
