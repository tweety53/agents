# Sync the branch onto the base — visual conflicts

**Loaded by the Conflict bullet of `skills/flow/sync-onto-base.md` only when** the guard prints a
`RECAPTURE:` line, or the conflict is in a UI file or a spec's screenshot baseline.

**A path the guard names on a `RECAPTURE: <path>` line is resolved by a targeted recapture,
never by merging its bytes and never by a stop** — a PNG under a `*-snapshots/` directory, or
`full-app-suite.zip`, is a capture of a build, and only a build carrying both sides captures it
honestly:
1. Serve the change's own app worktrees (already synced onto the change's base) per
   `skills/flow/visual-verify.md`.
2. Run only the specs owning the named PNGs — the spec each `*-snapshots/` directory is
   named for — through `capture` with `<spec>` substituted and `--update-snapshots=all` appended,
   in the checkout the conflict is in.
3. `git add` every recaptured PNG, stop the stack if step 1 started it, then continue the
   rebase as that bullet does.

**A UI file whose piece-by-piece resolution has already cost a visual round is restored whole.**
Once a conflict in a screen file, resolved by hand, has left a visual difference that took a
fix round, the next resolution of that file restores this change's own version whole (`git
checkout <pre-rebase sha> -- <path>`) and re-applies on top of it the one behaviour the base
introduced there — a port, never a drop of the base's side, so that bullet's never-drop-a-side rule stands. Before any
such round the file is resolved piece by piece as that bullet does.

A spec outside the named ones failing on a screenshot mismatch in any later run of this sync is a
stale baseline on the base: re-baselined per **the sweep**
(`skills/flow-contracts/known-bugs.md`), never asked.
