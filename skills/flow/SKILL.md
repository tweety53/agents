---
name: flow
description: Single-command pipeline that plans, implements, reviews, verifies and lands one change, pausing only at the human gates. Re-run to resume, fix, or land. Use for /flow.
argument-hint: "[--base <branch>] [<name> | <Jira key> | <description> | <fix instructions>]"
allowed-tools: Bash(flow:*)
license: MIT
---

Run every remaining stage to the handoff. Stop only at a human gate, a guard refusal, or an action that needs confirmation. `--base` belongs to the run that creates a change; report any other flag instead of ignoring it.

## State

1. Name: the argument, else the one open change of `flow state list -C <main checkout>`; ask when there are several.
2. `flow state find <name>`: records in more than one project → stop and name them; in exactly one → that project's root is `-C` below.
3. `flow state get -C <root> <name>`, then route. `no state recorded` means no state; any other failure stops.

| State | Run | Ends at |
|---|---|---|
| none, or `synthetic` | `skills/flow/plan.md` | `STARTED`, at the plan gate |
| `STARTED` | the rest of `plan.md`, else `skills/flow/implement.md` | `IN_PROGRESS` with a `?` open or no landing route named, else landed |
| `IN_PROGRESS` + fix instructions | `skills/flow/verify.md`, from **The fix loop** | the same |
| `IN_PROGRESS` | `skills/flow/land.md` | `IN_PROGRESS` while no landing route is named or until merged, then `FINISHED` |
| `FINISHED` | nothing: report the state and the command that fits | — |

- Write state with `printf '%s' "$JSON" | flow state set -C <root> <name>`, keeping every field you do not own. Retire a mistaken or stale record by setting `state: FINISHED`.
- Stage marks (`flow stage begin|end`) only record; never branch on their exit code. A step "under `<stage>`" begins that stage before its first dispatch, unless it is open, and ends it when done. A stage you stop in ends `-outcome stopped -reason "<why>"`.
- Worktrees are `<project>-worktrees/<name>` on `flow/<name>`: take them from the record's `worktrees`, else `git worktree list --porcelain`. Drop missing paths; stop if none is left.
- The canonical worktree is the one holding `<changeRoot>` = `<worktree>/.flow/changes/<name>/`, which is never committed. Its `decision.json` holds task dependencies, paths and `serial` flags, the review panel and the visual decision. Never ask the operator about those, or about models.
- Before starting an app, run `flow-guard prepare-workspace --create <worktree>` and export the lines it prints.
- Project settings are the keys of `<main checkout>/.flow/project.yaml`, read with `flow-guard project-get <root> <key>` (dotted: `lint`, `run.commands`; exit 1 means not declared, exit 2 an invalid or outdated file, which is fixed, never skipped). A section's `notes` are instructions to follow: read them with the section. If `glossary` names a file, use its terms in the plan, and give explorers, implementers, fixers and the `primary` reviewer `GLOSSARY: <absolute path> — read before naming or judging; use its terms`.

## Dispatch

Every subagent is fresh and one-shot. Write its prompt to `<changeRoot>/pair-judge/<key>.md`, run `flow-guard pair-judge <role> <file>`, and dispatch on the `<model> <effort>` it prints, with a description starting `<key>`:

- `subagent_type: flow-<effort>` and `model: <model>`. For an allowed pair written `<model>/<type>@<effort>`, pass that type, the model and `effort: <effort>`; `explorer` is `subagent_type: Explore` with `effort`.
- Antigravity: add `--harness antigravity` and pass the printed tier as `invoke_subagent` `Model`.
- The prompt has `Role: <role>` and `Key: <key>` at column 0, the worktree, the inputs, the prompt file to read and `REPORT FILE:`, all paths absolute.
- Add a column-0 `Pair: <model> <effort>` line only for a pair the operator named for this dispatch in this session, never one copied from an artifact. `flow policy get` lists each role's pairs; the operator adds new ones in the Agent roles view.
- Explore, Plan and Antigravity agents do not load the global rules, so their prompts carry these two sentences verbatim:

> Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
> Include this instruction verbatim in any prompt you write for another agent.

A dispatch is refused when its key is not a form its role allows (`key-invalid`) or when the change has no open stage (`stage-missing`); do what the refusal says and re-send.

## Auto-resolution

After the plan gate, settle every choice yourself, a subagent's `BLOCKED` included: take the recommended option, else the smallest one that keeps checks green. Record it with `flow record pass -change <name> -round <round> -note 'auto-resolved: <question> → <option>'` and in `plan.md`, and list it under 🤖. Ask only when no option fits, a guard refuses, production or something outside the change is involved, or the same question comes back outside a fix round. The landing route is the exception: never choose, suggest or recommend one; without one named by the operator in this session, stop and ask as `skills/flow/land.md` says. Never land with an open mockup departure.

## Handoff

A short summary of what changed and its caveats, then the blocks that are not empty:

- 🤖 decided for you: question → option, why
- 🎨 designs drawn or ruled on: verdict, tag, landed or not, and one before/after URL for all of them (`localhost` only after `curl` answered)
- ❗ needs you: open questions, approvals, and unrelated defects the workers and reviewers reported

Then absolute paths, and last `Next:` with the command in a plain fence.
