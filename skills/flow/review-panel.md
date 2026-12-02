# Review panel

Loaded by `skills/flow/SKILL.md` once `flow.implement` closes, on every implementation run. The
panel is the `panel` slots of this run's newest decision (`<abs-worktree>/.superpowers/sdd/decision.json`,
**4. Plan check**, `skills/flow/plan.md`); on `/flow-interactive` it is `review-decide`'s pick
(**4b. Review**). What a reviewer reads and returns is `skills/flow/reviewers.md`.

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

**A panel runs as decided.** No slot is added by diff size, touched area or any other automatic
trigger; only an explicit operator instruction adds one, for that run, from the round it was asked
in — checked at this stage's start and at every fix round's — recorded with `flow record pass
-round <round> -note '<slot> added: <the operator's words>'`. `plan-check` adds `security` when a
task's `**Files:**` matches `## security paths`. A rule of this file that changes mid-run governs
from the first round decided after it lands; a closed round is never re-decided.

## A round

1. **Number and diff.** A run's first round is the number `flow record next-round -change <name>`
   prints, never one carried from memory; its first finding ref is the one `flow record next-ref`
   prints. Write the round's diff from every worktree of the resolved set (**Resolving a change's
   worktrees**, `skills/flow-contracts/core.md`), in one Bash call with the principles and standards
   resolution below — the first line empties the file and drops a stale `late-fix.diff`, then one
   line per worktree, in order, appends its section:

   ```bash
   d=<abs-worktree>/.superpowers/sdd; mkdir -p "$d"; rm -f "$d/late-fix.diff"; : >"$d/final-review.diff"
   { echo "# worktree: <worktree> — merge base <merge-base>"; git -C <worktree> -c core.quotePath=false diff --irreversible-delete <merge-base> -- . <excludes>; } >>"$d/final-review.diff" || echo "DIFF-FAILED: <worktree>"
   ```

   `<excludes>` is one `':(glob,exclude)<glob>'` per line inside the fence `flow-guard project-get
   <worktree> "panel diff exclude"` prints, none when it exits 1. `--irreversible-delete` shows a
   deleted file as its header alone; its body is `git show <merge-base>:<path>`. A `DIFF-FAILED:`
   line stops the run with git's stderr. The other two diffs are the same lines: `late-fix.diff`
   over `<fix-start sha>` (no `rm`), and `fix-round-<N>.diff` over `<fix-base>..HEAD`. Every slot
   reads that one combined diff, never once per worktree.
2. **Prompts.** Each slot's prompt — the dispatch's whole text — is these lines and nothing else:

   ```text
   Role: panel-reviewer            (panel-rerun on a fix round)
   <the baseline pointer, verbatim>
   Read <skill-dir>/reviewers.md: The contract and the <id> lens, then review.
   SLOT: <id>    PANEL: <every id this round runs>
   DIFF: <abs path>    RANGE: <merge-base> (pass 1) | <fix-base>..HEAD (re-run)
   WORKTREE: <worktree> [WORKTREES: <each worktree> <its range>]
   ARTIFACTS: <proposal.md, design.md, tasks.md abs paths, or the request brief>   (primary)
   PRINCIPLES: <path>    STANDARDS: <paths, or none>                               (principles)
   COPIES: <throwaway copies>    TESTS: <the plan's **Tests:** and touched test files>  (mutation)
   FINDINGS: <its F<n> rows>    FIX REPORT: <panel-fix-report paths>               (re-run)
   REPORT FILE: <abs-worktree>/.superpowers/sdd/panel-report-<round>-<id>.md
   ```

   `PRINCIPLES` is the absolute path of `engineering-principles.md` beside this file, resolved
   from where this file was read and confirmed to exist — absent, stop and report.
   `STANDARDS` resolves `flow-guard project-get <worktree> standards` and resolves relative entries against the project root (the apply worktree when one exists, else the main checkout). It keeps only entries
   that, normalized (`..`, symlinks resolved), are regular files under the project root; any other
   entry is reported by name and dropped, never read. Record which.
   The pair-judge digest, `<abs-worktree>/.superpowers/sdd/pair-judge/panel-<round>-<id>.md` (its
   `.pick` keyed like the dispatch), is that prompt with `git -C <worktree> diff --stat <RANGE>` of
   every worktree appended, so the judge weighs the diff's size; the reviewer's prompt never
   carries the stat.
3. **Dispatch.** One fresh subagent per slot, description `panel-<round>-<id>` (its row's `-key`),
   on the pair `flow-guard pair-judge <role> <digest>` picks — on `/flow-interactive` pass 1,
   `review-decide`'s — `subagent_type` the pair's agent type, `model` passed explicitly. **At most
   three reviewers run at once** across every round and request in flight; the rest launch as one
   finishes. The hooks record each dispatch's row; `-agent-id` is never typed. A spawn type the
   harness lacks runs on the closest `flow-<effort>` type, never `general-purpose`, recorded with
   `flow record pass`. No slot runs on anything that forks its own agent.
   **Pass 1 starts on a green branch** (**The parent runs the lint and test lists**,
   `skills/flow/implement.md`). A live check's before figures
   (`skills/flow/verify.md`, **Live check**) are measured at the merge base before launch, into
   `<abs-worktree>/.superpowers/sdd/live-before.md`.
4. **Bracket.** `git -C <worktree> status --porcelain` before launch and before any report is read
   must match, `.superpowers/` aside; a mismatch names each path and stops the round.
5. **Record.** Each return message is the reviewer's count and finding lines. A slot that failed or
   returned nothing parsable is `not run`, never clean; a missing report file is written by the
   parent as `no verbatim report captured — <reason>`. Turn every finding line into one object of
   `<abs-worktree>/.superpowers/sdd/findings-<round>.jsonl` and record them in one call:

   ```bash
   flow record finding -change <name> -from <abs-worktree>/.superpowers/sdd/findings-<round>.jsonl
   ```


   `-note` is the reviewer's own sentence; `-dispatch-seq` the slot's `recorded: dispatch <seq>`.
   **A defect several roles raise** — same `file:line`, same root cause — is recorded per role, the
   first in panel order as usual and each other with `-supersedes F<first>`, fixed once, and every
   linked row takes the first's status in the same call — never a row of an earlier round, whose
   defect a later fix re-raised and whose own slot re-runs on it. A fixed finding changes by `flow record
   status -change <name> -ref F<n> -status fixed` alone; a second `finding` on its ref rewrites its
   note. `-status 'withdrawn <reason>'` carries its reason.

A worked `findings-0.jsonl`, one line per severity:

```jsonl
{"round":0,"slot":"primary","dispatch-seq":38,"status":"open","task":"2","severity":"Critical","location":"skills/flow/review-panel.md:40","reproducer":"none — read from the prose","note":"the diff line writes each worktree with `>`, so a second worktree overwrites the first's section and a two-repository panel reads one repository"}
{"round":0,"slot":"failure-modes","dispatch-seq":39,"status":"open","severity":"Important","location":"stats/internal/guard/plans/reviewdecide.go:51","reproducer":"none — read from the code","note":"a decider call that times out leaves no pick file, so the dispatch records no pair"}
{"round":0,"slot":"principles","dispatch-seq":40,"status":"open","severity":"Minor","location":"skills/flow/review-panel.md:30","reproducer":"none — prose","note":"the paragraph names the diff file but not the exclude list it applies"}
```

**Mutation.** Each round that runs it gives it one of the first three places. The parent creates its
copies — `git -C <worktree> worktree add --detach <worktree>-mutation-<round>`, one per repository —
and, once the slot closes, whatever its outcome, copies the slot's `panel-report-*.md` and
`reproducers/` from the copy's `.superpowers/sdd/` into the worktree's and removes each with
`git -C <worktree> worktree remove --force <worktree>-mutation-<round>`, literal absolute paths, as
its own Bash call. Mutation never re-runs after a fix.

## The fix round

**Every finding is fixed; a Minor never causes a round of its own.** A round with a Critical or
Important, or a test-list `defect`, opens a fix round carrying all its findings; a round of Minors
alone has them fixed by one `minor-fix` subagent, key `panel-<round>-minor-fix`, one commit per
worktree, `git -C <worktree> commit -m "fix(<module>): review Minors" -m "Flow-Key:
flow.review-panel" -- <paths>`, re-running no slot; the parent pushes it per **Branch backup**
(`skills/flow-contracts/workspace.md`) and the row ends with it as `-commit`. A Minor names a defect only when it completes
*given X, `<location>` does Y; it should Z* with Y true at HEAD; else it is withdrawn `withdrawn
names no defect: <the half it lacks>`, or `withdrawn <mechanism>` when no change to the tree can
resolve it — out of scope, pre-existing and cosmetic are not reasons. A Minor whose Y is a run-time
result carries one test that fails without it.

1. **Confirm.** A Critical whose premise is what something outside the change does is checked
   against that thing's own documentation or source first; unsupported, it is withdrawn.
2. **Fix.** Record `FIX_BASE` per worktree. Findings go to the fixer as structured blocks — `F<n>`,
   slot, severity, `file:line`, theme, report path, no source excerpt — in the fewest
   chunks of at most 10, every chunk but the last holding exactly 10, keys `panel-fix-<round>`, `panel-fix-<round>-2`, …, run in order, on the `panel-fix` pair.
   `<round>` is one above the round it fixes. The stub is `Role: panel-fix`, `FIX INPUT:` the
   blocks, `REPORT FILE: <abs-worktree>/.superpowers/sdd/panel-fix-report-<round>[-<n>].md`; it
   reads `skills/flow/worker-brief.md` and, per confirmed defect, superpowers:systematic-debugging.
   A pushed branch takes the fix as a new commit on top with the round's `Flow-Key:` trailer.
   On `/flow-interactive` the request's executor is the fixer.
3. **Verify.** The fix diff must touch a path the finding named with a non-comment change — or be
   test-only, comment-only for a comment finding, or a history repair for a commit finding. Each
   verified finding's status is recorded in one call. Every fixed Critical or Important leaves a
   tracked regression test; a draw or geometry fix lands a PIXEL PROBE (`skills/flow/worker-brief.md`).
   Each regression test's proof — the fixed code mutated back, that test failing — is recorded
   before the round's re-run launches: `flow record mutation -change <name> -round <round> -path
   <path> -mutated '<the mutation>' -test '<the failing test>'`; `-mutated none -test '<reason>'`
   where no mutation applies, `-late '<reason>'` once the re-run already began.
4. **Re-run.** Write `fix-round-<N>.diff` over each worktree's `<fix-base>..HEAD` (step 1),
   then only the slots that raised a finding the round fixed (a `-supersedes` row counts as its
   first's), on role `panel-rerun`, each reading `fix-round-N.diff` with its `FINDINGS` and `FIX
   REPORT`; a test-list defect also re-runs `primary`. A slot whose delta is empty is not dispatched.
   **No round cap**: a Critical or Important a re-run raises opens the next round.

**An undrawn state or copy is drawn first**: a fix needing a UI state, element or copy no frame
draws goes to the designer (**The designer**, `skills/flow/designer-brief.md`) — the operator
settling it with no design repo — and binds to that; a fixer's `undrawn:` line keeps its finding open.

**Not converging**, the run decides each finding itself, recorded `flow record pass -round <round>
-note 'auto-decided F<n>: another round — <defect>'` or `'… withdrawn — <reason>'`: a defect a
change can resolve takes another round; one no change can resolve is withdrawn, a "test passes"
reason naming its command and exit. Only a finding the run cannot judge, or a fix needing an
irreversible or outward-facing action, reaches the operator — once, batched, per **Operator
prompts** (`skills/flow-contracts/core.md`).

## Close

The panel closes with zero open findings at any severity and no stale result — a slot is stale
when it was due a re-run, or source changed after its last read; the `review Minors` commit and a
fix of findings a slot did not raise leave it current. End the stage, a panel that raised
nothing included:

```bash
flow stage end -command '/flow' -stage flow.review -outcome completed <name>
```

Then `skills/flow/verify.md`.
