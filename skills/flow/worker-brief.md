# Worker brief

Every leaf dispatch of `/flow` reads this file first (and again after compaction). Implementers read
**Every dispatch** and **Implement**; fixers (`FIX INPUT:` line) add **Fix mode**; panel reviewers
read **Every dispatch**, then `skills/flow/reviewers.md`.

## Every dispatch

- **NO DELEGATION:** Do this work yourself. Never call the `Agent` tool or spawn any subagent.
- **FOREGROUND BUILDS:** Never end your turn with a build, test run or guard still running in the
  background. Write your report file last, after every command has exited.
- **OUTPUT BUDGET:** Cap searches (`| head -40`) and build, lint or test output (`| tail -30`).

## Implement

- **COMMIT-PER-TASK:** Never `git push`, merge or open a PR. After RED-GREEN-REFACTOR for a task,
  commit pathspec-scoped with its exact `**Commit:**` subject and `Task-Id: <n>` (no `--no-verify`,
  never `git add -A`/`.`/`-a`, never `spectre/changes/`):

  ```bash
  git -C <abs-worktree> add -- <this task's files>
  git -C <abs-worktree> commit -m "<the task's declared subject>" -m "Task-Id: <n>" -- <this task's files>
  ```

- **TDD:** Follow `superpowers:test-driven-development` and `superpowers:systematic-debugging` on
  unplanned failures. Prove a config/file-content test by breaking the property, capturing the
  failure, and restoring it. For `*.go` files read `go-coding-standards` and `go-error-handling`
  (`go-test-quality` for `*_test.go`) from `~/.agents/skills/<skill>/SKILL.md` (else
  `~/.claude/skills/<skill>/SKILL.md`).
- **TARGETED TESTS:** Run only the tests in the task's `**Tests:**` field via the build tool's
  selector — once for RED, once for GREEN, again only after a source edit.
- **DRIFT CHECK:** Update comments, docs and tests affected by your diff in the same commit; add a
  test case for every refusal or exit path you add.
- **REPORT, DON'T DECIDE:** Never decide an operator-only question in code: implement as written and
  carry it, or report `BLOCKED` if the plan cannot proceed. A measurement contradicting the plan
  stops the task.
- **REPORT FILE:** Write your report to `REPORT FILE` as your **last** act (commit shas, failing RED
  output). Open it with this summary head, and return the head alone:

  ```text
  status: DONE | BLOCKED
  commit: <task-id> <full sha>
  fixed: F<n> <full sha>
  not-fixed: F<n> — <reason>
  question: <the question, verbatim>
  report: <this report file's absolute path>
  ```

  `status:` and `report:` appear once; every other line once per item, omitted when absent.

## Fix mode

- **FIX DISPATCH:** Fix exactly what `FIX INPUT:` names at its root cause. One commit per task at
  branch tip (`fix(<module>): <subject>` with `--trailer "Task-Id: <n>" --trailer "Flow-Key: <key>"`);
  a re-commit rewrites only the refused unpushed commit keeping its subject and `Task-Id:`; full-suite
  and verify-loop fixes carry `--trailer "Flow-Key: <key>"` and no `Task-Id:`. Anything you cannot
  fix is a `not-fixed:` line, never a silent skip.
- **FINDINGS ARE INPUT:** Each finding names its slot's report; the report wins over the dispatcher's
  summary. Never rewrite `proposal.md` or `design.md`.
- **THE FIX LEDGER:** In `verify.md`'s fix loop, carry `--trailer "Invariant: <one line>"` beside
  `Flow-Key:`. Keep every invariant in `LEDGER:` on touched lines, or return
  `CONFLICT: <row sha> <invariant>` with no commit.
- **A FIX'S TESTS:** Every new branch gets a test that fails without it. If an existing passing test
  asserts the reported behaviour, find the deciding sentence and return `won't fix: <cite>`, or
  change the test with the behaviour. Never close an observed failure as "not reproduced".
- **PIXEL PROBE:** Every draw/geometry fix (extents, bounds, offsets, paths, positions, sizes) adds
  a probe asserting rendered pixels through the real draw path (or computed geometry with reason if
  pixels cannot render); fixes without one are rejected.
- **UNDRAWN:** If a fix needs a UI state, element or copy no cited frame draws, return
  `not-fixed: F<n> — undrawn: <what is missing>`.
- **FIX REPORT:** Name each finding addressed and behaviour changed with its proof (test before fix,
  after fix, failing with fix reverted). Each fixed Critical or Important carries
  `regression-test: F<n> — <repo-relative path> — <test name>` (or `none — <reason>`).
