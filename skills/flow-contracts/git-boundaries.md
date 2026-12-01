# Git boundaries

Which git actions each command may take, and the branch backup. The guarded commit chain is
`skills/flow-contracts/git-boundaries-commit-chain.md`.

## Git boundaries

| Command | Condition | Allowed git actions |
|---------|-----------|---------------------|
| `/flow`'s creating run | — | **Creates the worktree and pushes its empty branch**, nothing else |
| `/flow`'s implement phase | from `STARTED`, or at `IN_PROGRESS` with no `prUrl` | **Commits each task or fixup, pushing after each** — no merge or PR |
| `/flow`'s implement phase | at `IN_PROGRESS`, `prUrl` recorded | **Commits and pushes `--force-with-lease`** to the PR branch |
| bare `/flow` | run 1 | **Reshapes** every commit since the merge base into the implementation commit, then pushes `--force-with-lease`, then opens a PR or fast-forwards `<base>` (**The routes**, `finish-contract-run1.md`) |
| bare `/flow` | run 2 | **Commits and pushes nothing**: removes worktrees and branches, fast-forwards the main checkout (`finish-contract-run2.md`) |

**No command writes the main checkout** — every write, stage, commit and push happens in a worktree,
save run 2's fast-forward, which `flow-guard refresh-main-checkout` refuses whenever it could lose
anything.

**A worktree path is always absolute**, the main checkout's sibling — the same holds for any other
repository's `-worktrees` sibling: `git -C <project> worktree add <project>-worktrees/<name> …` as a
command of its own, every path written out. The `block-unsafe-commands` hook refuses a relative or
variable target, or one inside a main checkout, in a Bash command's own text; it does not read `sh -c` or `bash -c` strings, `eval`, subshells, programs
run by `python` or `node`, or scripts, so those forms are never used for it.

**`<project>/spectre/changes/` — `link.md` included — is never staged or committed.** The implement
phase clears it from the index before staging with it excluded. Never force-add.

**Every `git add` and `git commit` runs as `git -C <abs-worktree>`, and a commit names its paths**
(`git commit -m "<subject>" -- <paths>`) wherever the run knows them; the guarded commit chain's
`add -A` is the one exception.

## Branch backup

A change's branch is on the remote from the moment its worktree exists (`git push -u origin
<branch>`), and every commit a run makes is pushed by the parent call that made it — save a
`flow-guard close-task` task commit, pushed at `flow.implement`'s end and before any stop (**Push at
the stage boundary**, `skills/flow/implement.md`), and a visual-verify commit in a `regression
checkout`, carried by integrate's push. A lost worktree is rebuilt from `origin/<branch>`. Pushes are
plain, save integrate's reshape and a base-sync rebase, which push `--force-with-lease`.

## Commits outside every task

**Commits outside every task carry a `Flow-Key:` trailer** — the parent's full-suite fix, a fix's
implementer (`fix-<k>-implementer`), a panel fix, the `minor-fix` commit, `flow.verify`'s capture
commit, the brainstorm's handoff-asset commit, integrate's implementation commit — as `-m "Flow-Key:
<key>"`, the dispatch key its round is recorded under (`full-suite-fix-<n>`, `panel-fix-<round>`) or,
where the stage records no such row, the stage key (`flow.review`, `flow.verify`, `flow.plan`,
`flow.land`). A task's own commit carries `Task-Id:`.

**Never restore a path that carries unstaged edits** with `git checkout -- <path>` or `git restore`;
restore a mutation-flipped file with `flow-guard break-and-prove`.

**A commit's message describes the tree it lands**, naming an abandoned attempt only as abandoned,
with why. **A back-out's commit body carries the rejection reason**: what was wrong and what would
have to change for the design to come back.
