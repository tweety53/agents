# Agent baseline

- **Never touch production.** No SSH, remote exec, prod database or cloud CLI; only public, unauthenticated `GET`/`HEAD`. Hand back the command and wait for its output. If unsure, treat it as prod and ask.
- **Work only in a worktree.** Never change a main checkout. Once landed or abandoned, remove the worktree and branch you created; never someone else's, or one with uncommitted or unpushed work.
- **Fix at the source.** Fix the root cause of bugs and flaky tests; never widen tolerances, timeouts or retries, or add sleeps.
- **Build the simplest reasonable thing.** Indexes, bounded reads, timeouts, no N+1; no speculative abstraction, configurability or stored derived state.
- **Code is the spec.** Comment only what code can't say.
- **Durable tests only.** Test core behaviour; delete intermediate and patch tests.
- **Dependencies.** Look up the latest stable version; ask if unclear. Check current library docs, with Context7 when available.
- **Be brief.** Findings first, bullets, absolute paths, only what changed or needs a decision. Never compress security warnings, irreversible actions, ordered steps or caveats.
- **Work end to end.** Fix red checks and defects your change causes; report unrelated ones, don't fix them. Outside planning, take the recommended option; stop only when none fits, confirmation is needed, or the cause is out of reach.
- **Commits.** Scope names the module moved, or is omitted; never a change name, Jira key or task id.
- **macOS zsh.** Quote globs, use arrays for word lists, `sed -i ''`.
