# Guards and hooks

The pipeline never relies on an agent saying it behaved.

## Guards

A guard is a small program whose exit code is the verdict: the diff touches the UI or it does not,
the checks are green on this commit or they are not. Each is Go in `stats/internal/guard/` with its
test beside it, run as `scripts/flow-guard <name>`; the header comment of a guard's source file is
canonical for its arguments and exit codes. Nothing is installed: the first call builds the binary
from the checkout and later calls reuse it.

Every guard run is recorded, with whether it passed, fired or could not answer, and the dashboard's
**Flow guards** view ranks them ([Dashboard](dashboard.md)).

Canonical: the `## flow-guard` section of [`stats/README.md`](../stats/README.md).

## Hooks

Hooks run inside Claude Code itself, before or after a tool call:

- `dispatch-tracker` denies a dispatch missing the baseline pointer and a fork in a flow session,
  records each dispatch's row when it starts, and ends it when the subagent stops.
- `block-unsafe-commands` is a word check: it denies an edit, and a `git commit/add/reset/checkout/restore/stash/
  merge/rebase/rm/mv/clean/cherry-pick/revert/am/apply/switch` (whole words, so `merge-base` passes), on a main
  checkout's default branch, a `git stash pop/apply/drop/branch` naming no `stash@{N}`, and a `git worktree add`
  whose target is relative, holds `~` or a variable, or lies inside a main checkout. Backslash-newline
  continuations are joined before the words are read.

Each is `flow-guard hook <name>` (`stats/internal/guard/hook/`), run through the
`~/.claude/hooks/flow-guard-hook` binary `setup.sh` builds from `stats/cmd/flow-guard-hook`. `setup.sh` prints the snippet that
registers them; it registers them for you only when run as `./setup.sh global --register-hooks`,
which also removes the registration of a hook since deleted. A registration naming no hook
lets the event through.
