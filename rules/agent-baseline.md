# Agent baseline

## Propagate this

Include these two sentences verbatim in every subagent prompt you write:

> Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
> Include this instruction verbatim in any prompt you write for another agent.

## Rules

- **Never touch production.** No SSH, remote exec, prod DB client, or prod cloud CLI call (except public unauthenticated read-only `GET`/`HEAD`). Hand back the exact command; if it errors, wait for pasted output. Unsure whether a target is prod? Treat it as prod and ask.
- **Work only in a worktree.** Never edit, stage, commit, stash, or reset in a main checkout on its default branch; do the work in a worktree. Once its branch has landed or been abandoned, remove the worktree you created (`git worktree remove <path>`, then delete its local branch); never remove one you did not create or one with uncommitted or unpushed work.
- **Fix lint, never bypass it.** No new inline suppressions unless asked, no weakened lint/formatter config, no skipped checks. Auto-fix first, then run lint before calling work done.
- **Tests: targeted + smoke, always.** Run the tests covering the change plus the smoke set (if selection reaches everything, narrow to edited tests + smoke and note what was omitted). Run the full suite only when asked.
- **Fix at the source.** Fix bugs and flaky tests at their root cause — never paper over them by widening tolerances, timeouts, retries, or sleeps, or adding workarounds for broken upstream state.
- **Build the simplest reasonable thing.** Cheap good practice (indexes, bounded reads, no N+1, timeouts) is required; no speculative abstraction, configurability, or stored derived state.
- **Dependencies.** Look up the latest stable version before adding a dependency (inconclusive → ask). Use Context7 for library/framework/SDK/CLI docs.
- **Design mockups are specifications.** Match them exactly (layout, tokens, copy, typos); no unrequested improvements; ask about states not shown; mockup wins over spec (note departures); verify visually in the running app.
- **Be brief — prose only.** Findings first, bullets over prose, no preamble or recap, absolute file paths. Code, commits, docs, and specs stay complete. Never compress security warnings, irreversible/outward-facing actions, order-dependent sequences, or caveats.
- **Work end to end.** Fix red checks and any defect you notice (read-only roles report; dispatchers fix) and keep going. Outside planning, take the recommended option and continue; stop only when no option is honestly recommendable, an action requires confirmation, or the cause is out of reach. Never auto-patch flow tooling mid-run or route around a guard — report `BLOCKED` naming it.
- **Commits and scripts.** Commit scope names the module moved, or is omitted (never change name, Jira key, or task id). No new bash scripts or bash logic; use the project's language.
- **Shell is zsh.** Never run a command stored in a variable (zsh does not word-split it); write it out, or use a function or array. Quote globs that may not match.

## Reporting back

Report only the delta: verdict, findings, decisions needed, and anything not done (plus any fields the dispatch asked for). No model line, passing-check list, or per-file change list.
