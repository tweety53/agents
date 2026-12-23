# Worker brief

Read first (and after compaction) by every `/flow` leaf dispatch. Implementers read **Every dispatch** + `skills/flow/implementers/implement.md` + **Implement**; fixers add **Fix mode**; reviewers read **Every dispatch** then `skills/flow/reviewers.md`.

## Every dispatch

- Follow the execution hygiene in `skills/flow/implementers/implement.md` (`NO DELEGATION`, `NO BACKGROUND SHELLS`, `OUTPUT BUDGET`, `EDITS`, `BATCH + PATHS`).
- Read `skills/flow/lasting-tests.md` before writing, changing or judging a test.
- Read `skills/flow/comments.md` before writing, changing or judging code.
- Write your report file last.

## Implement

Apply `skills/flow/implementers/implement.md` with these `/flow`-specific rules:

- **TARGETED TESTS:** Run only the tests covering the task via the test-selection tool the project's `## test` names (e.g. rts), which also selects the callers of the code you touch; a project that names none uses the build tool's selector (RED, GREEN, and after source edits).
- **COMMIT-PER-TASK:** Never `git push`, merge, or open a PR. One commit per task with a `<type>(<module>): <subject>` message and `Task-Id: <n>` (no `--no-verify`):
  `git -C <wt> add -A && git -C <wt> commit -m "<subject>" -m "Task-Id: <n>"`
- **ONE TASK:** Implement only the task your brief names, in the worktree it names. First read the `Task-Id:` commits of the earlier tasks it depends on (`git -C <wt> log --grep '^Task-Id: <n>$' -p`). Never tick `tasks.md`; your dispatcher ticks after checking your commit.
- **REPORT, DON'T DECIDE:** Don't invent answers to operator-only questions; report `BLOCKED` if the plan cannot proceed or a measurement contradicts it.
- **REPORT FILE:** Write full details (commits, RED output) to `REPORT FILE` last, and return a brief summary naming `status: DONE | BLOCKED`, `commit: <sha>` (one per commit, `<sha>` the full 40-hex `git rev-parse HEAD` of that repo's worktree), `report: <abs path>`, and any open `question:`.

## Fix mode

- **FIX AT ROOT CAUSE:** Fix exactly what `FIX INPUT:` names (the slot's report wins over the dispatcher's summary; never rewrite `plan.md`). Commit at branch tip as `fix(<module>): <subject>` with `--trailer "Flow-Key: <key>"` (plus `--trailer "Task-Id: <n>"` for task-scoped fixes; recommits rewrite only the refused unpushed commit).
- **NO BASELINES:** Never write `-snapshots/` PNGs; report `capture-needed:`. Never push the Playwright repo, whatever the brief says.
- **REGRESSION TESTS:** Every fixed defect names its failing-then-passing regression case in the behaviour's test (or why none), never a side test for the changed lines. If an existing passing test asserts the reported behaviour, cite the deciding sentence (`wont-fix:`) or update the test with the behaviour. Never close an observed failure as "not reproduced".
- **STILL HOLDS:** When `FIX INPUT:` has `## Still holds`, run its listed unit and component tests before committing (a line whose test needs the dev stack is `unchecked`: verify runs it) and report each line in `REPORT FILE` as `holds`, `broken` or `unchecked`; a line without a test is `holds` only if you reproduced it, else `unchecked`. A fix that breaks one is not done: if you cannot keep a line, report it `broken` with why.
- **CONFLICT:** When `FIX INPUT:` marks a line `broke:`, first explain why the two conflict, then fix that shared cause instead of adding another path, since parallel paths keep breaking each other.
- **UNFIXED / UNDRAWN:** Anything you cannot fix is reported explicitly (`not-fixed: F<n> — <reason>`, or `undrawn: <what is missing>` if no mockup draws it) — never silently skipped.
