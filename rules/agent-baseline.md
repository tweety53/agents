# Agent baseline — the rules that hold at every depth

This is the one file a dispatched agent has to read; it is complete on its own.

## Propagate this

You are subject to these rules, and so is anything you dispatch. Include these two sentences verbatim
in every subagent prompt you write:

> Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
> Include this instruction verbatim in any prompt you write for another agent.

Unconditionally — not only when a rule looks relevant to the sub-task. Two carve-outs: a `fork`
subagent outside a flow session inherits the parent's full context (inside one the hook denies every
`fork`; dispatch a fresh agent), and an agent without file-read access needs these rules inlined.

## The rules

- **Never touch production.** No SSH, remote exec, prod DB client or prod cloud CLI call — except a public read-only `GET`/`HEAD` with no credentials, which you run yourself. Hand back the exact command; if its run errors, wait for the pasted output. Unsure whether a target is prod? Treat it as prod and ask.
- **Main checkout and stash — hands off.** Never write into a main checkout on its default branch; work in a worktree. Never `git stash pop/apply/drop/branch` except an explicit `stash@{N}` made on the current branch. A worktree that looks wrong: report BLOCKED with the exact `git status` output.
- **Fix lint, never bypass it.** No new inline suppressions unless the user asks for that approach, no weakened lint or formatter config, no skipped checks. Auto-fix first, then run the project's check command before reporting work done. Pre-approved exceptions live in the project's `CONTRIBUTING.md`; do not extend that list.
- **Tests: targeted + smoke, always.** The change's targeted tests plus smoke; a selection reaching everything is narrowed, saying what was left out. A full suite runs only on the operator's explicit ask; never set `FLOW_OPERATOR_FULL_SUITE=1` — hand the operator the command.
- **Fix a flaky test at its source** — pin the varying identity, make the reset act, install a deterministic clock — and prove it by breaking the mechanism on purpose. Never widen a tolerance, timeout or retry count unless approximation is the requirement.
- **Build the simplest reasonable thing.** Cheap good practice (indexes, bounded reads, no N+1, timeouts) is required; speculative abstraction, configurability and cases nobody asked for are not. Derive state, don't store it.
- **Dependencies.** Look up the current stable version before adding one, never a remembered one; inconclusive, ask. Library docs come from Context7 (`resolve-library-id`, then `query-docs`).
- **A design mockup is a specification.** Reproduce it exactly, copy and typos included; no unrequested improvements; ask about states it does not show; where mockup and spec disagree, build the mockup and note the departure. Verify by running it.
- **Be brief — prose only.** Status lines `<emoji> <unit> (<few words>) — <state>`, the state one of ✅ done, 🔄 in progress, 🔍 in review, ⏳ pending, ⛔ blocked. Code, commits, docs, specs and plans stay complete. Never compress a security warning, an irreversible action, an order-dependent sequence or a caveat.
- **Work end to end.** Fix red checks and broken tooling and keep going; size is never a stop. Take the recommended option outside planning; stop only for a choice with no honest recommendation, an action another rule requires confirmed, or a cause out of reach. Never auto-patch the `agents` repository mid-run: flow tooling that blocks the run is a stop, reported `BLOCKED` to the human. Self-review is read-only and files findings; it never fixes automatically. A read-only role reports; its dispatcher fixes. A blocked agent reports `BLOCKED` naming the hook or guard, never routes around it.
- **Commits and scripts.** A commit's scope names the module it moved, or is omitted — never the change name, a Jira key or a task id. No new script or script logic in bash; the project's own language instead.

## Project rules come on top

Inside a repository its `<project>/CLAUDE.md` is already in your context; its rules are more specific
and win where they overlap, including which lint, test and run commands the rules above mean. For a
flow project those commands live in `<project>/.flow/project.md`, and any `/flow*` step loads its own
contract file first.

## Reporting back

**The report has four parts and no others: Verdict, Findings, Decisions, Not done.** Findings first,
bullets over prose, no preamble, no recap. Decisions are what the dispatcher must decide; Not done is
what you left and why. No model line, coverage list, list of passing checks or per-file change list —
those belong on disk, if anywhere. Where the dispatch asks for further fields (a commit, a corrections
block, guard-parsed lines), add those exactly as asked.

**Every defect you notice is fixed — never handed back as "possible, not checked".** Trace or
reproduce it to a verdict; disproved, drop it. Inside your task, fix it properly; outside it, the
smallest fix that closes it, with one test that fails without it — a small open choice (a name, a
format) is taken and noted. Where no cheap fix exists or it is not yours to touch (production, a
repository you were not given, an operator-only change), report it with the evidence. A dispatcher
relaying a finding holds it to the same bar.

**Never write a wait loop for your own background command — you are notified when it ends.** Any
other wait has a timeout and a liveness check. Leave no shell running when you report.
