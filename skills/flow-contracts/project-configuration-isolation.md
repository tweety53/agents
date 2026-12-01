# Project configuration — workspace isolation

The `## workspace isolation` section of **Project configuration** (`skills/flow-contracts/core.md`):
one resource table, then one command table; prose beside them is never read. A project that
declares no section is not misconfigured — nothing is derived, exported, created or removed.

| Column | Holds |
|--------|-------|
| **Resource** | One of `database`, `bucket`, `cache index`, `port`, `url`. Only `database` and `bucket` are removed at cleanup; each of those and `cache index` appears at most once. |
| **Variable** | The environment variable, spelled as the project's own configuration reads it. |
| **Default** | Today's literal value, used when the workspace id is empty (the main checkout). A `port` or `cache index` default is a bare integer. |
| **In a workspace** | `database`/`bucket`/`url`: the full value with `<id>` / `<id_underscored>`; `url` may also use `<value:VARIABLE>` naming a `database`, `bucket` or `port` row. `port`: the literal `+<offset>`. `cache index`: the literal `probed`. |

The command table names `create`, `remove` and `orphans`, once each; a command may use only `<id>`
and `<id_underscored>`. The tokens are derived once in `skills/flow-contracts/workspace-isolation.md`
(**The workspace id**, **What the id derives**, **The cache index**). Declare only the ports the
project can actually move.

`flow-guard prepare-workspace` validates every row and stops the run on a bad one. **A dropped row
never falls back to its `Default` in an apply worktree**: the run reports the row and stops before
anything reads the variable; in the main checkout the `Default` is correct (**The empty id**,
`workspace-isolation.md`). Left to the agent: that each `Default` is today's real value, that each
`Variable` is one the project reads, and whether an absent row is a decision.
