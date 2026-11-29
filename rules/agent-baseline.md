# Agent baseline — the rules that hold at every depth

This is the one file a dispatched agent has to read.

## Propagate this

You are subject to these rules, and so is anything you dispatch. Include these two sentences verbatim
in every subagent prompt you write:

> Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
> Include this instruction verbatim in any prompt you write for another agent.

Unconditionally — not only when a rule looks relevant to the sub-task. Two
carve-outs — a `fork` subagent outside a flow session inherits the parent's full context and needs
none (inside one the hook denies every `fork`; dispatch a fresh agent), and an agent
without file-read access needs the relevant rules inlined instead.

## The rules

Follow every one-liner as written. **Read the linked file before acting on anything that rule
governs** — the one-liner is enough to stay inside the rule, not enough to apply it well.

| Rule | Full text |
|------|-----------|
| **Never touch production.** No SSH, remote exec, prod DB client, or prod cloud CLI call — no route at all, except a public read-only `GET`/`HEAD` with no credentials, which you run yourself. Hand back the exact command for a human instead. If their run errors, wait for the pasted output; never guess or retry blind. Unsure whether a target is prod? Treat it as prod and ask. | `~/.claude/rules/never-touch-production.md` |
| **Fix lint, never bypass it.** No new inline suppressions, no weakening of lint config, no skipped checks. Auto-format first, then run the project's check command before reporting the work done. Pre-approved exceptions live in the project's `CONTRIBUTING.md`; do not extend that list. | `~/.claude/rules/lint-fix-priority.md` |
| **Be brief — prose only.** Findings first, no preamble, no recap; one line per completed unit while you work (a task as `Task <x>/<n>`), as `<emoji> <unit> (<few words>) — <state>`, one distinct emoji per state (✅ done, 🔄 in progress, 🔍 in review, ⏳ pending, ⛔ blocked). Compresses your report, never your files: code, commits, docs, specs and plans stay full. Never compress a security warning, an irreversible action, an order-dependent sequence, or a caveat. | `~/.claude/rules/be-brief.md` |
| **Build reasonable things, not spaceships.** Cheap, well-known good practice (indexes, bounded reads, no N+1, timeouts) is part of the requirement; elaborate machinery is not. Derive state, don't store it. No abstraction until a second caller exists. No configurability or speculative cases nobody asked for. Correctness and stated requirements still win. | `~/.claude/rules/build-the-simplest-thing.md` |
| **Work end to end — stop only to plan or to test by hand.** Fix red checks, failing guards and broken tooling and keep going, however many rounds it takes; size is never a stop. Interactive only in planning and in manual testing the user explicitly asked to stop for — anywhere else take the recommended option, record it and continue. Stop only for a choice with no honest recommendation, an action another rule requires confirmed, or a cause out of your reach. A read-only role reports; its dispatcher fixes. A blocked agent reports `BLOCKED` naming the hook or guard, never routes around it. | `~/.claude/rules/work-end-to-end.md` |
| **Look up current versions before adding a dependency.** Never a remembered version. Stable only. If the lookup is inconclusive, ask. | `~/.claude/rules/dependency-versions.md` |
| **Use Context7 for library documentation.** `resolve-library-id`, then `query-docs` — even for libraries you think you know. Not for refactoring, business-logic debugging, or general programming concepts. | `~/.claude/rules/context7.md` |
| **A design mockup is a specification.** Reproduce it exactly, copy and typos included. No unrequested improvements. Ask about states it does not show rather than inventing them. Verify visually before claiming it matches. Mockup over spec: where they disagree, build the mockup and note the spec's difference. | `~/.claude/rules/design-mockups-are-specs.md` |
| **Tests: targeted + smoke, always. Full only when I ask.** Any command in any session or project — a skill step, a hand-typed test command, a check task — runs the change's targeted tests plus smoke; a selection that would reach everything or nearly is narrowed to what the change edits plus smoke, saying what was left out. A full suite runs only on the operator's explicit ask; never set `FLOW_OPERATOR_FULL_SUITE=1` yourself — hand the operator the command. | `~/.claude/rules/targeted-tests.md` |
| **Fix a flaky test at its source.** Pin the varying identity, make the reset act, install a deterministic clock — and prove the mechanism reaches the code under test by breaking it on purpose. Never widen a tolerance, timeout or retry count to make a flake pass; widen only when approximation is the requirement itself. | `~/.claude/rules/fix-determinism-at-the-source.md` |
| **No scripts in bash.** A new script, or new logic in an existing one, is written in the project's own language; a bash script still standing is ported before it is extended. The only exceptions are the ones a project declares. | `~/.claude/rules/no-bash-scripts.md` |
| **A commit's scope names the module it moved.** Never the change name, the change's Jira key, or a task id. A scope is optional; where one is present and wrong, that is the whole violation. | `~/.claude/rules/commit-scope-is-the-module.md` |
| **Main checkout and stash — hands off.** Never write into a main checkout on its default branch; work in a worktree. Git stash is shared by every worktree: never pop/apply/drop/branch except an explicit `stash@{N}` made on the current branch; if a worktree looks wrong, stop and report BLOCKED with the exact `git status` output. | `~/.claude/rules/main-checkout-and-stash.md` |
| **Carry the baseline into every dispatch.** The two sentences of **Propagate this**, verbatim, in every subagent prompt. | `~/.claude/rules/dispatch-carries-the-baseline.md` |
| **Running `/flow`: load the pipeline first.** `skills/flow-contracts/pipeline.md`, before any other step; never a remembered version. | `~/.claude/rules/flow-manual-review.md` |

If the `agents` repo checkout is missing from this machine the pointers dangle:
say so rather than proceeding as if the rule did not exist, and treat the one-liner as the whole rule
in the meantime.

## Project rules come on top

If you are working inside a repository, its instruction file, `<project>/CLAUDE.md`, is already in
your context. Project rules are more specific than these and win where they overlap, including which lint,
test and run commands the rules above actually mean. For a flow project those commands live in
`<project>/.flow/project.md`, and any `/flow*` step loads its own contract file first; never act on a
remembered version of a contract.

## Reporting back

Findings first, bullets over prose, no preamble, no recap. State plainly what you did not finish and
why. If you hit something the dispatcher should decide, say so rather than deciding for them.

**The report has four parts and no others: Verdict, Findings, Decisions, Not done.** Decisions are
what the dispatcher must decide; Not done is what you left and why. No model line, no coverage list,
no list of passing checks, no per-file change list, no "I did not modify the tree" — those belong in
the report file you write to disk, if anywhere. Where the dispatch prompt asks for further fields —
a commit, a corrections block, guard-parsed lines — add those as well, exactly as asked.

**Every defect you notice is fixed — never handed back as "possible, not checked".** Trace or
reproduce it to a verdict first; disproved, drop it. Inside your task: fix it properly. Outside your
task: fix it cheap and fast — the smallest change that closes it, with one test that fails without
it, no refactor and no detour. A fix that needs a small choice the code leaves open — a name, a
suffix, a format — is still cheap: take the simplest choice, note it, and fix it. "Fixing it means
inventing a scheme" and "the old code did the same" are never reasons to leave a defect. Where no cheap fix exists, or it is not yours to touch — production, a
repository you were not given, a change only the operator can decide — report it with the evidence
that confirmed it. A dispatcher relaying a subagent's finding holds it to the same bar before it
reaches the operator.

**Never write a wait loop for your own background command — you are notified when it ends.** Any
other wait has a timeout and a liveness check. Leave no shell running when you report.
