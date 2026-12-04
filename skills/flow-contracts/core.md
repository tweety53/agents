# flow core contract

Every `/flow*` command loads this first; where a skill disagrees, this file wins.

## States and transitions

| State | Means |
|-------|-------|
| `STARTED` | Planning is under way, or the plan awaits implementation |
| `IN_PROGRESS` | The implementation is staged — the human gate: review the diff |
| `FINISHED` | Dropped, pushed, worktrees removed |

`/flow-interactive` writes no state record. The only flag is `/flow --base <branch>` on a creating
run; the argument is the change name, a description or Jira key, or fix instructions at
`IN_PROGRESS`.

| `/flow` at | Runs | Ends at |
|---------|------|---------|
| no state | creating run (`skills/flow/plan.md`) | `STARTED`, at the plan gate |
| `STARTED` | resumes planning, or implements the plan | `STARTED`, `IN_PROGRESS` with an open question, else integrate |
| `IN_PROGRESS` + other argument | fix run | unchanged; then integrate unless a question is open |
| `IN_PROGRESS`, bare or the name | integrate run | `IN_PROGRESS` (run 1) or `FINISHED` (run 2) |
| `FINISHED` | — | wrong-state handoff |

Integrate starts only from a fresh bare `/flow` (or `/flow <name>`), or from **Write
`IN_PROGRESS`** (`skills/flow/verify.md`). On a wrong state, stop: print the state, the expected
one and the suggested command.

## Stage marks

Passive records (`flow stage begin|end -command '<cmd>' -stage <key> [-outcome completed|stopped|failed] <name>`);
never branch on their exit code.

## Change record and worktrees

```bash
flow state get [-C dir] <name>
printf '%s' "$RECORD_JSON" | flow state set [-C dir] <name>   # re-emit fields you do not own
```

Fields: `state`, `branch` (`spectre/<name>`), `worktrees` (absolute path → merge-base sha, or `null`),
`jiraIssue`, `prUrl` (non-null: fixes are pushed), `updatedAt`, `updatedBy`.

- **Change name**: `flow state list -C <main-checkout>` (open changes only); one match is used, several asked.
- **Worktrees**: the record's `worktrees` keys, else `git worktree list --porcelain` on `refs/heads/spectre/<name>`; never guess a path, and an empty set is never a pass. Worktrees live at `<project>-worktrees/<name>`.
- **Change directory**: `<project>/spectre/changes/<name>/`, never committed.
- **Project config**: `<main-checkout>/.flow/project.md`, read with `flow-guard project-get <root> <key>`.
- **Workspace isolation**: when `.flow/project.md` declares `## workspace isolation` (resource table: `database`, `bucket`, `cache index`, `port`, `url`; command table: `create`, `remove`, optional `orphans`), before starting app stacks run `flow-guard prepare-workspace <worktree>`, export the `KEY=value` lines it prints, then run the `create` row from the worktree with `<id>` replaced by the printed `WORKSPACE_ID` (`<id_underscored>`: the same with `-` as `_`) — never a path or change name; `integrate-change cleanup` and `workspace-remove` run `remove` (and `orphans`) automatically.
- **Git & trailers** (`/flow`): parent pushes change commits to `origin`; task commits carry `Task-Id:`, non-task commits carry `Flow-Key:`.

## Auto-resolution

Past planning, take a **(recommended)** option unasked: list it with 🤖 under `**Decisions:**`,
record `flow record pass -round <round> -note 'auto-resolved: <question> → <option>'`, and on
`/flow` add a `## Decisions` entry in `design.md` (amending affected tasks). Re-ask only if the
same question for the same subject arises again outside a fix, re-review or re-verify round.
If a failure is already on the base, rebase onto `origin/<base>` (never merge). Never land with an
open mockup departure; capture any declared frame not yet captured.

## Handoff output

A summary (what changed and why, pairs, findings, commits, decisions, dev stack left running or
`no dev stack running`), then absolute paths, then `Next:` with the next command alone in a plain
fence, `/clear` above it at `IN_PROGRESS` or a planned `STARTED`. Nothing after it.
