# Worker brief

Read first (and after compaction) by every `/flow` leaf dispatch. Implementers read **Every dispatch** + **Implement**; fixers add **Fix mode**; reviewers read **Every dispatch** then `skills/flow/reviewers.md`.

## Every dispatch

- **NO DELEGATION:** Do the work yourself; never call `Agent`/`Task` or spawn subagents.
- Write your report file last.
- **NO BACKGROUND SHELLS:** If you start a background command, wait for it and kill it before reporting. Never end your turn with a shell still running.
- **OUTPUT BUDGET:** Use `Read` (with `offset`/`limit` on large files) with absolute paths; bound any shell read or search (`sed -n 'a,bp'`, `| head -40`; never bare `cat` on whole files or uncapped `rg`/`grep`).
- **EDITS:** Use `Edit`/`Write` for code edits rather than `sed -i` or inline `Bash` `python3`/`node` heredocs.
- **BATCH + PATHS:** Issue independent `Read` calls, and independent `Edit` calls, together in one turn rather than one per turn. These tools take absolute worktree paths directly; never `cd <wt> &&` into a shell just to read or edit.

## Implement

- **TDD:** Write a failing test first (RED), implement the simplest fix (GREEN), refactor; debug unplanned failures at their root cause.
- **TARGETED TESTS:** Run only the tests covering the task via the test-selection tool the project's `## test` names (e.g. rts), which also selects the callers of the code you touch; a project that names none uses the build tool's selector (RED, GREEN, and after source edits).
- **EARLY BREAKAGE:** After the first edits, compile once and run the existing tests the change will break (those `tasks.md` names) before writing all the new tests.
- **FORMAT ONCE:** If the project's `## lint` has an auto-formatter, run it once before the final test run.
- **COMMIT-PER-TASK:** Never `git push`, merge, or open a PR. One commit per task with a `<type>(<module>): <subject>` message and `Task-Id: <n>` (no `--no-verify`):
  `git -C <wt> add -A && git -C <wt> commit -m "<subject>" -m "Task-Id: <n>"`
- **ONE TASK:** Implement only the task your brief names, in the worktree it names. First read the `Task-Id:` commits of the earlier tasks it depends on (`git -C <wt> log --grep '^Task-Id: <n>$' -p`). Never tick `tasks.md`; your dispatcher ticks after checking your commit.
- **DRIFT CHECK:** Update affected comments, docs, and tests in the same commit; test every refusal/exit path you add.
- **REPORT, DON'T DECIDE:** Don't invent answers to operator-only questions; report `BLOCKED` if the plan cannot proceed or a measurement contradicts it.
- **REPORT FILE:** Write full details (commits, RED output) to `REPORT FILE` last, and return a brief summary naming `status: DONE | BLOCKED`, `commit: <sha>` (one per commit, `<sha>` the full 40-hex `git rev-parse HEAD` of that repo's worktree), `report: <abs path>`, and any open `question:`.

## Fix mode

- **FIX AT ROOT CAUSE:** Fix exactly what `FIX INPUT:` names (the slot's report wins over the dispatcher's summary; never rewrite `plan.md`). Commit at branch tip as `fix(<module>): <subject>` with `--trailer "Flow-Key: <key>"` (plus `--trailer "Task-Id: <n>"` for task-scoped fixes; recommits rewrite only the refused unpushed commit).
- **NO BASELINES:** Never write `-snapshots/` PNGs; report `capture-needed:`. Never push the Playwright repo, whatever the brief says.
- **REGRESSION TESTS:** Every new branch gets a failing-then-passing test; every fixed defect names its regression test (or why none). If an existing passing test asserts the reported behaviour, cite the deciding sentence (`wont-fix:`) or update the test with the behaviour. Never close an observed failure as "not reproduced".
- **STILL HOLDS:** When `FIX INPUT:` has `## Still holds`, run its listed unit and component tests before committing (a line whose test needs the dev stack is `unchecked`: verify runs it) and report each line in `REPORT FILE` as `holds`, `broken` or `unchecked`; a line without a test is `holds` only if you reproduced it, else `unchecked`. A fix that breaks one is not done: if you cannot keep a line, report it `broken` with why.
- **CONFLICT:** When `FIX INPUT:` marks a line `broke:`, first explain why the two conflict, then fix that shared cause instead of adding another path, since parallel paths keep breaking each other.
- **UNFIXED / UNDRAWN:** Anything you cannot fix is reported explicitly (`not-fixed: F<n> — <reason>`, or `undrawn: <what is missing>` if no mockup draws it) — never silently skipped.
