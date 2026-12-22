# Reviewers

Read **Every dispatch** of `worker-brief.md`, **The contract** below,
`skills/flow/reviewers/common.md`, the pure lens `skills/flow/reviewers/<SLOT>.md` your `SLOT:` line
names, and any matching section under **Flow enrichment** below.

## The contract

**Read-only.** Edit only your own report; never touch the index, HEAD or branch. The lens that runs
code (`test-proof`) does so in a copy.

**Read.** Run `git -C <worktree> diff --stat <RANGE>` first; read `DIFF:` whole when small, else in
chunks or via `Grep`. Confirm suspected defects in the full file.
With `WORKTREES:`, prefix each location with the repo's main-checkout basename (`<repo>:<path>:<line>`).

**Report.** Write your full text to `.flow/sdd/panel-report-<Key minus "panel-">.md` under the first path of your brief's `COPIES:` (`test-proof`), else `WORKTREES:`, else `Worktree:` before ending (`Key:` is the `Key: panel-<round>-<id>` line of your brief; `panel-rerun` uses the same shape), and return only the template below. The lens's closing one-line-per-pass counts go in that file only.
`<file:line>` is in the worktree (never a diff line). Reproduce target-specific defects on the target
they manifest on.

Pass 1 output (`Role: panel-reviewer`):

```text
Critical: <n>
Important: <n>
Minor: <n>
<file:line> | <severity> | <defect, one sentence> | <runnable reproducer, or none> | <task id, or none>
report: <abs path of that file>
```

Fix-round re-run output (`Role: panel-rerun` — review `DIFF:` against `FINDINGS:` and `FIX REPORT:`,
verify each proof against the diff, read every hunk for new defects):

```text
verdict: F<n> — fixed | not fixed — <path>:<line> | none
Critical: <n>
Important: <n>
Minor: <n>
<file:line> | <severity> | <new defect, one sentence> | <runnable reproducer, or none> | <task id, or none>
report: <abs path of that file>
```

## Flow enrichment

Additional `/flow`-only inputs and execution rules applied on top of `skills/flow/reviewers/<SLOT>.md`:

### primary
Plan alignment against `plan.md` and `tasks.md` (or request brief on `/flow-interactive`).
Plan-bookkeeping drift is Minor; undocumented mockup departure is Important.
Given a fix file with `## Still holds`, report each listed behaviour the diff puts at risk as Important.
Given a fix file, report as Critical/Important only defects named in it, regressions the diff causes, and broken `## Still holds` lines; put any other defect on an `older: <defect> — <file:line>` line with no severity. When unsure whether the diff caused it, treat it as in scope.
Given `GLOSSARY:`, report as Minor a new name contradicting it, or a new domain term it lacks.

### test-proof
Work only in `COPIES:`, never `git worktree add`; compare against base via `git show`/`git diff`.
Put the mutants in **one edit pass** behind `FLOW_MUTANT=1..N`, verify the edits landed (`git diff`), and confirm `FLOW_MUTANT=0` passes before judging survivors. Compile **once** per package/module (never repo-wide or concurrent builds; e.g. `go test -c -o /tmp/pkg.test ./pkg`), then run `FLOW_MUTANT=1..N` **in parallel** in one shell command, uncached, fail-fast (`-test.failfast` / `--bail=1`), filtered by covering test name. **Fast tests first:** run unit tests against every mutant, and run slower database-backed or integration tests only for mutants that survive them. Fall back to single-edit mutation only when an edit cannot be guarded by an env var (struct tags, signatures, schema).
