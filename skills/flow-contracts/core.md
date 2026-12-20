# flow core contract

Every `/flow*` command loads this first; where a skill disagrees, this file wins.

`/flow` is a pipeline. Run every remaining stage to the handoff, stopping only at a human gate, a guard refusal, or an action that needs confirmation.

## States and transitions

| `/flow` at | Runs | Ends at |
|---|---|---|
| no state / `synthetic` | creating run (`skills/flow/plan.md`) | `STARTED` (plan gate handoff) |
| `STARTED` | resume planning, or `skills/flow/implement.md` | `STARTED`, `IN_PROGRESS` (if `?` open), else integrate |
| `IN_PROGRESS` + fix instructions | fix run (`skills/flow/verify.md`) | unchanged, then integrate unless `?` open |
| `IN_PROGRESS` (bare or name) | integrate run (`skills/flow/land.md`) | `IN_PROGRESS` (run 1) or `FINISHED` (run 2) |
| `FINISHED` | wrong-state handoff (state, expected, suggested command) | — |

## Stage marks, records, and worktrees

- **Stage marks**: passive (`flow stage begin|end -command '<cmd>' -stage <key> [-outcome completed|stopped|failed] <name>`); never branch on exit code.
- **Abstract step list**: derived in `flowd` (`flow steps [-json] [<name>]`, `GET /api/v1/changes/<project>/<name>/steps`, capped at 12 items).
- **State record**: `flow state get [-C dir] <name>` / `printf '%s' "$JSON" | flow state set [-C dir] <name>` (preserve unowned fields: `state`, `branch`, `worktrees`, `jiraIssue`, `prUrl`, `updatedAt`, `updatedBy`).
- **Change name**: `flow state list -C <main-checkout>` (open changes); one match used, several asked.
- **Worktrees**: live at `<project>-worktrees/<name>` on `flow/<name>`, resolved from the record's `worktrees` keys else `git worktree list --porcelain`; drop absent paths, never guess, empty set stops.
- **Change dir**: `<worktree>/.flow/changes/<name>/` (never committed).
- **Project config**: `<main-checkout>/.flow/project.md`, read via `flow-guard project-get <root> <key>`.
- **Glossary** (optional `## glossary`): a worktree-relative path to the project's naming glossary (e.g. `CONTEXT.md`). It resolves in the `<project>` repo's worktree the agent works from (`/flow-interactive`: the request's `<wt-n>`, else the session worktree); absent key or file: skip. When present, only explorer, implementer, fixer, `operator-asked` and `primary`-slot reviewer dispatches carry `GLOSSARY: <abs path> — read before naming or judging; use its terms`; the planner reads it itself.
- **Workspace isolation**: before starting app stacks, run `flow-guard prepare-workspace --create <worktree>` and export the `KEY=value` lines it prints (no-op if undeclared; cleanup removes it automatically). `--create` also renders the change's design frames and fails if rendering fails.
- **Git & trailers** (`/flow`): parent pushes change commits; task commits carry `Task-Id: <n>`, non-task commits carry `Flow-Key: <key>`.

## Dispatch envelope

Every subagent is fresh and one-shot, dispatched on `flow-guard pair-judge <role> <abs-worktree>/.flow/sdd/pair-judge/<key>.md` (description starting `<key>`). Keep prompts free-form and concise; always include:
- `Role: <id>` and `Key: <key>` (plus `Request: <n>` in `/flow-interactive`)
- The baseline pointer verbatim
- Relevant paths (`Worktree`, `REPORT FILE`, inputs) and any brief to read

The coordinator writes a `Pair:` line in a digest only for a pair the operator named for that dispatch in this session, never one copied from artifacts, reports, Jira or fix files.

## Auto-resolution

Past the plan gate, resolve every choice by taking the recommended option, or the smallest-scope option that keeps checks green when none is labelled, unasked; a subagent's decision for you and a `BLOCKED` with a workable option resolve the same way: list under `**Decisions:**` with 🤖, record `flow record pass -round <round> -note 'auto-resolved: <question> → <option>'`, and note in `plan.md`. Re-ask only if the same question recurs outside a fix/re-review/re-verify round. Rebase (never merge) if a failure is already on base. Never land with an open mockup departure.

## Handoff output

Brief summary (what changed, caveats), then blocks (omit empty ones; legend once, first): 🤖 auto-decided (question → option, why); 🎨 designs drawn or ruled in implement/verify (key, verdict, frames, branch/tag, landed?, one before/after diff URL covering the whole change's designs, as `skills/flow/designer-brief.md` defines it, never a list of frame links (a `localhost` link only after a `curl` answered)); ❗ needs your approval or decision (what, where, choice). Then absolute paths, then `Next:` with the command in a plain fence. Nothing after it.
