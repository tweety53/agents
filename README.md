# agents

Portable agent configuration: the **flow** pipeline (plan → implement → review → land), its
skills, global rules, hooks, and a stats service that records every run.

**This repository is the source of truth — edit here, then run `./setup.sh global`.** Nothing is synced back
from a project checkout.

## Quick start

```bash
./setup.sh global        # install for Claude Code (~/.claude) + Antigravity CLI (~/.gemini/config)
make -C stats restart    # PostgreSQL, flowd and the flow CLI (~/.local/bin)
```

1. Register Claude Code hooks: paste the snippets the installer prints into `~/.claude/settings.json`,
   or run `./setup.sh global --register-hooks` to merge them in.
2. In any project: `/flow <name>`.

**Never stop the live daemon or drop the `flow` database:** every project's runs write to it.
`stats/README.md` covers the launchd agent.

## Harness support

Claude Code (`~/.claude`) and Antigravity CLI (`~/.gemini/config`) both get skills, rules, hooks and the `flow-guard` symlink to the `flow` binary (`stats/cmd/flow`) in `~/.local/bin`; agent definitions install for Claude Code only. `./setup.sh antigravity` installs only the Antigravity side. `flowd` harvests transcripts from both.

The installer keeps no backups. It rewrites only its own block in `AGENTS.md` and `CLAUDE.md` and its own entries in the JSON files, and stops before installing anything, naming the path, when a real file or directory is where it links.

## How a change flows

Orange boxes are your decisions, blue are agents, purple are one-shot read-only model calls
("headless"), green are guards: code whose exit code decides.

```mermaid
flowchart TD
    plan["1 · Plan"]:::agent
    pc["2 · Plan review<br/>problems + how to build"]:::head
    tri["Triage problems<br/>fix · contest · ask you"]:::agent
    appr{{"Approve the design"}}:::you
    build["3 · Build<br/>TDD in a worktree"]:::agent
    lint["4 · Lint + tests"]:::guard
    vv["5 · Visual verify"]:::agent
    trig{"UI files changed?"}:::guard
    panel["6 · Review panel"]:::agent
    diff{{"7 · Human code review & test<br/>if needed"}}:::you
    land["8 · Land"]:::guard
    sr["9 · Self-review"]:::agent
    done["10 · Cleanup"]:::guard

    plan --> appr --> pc
    pc -- problems --> tri
    pc -- "clean · /clear, /flow name" --> build
    tri -- "/clear, /flow name" --> build
    build --> lint --> trig
    trig -- yes --> vv --> panel
    trig -- no --> panel
    panel --> diff
    lint -. red .-> build
    panel -. "fix changed HEAD" .-> lint
    vv -. defect .-> build
    panel -. "fix touched UI" .-> vv
    diff -. "describe a fix" .-> build
    diff --> land --> sr --> done

    pj["pair-judge (headless)<br/>picks model + effort<br/>for each subagent"]:::head
    pj -.-> plan
    pj -.-> build
    pj -.-> panel
    pj -.-> sr
    done -.-> flowd[("flowd<br/>records every step")]:::store

    classDef you fill:#fde3cf,stroke:#c2410c,color:#111
    classDef agent fill:#dbe7fb,stroke:#1a5fd0,color:#111
    classDef head fill:#e6dcf7,stroke:#6d3fc0,color:#111
    classDef guard fill:#d9f0e1,stroke:#1f7a45,color:#111
    classDef store fill:#eee,stroke:#666,color:#111
```

`/flow-interactive` takes a stream of requests: each is implemented, verified, reviewed (`primary` alone, or skipped when `flow-guard review-decide` says so) and landed by one subagent in its own worktree. When the first request is ready, the session asks how it should land: merge and push, pull request or manual. The answer covers that request only, unless you say it applies to the following ones. A request that went to a pull request or a manual landing ends `handed-off` once its branch is pushed; later requests on the same files wait until it is merged. Canonical: `skills/flow-interactive/SKILL.md`.

## Commands

`<name>` is optional everywhere: with one open change it is picked, otherwise you are asked. The
one flag is `--base <branch>` (bare branch name, no remote prefix) on the run that creates a change (`/flow`).

| Command | What it does |
|---------|--------------|
| `/flow <name>` | The whole pipeline, one command, re-entrant |
| `/flow-interactive [key or name]` | A conversational session: each request is implemented, verified and landed on its own; an explicit stop self-reviews and cleans up |


## The pipeline in three states

| State | What happens | Your gate |
|-------|--------------|-----------|
| `STARTED` | Plan in one warm session (inline Q&A), write `plan.md` and `tasks.md`, then run tool-less `plan-check` | `/clear`, then `/flow <name>` |
| `IN_PROGRESS` | Implement in a worktree (TDD per task), review panel, lint and tests, staged diff | When a question is open, or you have not named a landing route this session: otherwise the same run lands it. Describe a fix and `/flow` re-runs without moving the state; a bare `/flow` lands it |
| `FINISHED` | Cleanup: verify the merge, save to flowd, remove worktrees and branches, issue to Done | none |

- **The gate is the state.** No command exists just to record that you reviewed something.
- **Landing** takes the route you name in each session; when you named none, the run stops and asks how the change should land.
- **Plan check** (`flow-guard plan-check`) is a tool-less review of `plan.md` and `tasks.md` that decides each task's dependencies, paths and `serial` flag (run alone), the review panel and visual verification. An unusable model answer stops planning with its cause.
- **Pair choice** (`flow-guard pair-judge`) picks the model and effort of every subagent from its role's allowed pairs, reviewers included; on Antigravity, from the role's `agy/*` pairs. A role with no pair for the harness is refused.
- **Checks** are two guards. `flow-guard run-verify-list` runs a worktree's `lint` and `test` command lists; once they pass, `flow-guard run-visual` runs the `visual_verification` checks when a worktree passed to it changes `ui_paths`. In a project with `workspace_isolation`, both refuse to run unless the variables of that worktree's own workspace are loaded (`flow-guard prepare-workspace`).
- **Working files** of a change (plan, prompts, reports, diffs) live in `.flow/changes/<name>/` of its worktrees and are never committed.

Canonical files are listed under **What is where**.

### The steps a run marks

Every step a run marks in `flowd`, by key. The names come from `stats/internal/stages/names.go`.

| Key | Name |
|-----|------|
| `flow.plan` | Plan — kickoff to the plan gate |
| `flow.implement` | Implement |
| `flow.review` | Review |
| `flow.verify` | Verify: lint and test |
| `flow.land` | Land |
| `flow.self-review` | Run the self-review pass (run 1) |
| `flow.cleanup` | Cleanup (run 2) ▸ |

▸ marks a stage with substructure; its procedure lives in the phase file under `skills/flow/`.

## What is where

| Path | Holds |
|------|-------|
| `skills/` | `flow/` (`/flow`, its phase files and one prompt file per dispatched worker), `flow-interactive/`, and `flow-simplify/` (a read-only simplification audit) |
| `rules/` | `agent-baseline.md`, the one global rules file |
| `agents/` | Subagent types `flow-{low,medium,high,xhigh}` |
| `stats/` | `flowd`, the `flow` CLI, every guard (`internal/guard/`), the hooks (`internal/guard/hook/`, built into `~/.claude/hooks/flow-guard-hook` and `~/.gemini/config/hooks/flow-guard-hook` from `cmd/flow-guard-hook`) and the web UI (`web/`) |
| `.flow/project.yaml` | This repository's own flow config |
| `setup.sh` | The installer's bootstrap: builds `flow` from this checkout and runs `flow setup` (`stats/cmd/flow/setup.go`) |

### Canonical file per topic

| Topic | File |
|-------|------|
| Global rules | `rules/agent-baseline.md` |
| State machine, dispatch, auto-resolution, handoff | `skills/flow/SKILL.md` |
| Planning | `skills/flow/plan.md` |
| Implementation and fixes | `skills/flow/implement.md`; the workers' own brief is `skills/flow/worker-brief.md` |
| Review panel | `skills/flow/review-panel.md`; reviewers `review-primary.md`, `review-test-proof.md` |
| Verify and the fix loop | `skills/flow/verify.md` |
| Visual verification | `skills/flow/visual-verify.md`; the checklist is in `visual-verifier.md` |
| QA | `skills/flow/qa.md`; the agent's brief is `skills/flow/qa/agent.md` |
| Designs | `skills/flow/designer-brief.md` |
| Graph check | `skills/flow/graph-check.md` |
| Landing and cleanup | `skills/flow/land.md` |
| Self-review | `skills/flow/self-review.md` |
| Interactive sessions | `skills/flow-interactive/SKILL.md` |

## Where the rules load from

- **Claude Code** loads `~/.claude/rules/agent-baseline.md`, a link to `rules/agent-baseline.md`, itself. The installer removes the flow block an earlier install left in `~/.claude/CLAUDE.md`, keeping all other text; when stray block markers around it make that unsafe, it leaves the file as it is and says so. Explore and Plan agents do not load it, so their prompts carry a pointer to it.
- **Antigravity CLI** gets the same link under `~/.gemini/config/rules/` and a rendered block in `~/.gemini/config/AGENTS.md`; its dispatch prompts carry the pointer too.

## Project config

A project's settings are `.flow/project.yaml`; every key is optional. `flow-guard project-get <root> <key>` prints one value by its dotted key (`lint`, `visual_verification.verify`).

| Key | Holds |
|-----|-------|
| `apps` | a list of `name`, `root`, `kind`, `url`, `notes` |
| `run`, `stop`, `lint`, `test`, `worktree_setup`, `post_land` | `commands`, `notes` |
| `credentials` | text about test accounts |
| `glossary` | the glossary file |
| `panel_diff_exclude` | globs left out of the review panel's diff |
| `qa` | `driver` (`playwright-cli` for DOM web apps, `playwright-canvas` for canvas apps), `viewport` (`<w>x<h>`), `helpers`, `accounts`; runs QA on every change (`skills/flow/qa.md`) |
| `graph_check` | `paths` (globs of the backend files the graph links), `graph` (the graph file, relative to the project root), `select` (the command that runs the tests the graph selects for a diff), `notes`; checked when a diff touches `paths` (`skills/flow/graph-check.md`) |
| `visual_verification` | `ui_paths`, `regression_checkout`, `design_repo` (`path`, `remote`), `mockups`, the commands `setup`, `start`, `stop`, `verify`, `capture`, `specs`, `fingerprint`, and `notes` |
| `workspace_isolation` | `resources` (a list of `kind`, `variable`, `default`, `workspace`), the commands `create`, `remove`, `orphans`, and `notes` |

```yaml
lint:
  commands: |
    # concurrent
    gofmt -l .
    go vet ./...
post_land:
  commands: |
    make restart
  notes: |
    Instructions for the agent.
```

- **Commands are `|` literal blocks**, every `commands` value and every command named above; any other style is refused, as is an unknown or duplicate key, a tag, an anchor or a second document.
- **`lint` and `test`** hold one command per line; blank and `#` lines are skipped, and `# concurrent` marks the next command. `worktree_setup` runs each line on its own.
- **`post_land`** runs after a change lands and the main checkout is fast-forwarded: the block runs there as one `bash -e` script, with `FLOW_POST_LAND_FROM` and `FLOW_POST_LAND_TO` set to the old and new commit. A failure prints `POST-LAND-FAILED`. A main checkout with tracked changes is never fast-forwarded.
- **`notes`** are instructions the agents follow.
- **Outdated file:** a checkout with `.flow/project.md` and no `.flow/project.yaml` is refused; merge the base branch.

## Developing this repository

From `stats/`: `gofmt -w .`, `go vet ./...`, and `cd web && npx tsc -b` must exit clean. The test rules are
`docs/testing-rules.md` and the test commands are `test` in `.flow/project.yaml`; the full lint list is its `lint`. After a change
lands, run `./setup.sh global` and `make -C stats restart` so the next run uses it.

- **Live through links:** edits to existing skills (phase and prompt files included), agent definitions and `rules/agent-baseline.md`.
- **Needs `./setup.sh global`:** a new skill or agent definition (a removed one leaves its link behind: delete it by hand); `flow-guard` and `flow-guard-hook`, including the prompts compiled into them (`stats/internal/guard/plans/*_prompt.md`); the rules block in Antigravity's `AGENTS.md`.
- **Needs `make -C stats restart`:** `flowd`, its migrations and the web UI.
