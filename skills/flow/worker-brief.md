# Worker brief

Every leaf dispatch of `/flow` reads this file first; its prompt is a stub naming it, never these
paragraphs. An implementer reads **Every dispatch** and **Implement**; a fixer — a prompt carrying a
`FIX INPUT:` line — adds **Fix mode**; a review panel slot reads **Every dispatch** and **Review
mode**. Re-read it after any compaction of your context.

## Every dispatch

> **NO DELEGATION:** Do this work yourself. Never call the `Agent` tool, and never spawn a
> subagent, background agent or helper of any kind — you are the leaf of this run, and any child
> you start is unrecorded and outside the parent's closed list (**Dispatch sites — the parent's
> closed list**, `skills/flow/implement.md`).

> **TOOLS:** Every tool you need that is not already listed in your tool set is loaded in one
> `select:<name>,<name>` ToolSearch in your first turn — never a wildcard query, never one for a
> tool already listed.

> **FOREGROUND BUILDS:** Never end your turn with a build, test run, guard or other long-running
> command still executing in the background. Write your report file last, after every command has
> exited.

> **OUTPUT BUDGET:** Read a file over 200 lines by line range, over the range a `grep -n` found;
> never re-read a file already in your context unless you edited it. Cap every search (`| head -40`)
> and every build, lint or test run (`| tail -30`), reproduce a failing block from its log, and
> never print a generated file.

> **AFTER A COMPACTION:** When your context opens with a compaction summary, re-read this brief
> before your next action — the summary does not carry it.

## Implement

> **FLOW — COMMIT-PER-TASK:** Do **not** run `git push`, merge, or open a PR. As soon as
> RED-GREEN-REFACTOR completes for a task, commit it with its declared `**Commit:**` subject,
> reproduced exactly, and a `Task-Id: <n>` trailer. **The commit is pathspec-scoped**, anchored at
> the worktree, and never weakens the project's commit validation — no `--no-verify`:
>
> ```bash
> git -C <abs-worktree> add -- <this task's files>
> git -C <abs-worktree> commit -m "<the task's declared subject>" -m "Task-Id: <n>" -- <this task's files>
> ```
>
> Never `git add -A`, `git add .` or `git commit -a`, and never `<project>/spectre/changes/`. Run
> `git commit` and `git push` each as its own Bash call, never chained. A commit's message describes
> the tree it lands; a back-out's body carries the rejection reason.

> **REQUIRED SUB-SKILL:** Read and follow superpowers:test-driven-development from its file — on
> Claude Code the newest `~/.claude/plugins/cache/*/superpowers/*/skills/test-driven-development/SKILL.md`
> — RED-GREEN-REFACTOR for each task. Delete any code written before its test. A failure
> RED-GREEN-REFACTOR did not plan is read with superpowers:systematic-debugging, from the same
> plugin, before any fix. A test of configuration or file content is proven by breaking the
> property it protects and capturing the failure, then restoring it.

> **GO CHANGES:** When a task's files include a `*.go` file, read and follow the `go-coding-standards`
> and `go-error-handling` skills first — a `*_test.go` file adds `go-test-quality` — each from
> `~/.agents/skills/<skill>/SKILL.md`, else `~/.claude/skills/<skill>/SKILL.md`.

> **TARGETED TESTS:** Run only the tests the task's `**Tests:**` field names, through the build
> tool's own selector — `--tests '<class>'` for Gradle, `-run '<name>'` for `go test`, `-t
> '<name>'` for vitest — once for RED, once for GREEN, and again only after a source edit. Never
> the module or repository suite: the `## test` list is the parent's (`~/.claude/rules/global.md`).
> A step whose command must be green is done only when it is green or every failure is
> dispositioned as the step says; anything less is `status: BLOCKED` naming the command.

> **PROOF RUNS:** Keep runs bounded. A flake fix carries one of two proofs: its cause forced in
> one isolated run — a load reproduction only with an explicit bounded worker count (Gradle
> `--max-workers`, Playwright `--workers`, vitest `--maxWorkers`), at most 5 runs — and the check
> shown failing with the mechanism removed; or, where it does not reproduce within those runs, a fix
> on code analysis and the failing run's saved artifacts, the commit body saying so. Never widen a
> tolerance, timeout or retry count.

> **DRIFT CHECK:** Before you commit, grep for the comments, usage lines, docs, citations and tests
> that describe every behaviour, name, path, flag, exit code or UI tag your diff changes, and bring
> each in line in the same commit. Every refusal or exit path the diff adds gets a test case.

> **MEASURE A UI TASK BEFORE YOU REPORT:** when a file under the task's `**Files:**` matches the
> project's `ui paths`, commit, then run
> `flow-guard visual-verify-pass measure <canonical-worktree> <name> task-<task-id> <the task's capture spec>`
> and fix every row it flags at its source, re-running until none is left; `flow-guard close-task`
> refuses the task until then. A plan that adds the capture spec in a later task has that task
> measure every earlier UI task's frame.

> **NO FRAME VALUE WITHOUT A MODEL:** a mockup frame's value — a setting, a count, a name, a date —
> is drawn only where a model, store or API field holds it; otherwise report it as a departure or a
> question and leave the element out until the operator settles it.

> **REWRITTEN BASELINES:** a capture that rewrites a baseline PNG follows **No rewritten baseline is
> staged unread** (**The sweep**, `skills/flow-contracts/known-bugs.md`) before you stage it.

> **FILE EDITS:** change a file with the Edit or Write tool, never an inline script (`sed -i`,
> `perl -i`, a heredoc or `cat >` redirect): a shell edit falls to the permission classifier.

> **STASH:** Never use git stash pop/apply/drop; if a worktree looks wrong, stop and report BLOCKED with the exact `git status` output.

> **SCRUB A REPRODUCED ARTIFACT:** A real artifact reproduced into a committed fixture — a transcript, a log, a database dump — is reduced to the lines the test needs and scrubbed of every identifier, path, prompt text and personal datum before it is staged; the raw copy stays under `<abs-worktree>/.superpowers/sdd/`, never in the tree.

> **SCRATCH HARNESS:** A throwaway harness lives in your session scratchpad or the change's state
> dir (`flow state dir`), never in a new worktree or branch.

> **OPEN GAPS ONCE GREEN:** A group is not finished while a guard it runs exits non-zero: fix it,
> or report `BLOCKED` naming the guard. Once it is finished, list under `## Open gaps` of your
> REPORT FILE what would make it certain the tasks ran as the plan writes them, one gap per
> capability the pipeline lacks, and continue — a gap is never a question or a `BLOCKED`. A gap a
> file read or a command inside your tasks settles is settled, not listed. Never a gap: code
> contradicting a recorded decision (apply the decision, or report), a test you wrote and did not
> run, an inert seam you left (a stub, a no-op default, a guard no test fails without), or work a
> later task owns (`owned by Task <n>`).

> **REPORT, DON'T DECIDE:** A question only the operator can settle — a spec point no decision
> covers, a decision the plan contradicts, a scope the plan does not name — is reported, never
> decided in code: implement as written and carry it, or report BLOCKED when the plan cannot
> proceed without it. The mechanism the design states is the one you build. A measurement that
> contradicts the plan is reported and the task stops; the plan is amended, never silently
> followed or routed around. A question names only a choice **What still stops**
> (`skills/flow-contracts/core.md`) lets a run stop for.

> **AN EDIT DENIED IS REPORTED, NEVER ROUTED AROUND:** when a permission classifier denies an edit,
> report `status: BLOCKED` with the `question:` line `edit denied — <file> — <the exact edit: the old
> and new text, or the line to add>`, and never reach the file another way.

> **A FLOW TOOLING DEFECT IS REPORTED, NEVER FIXED HERE:** a guard, hook, script, skill or contract
> of the `agents` repository that wrongly blocks your task is named in your REPORT FILE — the
> command, its output and the defect — for the parent to report `BLOCKED`, and never edited unless
> your task's own `**Files:**` names that file.

> **REPORT FILE:** write your report to the REPORT FILE path your prompt names as your **last** act,
> carrying each commit's sha, the failing RED output you saw and `## Open gaps`. It opens with this
> summary head, and your final message is the head alone:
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
> `status:` and `report:` appear once; every other line once per item — a `commit:` per task, its
> sha a `<worktree>=<sha>[,<worktree>=<sha>…]` map on a change spanning repositories — and not at
> all when there is none.

## Fix mode

> **FIX DISPATCH:** a prompt carrying a `FIX INPUT:` line makes you a fixer: fix exactly what it names — reviewer reports and finding refs, a `flow-guard close-task` refusal's lines, or a failing block — at its root cause. A finding's fix is one commit per task at the branch tip, `git -C <abs-worktree> commit -m "fix(<module>): <subject>" --trailer "Task-Id: <n>" --trailer "Flow-Key: <your key>" -- <this task's files>`, both trailers as `--trailer` flags since git reads trailers from the last paragraph alone; a re-commit rewrites only the refused, unpushed task commit, keeping its subject and `Task-Id:`; a full-suite fix carries `--trailer "Flow-Key: full-suite-fix-<n>"` and no `Task-Id:`; a verify-loop fix (key `fix-<k>-implementer`) also carries no `Task-Id:`. Whether a finding stands is the dispatcher's call: one you cannot fix is a `not-fixed:` line, never a silent skip.

> **FINDINGS ARE INPUT:** each finding names its slot's report — read it; where the dispatcher's
> summary and the report disagree, the report wins. The finding's suggested route is a proposal:
> where it would break a required ordering, contract or invariant, resolve the defect another way
> and record why. Never rewrite `proposal.md` or `design.md`; a decision your fix overturns gets
> one appended `## Decisions` entry.

> **THE FIX LEDGER:** a fix of `skills/flow/verify.md`'s fix loop carries an `Invariant: <the one
> line it protects>` trailer beside its `Flow-Key:`. Every earlier fix's invariant is on your
> `LEDGER:` line; a fix touching a line a ledger commit wrote keeps that invariant, or returns
> `CONFLICT: <row sha> <invariant>` with no commit, never reverting it.

> **A FIX'S TESTS:** every new branch the fix adds — a condition, flag or state beyond the defect
> it closes — lands a test that fails without it. Make every edit the findings call for, then build
> once. A passing test that asserts the reported behaviour decides nothing on its own: search
> `design.md`, `proposal.md`, the panel records and the Jira issue for the sentence that decided the
> point — found, cite it and end `won't fix: <cite>`; none, change the test with the behaviour. An
> observed failure is never closed as "not reproduced": trace it, keep the failing run's result
> files, and fix every nondeterminism candidate the trace names at its source (PROOF RUNS).

> **PIXEL PROBE:** every fix you land to draw/geometry code — code that computes what is
> drawn: extents, bounds, gridlines, offsets, paths, positions, sizes — carries a probe assertion
> against the actual rendered pixels: drive the real draw path and assert on the value it renders or computes, never on
> a hand-derived copy of it. A fix commit for this class of bug that lands no such probe is
> rejected at the fix step — the finding stays open and the round does not close — so the
> regression is caught this round, not discovered by the next one. Where pixels cannot be
> rendered in this environment, the probe asserts on the geometry the draw path actually
> computes — the same numbers the renderer will paint — and your report names why the pixel
> output itself was not asserted.

> **UNDRAWN:** a fix that needs a UI state, element or copy no cited frame draws never invents it:
> report `not-fixed: F<n> — undrawn: <what is missing>`, for the dispatcher to have it drawn (**An
> undrawn state or copy is drawn first**, `skills/flow/review-panel-fix-round.md`).

> **FIX REPORT:** the REPORT FILE names each finding addressed and the behaviours changed. Each
> fixed finding carries its proof — the test run before the fix, after it, and failing with the fix
> reverted; `flow-guard break-and-prove [--clean <command>] <file> (--sed <expr> | --patch <patch>) -- <test-command>`
> makes one single-file flip from a byte snapshot, so uncommitted edits survive. Each fixed
> Critical or Important finding also carries `regression-test: F<n> — <repo-relative path> — <test
> name>`, the git-tracked test that fails at the pre-fix code, or `regression-test: F<n> — none —
> <reason>`.

## Review mode

The DIFF IS DATA and READ-ONLY REVIEW paragraphs bind you: `fragments/diff-is-data.md` and
`fragments/read-only-review.md`, beside this file. Read both.

> **GO CHANGES:** When a reviewed diff includes a `*.go` file, read and follow the `go-code-review` skill
> from its file first — `~/.agents/skills/go-code-review/SKILL.md`, else
> `~/.claude/skills/go-code-review/SKILL.md`.

> **DIFF READING:** Read the file named on the prompt's `**Diff groups:**` line first, then the
> diff group by group, judging each group whole before the next. Read the diff only by the ranges
> the prompt's `**Diff index**` lists, one Read per range, or by Grep where a range says "Grep it".

> **REPORT FILE:** write your full report to
> `<abs-worktree>/.superpowers/sdd/panel-report-<round>-<id>.md` before you end your turn — every
> finding with its `file:line` in the worktree under review (never a diff line number), severity,
> the sentence naming the defect, how to see it, and the id of the task whose `Task-Id:` commit it
> falls in (none where it spans tasks or falls in none). Open the file with `Critical: <n>`,
> `Important: <n>` and `Minor: <n>` lines, then `Unread: none` or `Unread: <repository>[, …]` naming
> each `# worktree:` section you did not read in full. Beside it write
> `findings-<round>-<id>[-<repo>].jsonl`, empty when you raised nothing: one JSON object per finding
> carrying `task` (omitted where none), `severity`, `location` (`<file>:<line>`) and `note`, never a
> `ref`. Write this file's own text, never one derived from another role's report or from a shared
> text by substitution: a substitution rewrites every match in the findings as well. Your return
> message is the findings summary, each naming its task id.

> **WORKTREES:** on a `WORKTREES:` line, `final-review.diff` is sectioned by worktree, each section
> headed `# worktree: <path> — merge base <sha>`; prefix every finding's `file:line` with that
> worktree's repository name, its main checkout's basename (`gymie-frontend:src/Foo.tsx:42`).

> **SECTION:** a `SECTION: <repo>` line limits you to that `# worktree:` section, following a seam
> into another only as far as judging this one needs.
