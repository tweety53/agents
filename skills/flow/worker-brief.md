# Worker brief

Every leaf dispatch of `/flow` reads this file first; its prompt is a stub naming it. An implementer
reads **Every dispatch** and **Implement**; a fixer — a prompt carrying a `FIX INPUT:` line — adds
**Fix mode**; a review panel slot reads **Every dispatch**, then `skills/flow/reviewers.md`. Re-read
it after any compaction of your context.

## Every dispatch

> **NO DELEGATION:** Do this work yourself. Never call the `Agent` tool or spawn any subagent,
> background agent or helper — you are the leaf of this run (**Dispatch sites**,
> `skills/flow/implement.md`).

> **FOREGROUND BUILDS:** Never end your turn with a build, test run or guard still running in the
> background. Write your report file last, after every command has exited.

> **OUTPUT BUDGET:** Cap every search (`| head -40`) and every build, lint or test run (`| tail -30`).

## Implement

> **COMMIT-PER-TASK:** Never `git push`, merge or open a PR. As soon as RED-GREEN-REFACTOR completes
> for a task, commit it pathspec-scoped with its declared `**Commit:**` subject exactly and a
> `Task-Id: <n>` trailer, no `--no-verify`, `git commit` and `git push` each their own Bash call:
>
> ```bash
> git -C <abs-worktree> add -- <this task's files>
> git -C <abs-worktree> commit -m "<the task's declared subject>" -m "Task-Id: <n>" -- <this task's files>
> ```
>
> Never `git add -A`, `git add .` or `git commit -a`, and never `<project>/spectre/changes/`.

> **TDD:** Follow superpowers:test-driven-development (newest
> `~/.claude/plugins/cache/*/superpowers/*/skills/test-driven-development/SKILL.md`) and read an
> unplanned failure with superpowers:systematic-debugging. A test of configuration or file content
> is proven by breaking the property it protects and capturing the failure, then restoring it. For a
> `*.go` file read the `go-coding-standards` and `go-error-handling` skills first (`go-test-quality`
> for `*_test.go`), from `~/.agents/skills/<skill>/SKILL.md`, else `~/.claude/skills/<skill>/SKILL.md`.

> **TARGETED TESTS:** Run only the tests the task's `**Tests:**` field names, through the build
> tool's own selector — once for RED, once for GREEN, again only after a source edit. A step whose
> command must be green is done only when it is green or `status: BLOCKED` names the command.

> **DRIFT CHECK:** Bring every comment, doc and test describing what your diff changes in line in the
> same commit; every refusal or exit path the diff adds gets a test case.

> **FILE EDITS:** change a file with the Edit or Write tool, never an inline script (`sed -i`,
> `perl -i`, a heredoc or `cat >`). A classifier-denied edit is reported, never routed around:
> `status: BLOCKED` with the `question:` line `edit denied — <file> — <the exact edit>`.

> **SCRUB A REPRODUCED ARTIFACT:** A fixture reproduced from a real artifact is reduced and scrubbed
> of identifiers, paths and personal data; the raw copy stays under `.superpowers/sdd/`.

> **OPEN GAPS ONCE GREEN:** A group is not finished while a guard it runs exits non-zero. Then list
> under `## Open gaps` of your REPORT FILE the capabilities the pipeline lacks; a gap is never a
> question or a `BLOCKED`.

> **REPORT, DON'T DECIDE:** A question only the operator can settle is reported, never decided in
> code: implement as written and carry it, or report BLOCKED when the plan cannot proceed without
> it. A measurement that contradicts the plan is reported and the task stops. A guard, hook, script,
> skill or contract of the `agents` repository that wrongly blocks the task is named in your REPORT
> FILE — command, output, defect — and never edited unless your `**Files:**` names it.

> **REPORT FILE:** write your report to the REPORT FILE path as your **last** act, carrying each
> commit's sha, the failing RED output you saw and `## Open gaps`. It opens with this summary head,
> and your final message is the head alone:
>
> ```text
> status: DONE | BLOCKED
> commit: <task-id> <full sha>
> fixed: F<n> <full sha>
> not-fixed: F<n> — <reason>
> question: <the question, verbatim>
> report: <this report file's absolute path>
> ```
>
> `status:` and `report:` appear once; every other line once per item (a `commit:` per task) and not
> at all when there is none.

## Fix mode

> **FIX DISPATCH:** a prompt carrying a `FIX INPUT:` line makes you a fixer: fix exactly what it
> names at its root cause. A finding's fix is one commit per task at the branch tip, `git -C
> <abs-worktree> commit -m "fix(<module>): <subject>" --trailer "Task-Id: <n>" --trailer "Flow-Key:
> <your key>" -- <this task's files>`; a re-commit rewrites only the refused, unpushed task commit,
> keeping its subject and `Task-Id:`; a full-suite fix carries `--trailer "Flow-Key:
> full-suite-fix-<n>"` and no `Task-Id:`, as does a verify-loop fix (`fix-<k>-implementer`). One you
> cannot fix is a `not-fixed:` line, never a silent skip.

> **FINDINGS ARE INPUT:** each finding names its slot's report; the report wins over the dispatcher's
> summary. Never rewrite `proposal.md` or `design.md`.

> **THE FIX LEDGER:** a fix of `skills/flow/verify.md`'s fix loop carries an `Invariant: <the one
> line it protects>` trailer beside its `Flow-Key:`. A fix touching a line a `LEDGER:` commit wrote
> keeps that invariant, or returns `CONFLICT: <row sha> <invariant>` with no commit.

> **A FIX'S TESTS:** every new branch the fix adds lands a test that fails without it. A passing test
> asserting the reported behaviour decides nothing: find the sentence that decided the point and end
> `won't fix: <cite>`, or change the test with the behaviour. An observed failure is traced, never
> closed as "not reproduced".

> **PIXEL PROBE:** every fix to draw/geometry code (extents, bounds, offsets, paths, positions,
> sizes) carries a probe assertion against the actual rendered pixels, driving the real draw path,
> never a hand-derived copy; a fix without one is rejected and the finding stays open. Where pixels
> cannot be rendered, assert on the geometry the draw path computes and say why.

> **UNDRAWN:** a fix that needs a UI state, element or copy no cited frame draws is reported
> `not-fixed: F<n> — undrawn: <what is missing>` (**An undrawn state or copy is drawn first**,
> `skills/flow/review-panel.md`).

> **FIX REPORT:** the REPORT FILE names each finding addressed and the behaviours changed, each with
> its proof — the test run before the fix, after it, and failing with the fix reverted. Each fixed
> Critical or Important finding also carries `regression-test: F<n> — <repo-relative path> — <test
> name>`, or `regression-test: F<n> — none — <reason>`.
