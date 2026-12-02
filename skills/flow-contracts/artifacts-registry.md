# Temporary artifacts registry

Every artifact the pipeline creates and what removes it — the one place a cleanup rule is stated.
An artifact no row accounts for is a registry defect, fixed by adding its row. **Run 2 — cleanup**
(`skills/flow/land.md`) is the procedure for the rows removed at run 2, not a second statement
of the rule.

## Temporary artifacts registry

| Artifact | Created by | Location | Removed by |
|----------|-----------|----------|-----------|
| Diffs, panel slot reports, brainstorm design doc | implement phase, review panel, creating run | `<abs-worktree>/.superpowers/sdd/` | with the worktree, at run 2 |
| SDD ledger, panel record, state record | implement phase, every command | the store | never — the terminal record |
| Rendered ledger and panel record | `flow record render` | the canonical worktree's `.superpowers/sdd/`, never committed | with the worktree, at run 2 |
| Self-review context bundle | run 1 (**Run the self-review pass**, `skills/flow/land.md`) | `<abs-worktree>/.superpowers/sdd/<name>/self-review-context.md`, never committed | saved to flowd at cleanup; with the worktree |
| Proposal artifact source (older changes only) | nothing now | the state directory | run 2, unconditionally, disclosed |
| Worktree | kickoff | the `worktrees` keys | run 2 |
| Local branch | implement phase | the repository | run 2, `git branch -d` |
| Remote branch | run 1 | `origin` | run 2 |
| Change directory | creating run | `<project>/spectre/changes/<name>/`, gitignored; `tasks.md` saved to flowd at cleanup | with the worktree |
| Workspace database and bucket (isolation only) | the project's `create` command | the shared data services | run 2, the project's `remove` command |
| Claimed cache index | implement phase, by probing | a shared cache index | nothing — never guess an index to sweep |
| Mutation's throwaway worktree copy | review panel | `<worktree>-<slot>-<round>` | the panel, right after the slot closes |

The workspace row exists only for a project declaring `## workspace isolation`; its resources and
derivations are **What the id derives** (`workspace.md`). The claimed cache index is never
written into the state record and the project's `remove` command never touches it; guessing an index
to sweep risks flushing another workspace's.
