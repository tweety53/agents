# Workspace and git boundaries

**This file is canonical for workspace isolation and for every git boundary of `/flow`.** Skills,
guards and projects cite it by name and never restate it; where they disagree, this file wins.
`flow-guard prepare-workspace` (`stats/internal/guard/gitops/prepareworkspace.go`) implements the
isolation half.

## Workspace isolation

**What is isolated is the logical resource, never the service that holds it** — a database in the
shared server, an index in the shared cache, a bucket in the shared object store. The services, their
container names, host ports and runtime configuration are never changed.

### The workspace id

**An apply worktree has a workspace id; the main checkout has none.** It is derived from the change
name alone — deterministic, never recorded in the change record, never negotiated: no registry, no
lock. Every step is over the name's UTF-8 bytes:

1. **The digest** is the first four characters of the lowercase hex **SHA-256** of the **full**
   change name's UTF-8 bytes, no trailing newline.
2. **The normalised name** maps each byte to one character: `A`–`Z` lowered by 32, `a`–`z` and
   `0`–`9` kept, every other byte a single `-` (so `İ` is `--`; runs are not collapsed).
3. **The prefix** is the longest leading run of whole `-`-separated segments of the normalised name
   joined to at most 12 characters — the first segment's first 12 when it alone is longer — with
   every trailing `-` removed.
4. **The id** is `<prefix>-<digest>`: `kan-15-parallel-flow-task-lanes` → `kan-15-fb13`,
   `Demo_X` → `demo-x-5197`, `İstanbul-test` → `--stanbul-6b8a`.

### What the id derives

- **A database name**, `-` replaced by `_` throughout (`<id_underscored>`, `kan_15_fb13`), a legal
  unquoted SQL identifier;
- **a bucket name**, a project prefix and the id verbatim;
- **a port block**, one offset `(16#<digest> % 400 + 1) * 10` (2760 for `fb13`), exported as
  derived with no free check and never reassigned.

A project names each variable and its default per **Project configuration — workspace isolation**
(`skills/flow-contracts/project-configuration-isolation.md`). The ports bound are printed in the
implement phase's handoff as the worktree's resolved URLs. **A held port is relayed, never
resolved**: the stage starting the stack prints the bind refusal verbatim and ends at
`IN_PROGRESS` — never retrying, picking another port, or stopping the holder.

### The cache index

**The cache index is claimed by probing, never derived**, and the claim is written inside the cache
under an entry naming the workspace, so the next probe sees it. It is taken atomically — an
operation that fails when the entry exists, never a read then a write — and an index found holding
other keys once claimed is given back, removing the claim and **nothing else**. **Index 0 is never
claimed** (the main checkout's default). A run with no free index names every index and its holder
and stops; it never shares. There is no expiry; the index is not stable across restarts, so nothing
that must survive one is kept there. Nothing is released at finish (**Temporary artifacts
registry**, `skills/flow-contracts/artifacts-registry.md`).

### The empty id

**Every derived value resolves to the project's declared default when the id is empty** —
`${VAR:-<base>}`, the base today's literal value. The main checkout is the empty-id case, and so is
every project declaring no isolation, everywhere, unreported. Isolation in an apply worktree is
automatic, never opt-in.

**A dropped row refuses in an apply worktree.** A malformed row (**Project configuration —
workspace isolation**) is reported by name and dropped, never repaired. In the main checkout the
default it would fall back to is correct and nothing changes; in an apply worktree that default is
the **shared** resource, so the run reports the row, the failing cell and the shared value it
declines, and stops before starting anything that reads the variable — neither exporting the default
nor leaving it unset. The refusal keys on the drop, never on the resource kind: a dropped `url` row
refuses as a dropped `database` row does.

### Creation and cleanup

Resources are created on demand, the first creation reported once; a new database is brought up by
the project's own migration and seeding path, never copied. At finish each is removed by the
project's declared command, given the workspace id (**Temporary artifacts registry**); a service not
running is reported and skipped, and an absent artifact is a success.

## Git boundaries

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
file is restored by `flow-guard break-and-prove`. **A commit's message describes the tree it
lands**; a back-out's body carries the rejection reason and what would bring the design back.

### Branch backup

A change's branch is on the remote from the moment its worktree exists (`git push -u origin
<branch>`), and every commit is pushed by the parent call that made it — save a `close-task` task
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
