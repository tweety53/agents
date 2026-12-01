# The change record — internals

How the CLI and daemon behind **The change record** (`skills/flow-contracts/core.md`) keep the record: the project key, the transport field and write ordering. The CLI keeps no local copy: with flowd unreachable every `flow` write exits 1 and records nothing.

## The project key

`<project-key>` = `<basename of main checkout>-<first 8 hex of sha1 of the main checkout's absolute path>` — e.g. `myrepo-3f9a1c02`. The basename keeps it readable; the hash makes two same-named repos in different directories unambiguous. It is the same key `flow state get`/`set` send the daemon, so every caller addresses one record under one key.

**Resolving the main checkout is load-bearing.** `git rev-parse --show-toplevel` returns the *worktree* root when run inside a worktree, which would give apply (in a worktree) and review (in the main checkout) two different keys for the same change. Always resolve via `--git-common-dir`, which points at the **main** repo's `<project>/.git` from anywhere, including inside a worktree:

```bash
MAIN_CHECKOUT="$(cd "$(dirname "$(git rev-parse --git-common-dir)")" && pwd -P)"
PROJECT_KEY="$(basename "$MAIN_CHECKOUT")-$(printf '%s' "$MAIN_CHECKOUT" | shasum | cut -c1-8)"
```

The CLI performs this derivation itself (`flow state get`/`flow state set` resolve it from `-C
dir`, or the working directory). It is stated here because it is what makes every caller agree on one
identity for one change.

**The path is resolved through symlinks — physical resolution, not the raw one — and that is
load-bearing rather than incidental.** Git records a worktree's pointer back to its main checkout
as an **already-resolved** real path, while a naive resolution of the main checkout side preserves
whatever symlinked route the operator arrived by. Without resolving both sides the same way, the
identical repository yields **two different project keys** depending on which side asks — the
exact split this section exists to prevent, reappearing one level down.

Anything else deriving this key — a command, a script, or a program — resolves symlinks the same
way. A project reached through a symlinked path (a symlinked home directory, a synced folder, a
hand-made checkout symlink) otherwise splits its records between two keys the moment two mechanisms
disagree.

**`state set` also accepts, and the CLI itself injects, a `mainCheckoutPath` field** that bootstraps
the daemon's project row on a change's first write. It is transport-only: it is never part of this
record's own vocabulary, never appears in `state get`'s output, and no skill supplies it — the CLI
adds it from the same main-checkout resolution described above.

## Write ordering

The instant this ordering rests on comes from a single writer — the CLI stamps it (`updatedAt`
under **The record** above) — so every live write is ordered by one clock at one precision.

**This same refusal covers a benign duplicate** — a write identical to one already accepted, being
retried — because the store cannot tell a superseded write from a harmless repeat of the current
one from the error alone: both carry a `state`/`updatedAt` pair no later than what is already
stored. Both are safe to drop without further action.

## A change spanning repositories

```json
"worktrees": {
  "/Users/tweety53/Projects/agents-worktrees/<name>": "5ee4c9a…",
  "/Users/tweety53/Projects/other-worktrees/<name>": "b31f7c2…"
}
```
