# Git boundaries

**This file is canonical for every git boundary of `/flow`.** Skills, guards and projects cite it by
name and never restate it; where they disagree, this file wins.

| Command | Condition | Allowed git actions |
|---------|-----------|---------------------|
| `/flow`'s creating run | — | **Creates the worktree and pushes its empty branch**, nothing else |
| `/flow`'s implement phase | from `STARTED`, or at `IN_PROGRESS` with no `prUrl` | **Commits each task or fixup, pushing after each** — no merge or PR |
| `/flow`'s implement phase | at `IN_PROGRESS`, `prUrl` recorded | **Commits and pushes `--force-with-lease`** to the PR branch |
| bare `/flow` | run 1 | **Reshapes** every commit since the merge base into the implementation commit, pushes `--force-with-lease`, then opens a PR or fast-forwards `<base>` (**Run 1 — commit and land**, `skills/flow/land.md`) |
| bare `/flow` | run 2 | **Commits and pushes nothing**: removes worktrees and branches, fast-forwards the main checkout (**Run 2 — cleanup**, `skills/flow/land.md`) |

**No command writes the main checkout** — every write, stage, commit and push happens in a worktree,
save run 2's fast-forward, which run 2's refresh (`flow-guard integrate-change cleanup`) refuses whenever it could lose
anything.

**A worktree path is always absolute**, the main checkout's `-worktrees` sibling: `git -C <project>
worktree add <project>-worktrees/<name> …` as a command of its own. The `block-unsafe-commands` hook
refuses a relative or variable target, or one inside a main checkout, in a command's own text; it
does not read `sh -c`/`bash -c` strings, `eval`, subshells or scripts, so those forms are never used
for it.

**`<project>/spectre/changes/` — `link.md` included — is never staged or committed**, never
force-added. **Every `git add` and `git commit` runs as `git -C <abs-worktree>` and names its
paths** (`-- <paths>`); the guarded commit chain's `add -A` is the one exception. **Never restore a
path carrying unstaged edits** with `git checkout -- <path>` or `git restore`; a mutation-flipped
file is restored by reversing the edit. **A commit's message describes the tree it
lands**; a back-out's body carries the rejection reason and what would bring the design back.

### Branch backup

A change's branch is on the remote from the moment its worktree exists (`git push -u origin
<branch>`), and every commit is pushed by the parent call that made it — save a task
commit, pushed at `flow.implement`'s end and before any stop (**Push at the stage boundary**,
`skills/flow/implement.md`), and a visual-verify commit in a `regression checkout`, carried by
integrate's push. A lost worktree is rebuilt from `origin/<branch>`. Pushes are plain, save
integrate's reshape and a base-sync rebase, which push `--force-with-lease`.

### Commits outside every task

**Commits outside every task carry a `Flow-Key:` trailer** — the full-suite fix, a fix's
implementer, a panel fix, the `minor-fix` commit, `flow.verify`'s capture commit (`flow.visual-verify`), the brainstorm's
handoff-asset commit, integrate's implementation commit — the dispatch key its round records under
(`full-suite-fix-<n>`, `panel-fix-<round>`) or, with no such row, the stage key (`flow.review`,
`flow.verify`, `flow.visual-verify`, `flow.plan`, `flow.land`). A task's own commit carries `Task-Id:`.

### The guarded commit chain

Run by land's run 1 (**Run 1 — commit and land**, `skills/flow/land.md`) and by **Stage**
(`skills/flow/verify.md`) when the record holds a `prUrl` — one `&&` chain, an empty commit skipped:

```bash
git -C <abs-worktree> add -A -- . \
  && { git -C <abs-worktree> diff --cached --quiet \
       || git -C <abs-worktree> commit -m "<type>(<module>): <what the implementation does>"; }
```

`<module>` is the module carrying the change's substance, or a broader area, never a list; at
integrate the message also lists anything the operator integrated over. `spectre/changes/` stays out
by the ignore file alone. A skipped commit is reported; **a commit a hook rejects is a git failure:
report git's output and stop.** **A planning path that is a tracked symlink stops the run**: `git add
-A -- .` exits 128 with `fatal: pathspec … is beyond a symbolic link`, staging nothing — report it,
name the path and stop at `IN_PROGRESS`; the fix is making it a real directory, never a workaround.
