# agents

Portable agent configuration: the **flow** pipeline (plan → implement → review → land), its
slash commands and skills, always-on rules, hooks, and a stats service that records every run.

**This repository is the source of truth — edit here, then run `./setup.sh global` (installs every
supported harness) or `./setup.sh <harness>` (installs only that harness).** Nothing is synced back
from a project checkout.

## Quick start

```bash
./setup.sh global                                          # install for every harness (~/.claude + ~/.gemini/config)
go install github.com/tweety53/spectre/cmd/spectre@latest  # needed by /flow only
make -C stats restart                                      # PostgreSQL, flowd and the flow CLI (~/.local/bin)
```

1. In Claude Code: `/plugin install prime-radiant-inc/superpowers`.
2. Register Claude Code hooks: paste the snippets the installer prints into `~/.claude/settings.json`,
   or run `./setup.sh global --register-hooks` to merge them in (Antigravity's `hooks.json` is
   updated automatically).
3. In any project: `/flow <name>`.

**Never stop the live daemon or drop the `flow` database:** every project's runs write to it.
`stats/README.md` covers the launchd agent, the UI-test stack and Jira credentials.

Per project (optional; no `/flow*` command needs it, since everything a flow run reads — rules, hooks, guard symlinks, mods, flowd and the `flow` CLI — comes from `./setup.sh global`): `/path/to/agents/setup.sh claude-code /path/to/project` links skills, commands and agents into that project's `.claude/`,
copies `templates/CLAUDE.md` in when the project has none, renders the opt-in rules a project names under `## standards` in its `.flow/project.md`, and prints the superpowers plugin-install hint.

## Harness support

| Feature | Claude Code | Antigravity |
|---------|-------------|-------------|
| **Overall** | **Full** | **Skills, rules, hooks** |
| Skills | ✅ `~/.claude/skills/` | ✅ `~/.gemini/config/skills/` |
| Rules | ✅ `~/.claude/CLAUDE.md` + `rules/` | ✅ `~/.gemini/config/AGENTS.md` + `rules-full/` |
| Hooks | ✅ `~/.claude/hooks/` + `settings.json` | ✅ `~/.gemini/config/hooks/` + `hooks.json` |
| Slash commands | ✅ `~/.claude/commands/` | ❌ |
| Agent definitions | ✅ `~/.claude/agents/` | ❌ |
| Mods (plugins) | ✅ `~/.claude/skills/` | ❌ |
| `flow-guard` shim | ✅ `~/.local/bin/flow-guard` | ❌ |
| Statistics & transcript harvesting | ✅ `flowd` + web UI | ❌ |
| Per-project install | ✅ `./setup.sh claude-code <dir>` | ❌ |
| Harness-only user-level install | `./setup.sh claude-code` | `./setup.sh antigravity` |
| All-harnesses user-level install | `./setup.sh global` | `./setup.sh global` |

## How it fits together

```mermaid
flowchart LR
    setup["setup.sh"] --> inst["rules · skills · commands<br/>agents · hooks · mods"]
    cc["Claude Code"] -- reads --> inst
    inst -- calls --> cli["flow CLI"]
    inst -- calls --> fg["flow-guard"]
    cli --> flowd["flowd<br/>127.0.0.1:4173"]
    fg --> flowd
    flowd --> pg[("PostgreSQL<br/>:5433")]
    flowd --> ui["web UI"]
    cc -- writes --> tr["Claude Code transcripts<br/>~/.claude/projects"]
    tr -- read --> hv["harvester<br/>inside flowd"]
    hv --> pg
```

`setup.sh` installs, the harness reads, and every check and record goes through `flowd`, whose harvester also reads Claude Code's session transcripts and stores their tokens, models and tool signals in PostgreSQL.

## How a change really flows

Orange boxes are your decisions, blue are agents, purple are one-shot read-only model calls
("headless"), green are guards: code whose exit code decides.

```mermaid
flowchart TD
    plan["1 · Plan"]:::agent
    pc["2 · Plan review<br/>problems + how to build"]:::head
    tri["Triage problems<br/>fix · contest · ask you"]:::agent
    appr{{"Approve the design"}}:::you
    build["3 · Build<br/>TDD in a worktree"]:::agent
    panel["4 · Review panel"]:::agent
    lint["5 · Lint + tests"]:::guard
    trig{"UI files changed?"}:::guard
    vv["6 · Visual verify"]:::agent
    diff{{"7 · Human code review & test<br/>if needed"}}:::you
    land["8 · Land"]:::guard
    sr["9 · Self-review"]:::agent
    done["10 · Cleanup"]:::guard

    plan --> appr --> pc
    pc -- problems --> tri
    pc -- "clean · /clear, /flow name" --> build
    tri -- "/clear, /flow name" --> build
    build --> panel --> lint --> trig
    trig -- yes --> vv --> diff
    trig -- no --> diff
    lint -. red .-> build
    vv -. defect .-> build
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

## The good parts

- **The plan is read cold.** The finished plan is reviewed by a model that never saw
  the conversation, which also decides how the work is split and reviewed.
  [Planning](docs/planning.md)
- **A review panel on every change.** Seven reviewers (primary, principles, test-sanity,
  performance, failure-modes, security, mutation), each with one job and its own fresh agent; the
  plan review picks the ones the change gives something to read, and `/flow-interactive` reviews
  each request with `primary` plus at most one more.
  [Review panel](docs/review-panel.md)
- **Every agent has a role, and each role its own models.** You list the model and effort pairs a
  role may run on; a small judge call picks one for each task, so cheap work runs on a cheap model.
  [Roles and models](docs/roles-and-models.md)
- **Visual verify.** When a change touches the UI, an agent runs the app, screenshots it and compares
  each screen with the mockup, side by side; a difference sends the change back to be fixed.
  [Visual verify](docs/visual-verify.md)
- **Each change works in its own space.** Its own git worktree, and where the project declares it,
  its own database, storage bucket and ports, so two changes can run at once without touching each
  other or your main checkout. [Isolation](docs/isolation.md)
- **Guards decide, not agents.** Every check that matters is tested code whose exit code is the
  verdict; nothing rests on an agent saying it behaved. [Guards and hooks](docs/guards.md)
- **A dashboard of every run.** State, cost, time, reviewers and guard results for every change, in a
  local web page. [Dashboard](docs/dashboard.md)
- **Self-review after every change.** Once a change lands, the pipeline reviews its own run: what
  went wrong, what went well, and which instruction would have saved a fix round. Small fixes to the
  tooling land by themselves. [Self-review](docs/self-review.md)
- **A confidence estimate you can act on.** The plan check and each implementer say how sure they are;
  every estimate below 100% waits in a review queue. [Dashboard](docs/dashboard.md)
- **The pipeline repairs itself mid-run.** A run that hits a defect in the flow tooling fixes it,
  tests it and carries on instead of stopping to ask.
  [Self-review](docs/self-review.md#fixes-made-mid-run)
- **A conversational mode.** `/flow-interactive` takes a stream of requests; each is implemented,
  checked, reviewed and landed on its own by one subagent in its own worktree, up to three at once.
  [/flow-interactive](docs/flow-interactive.md)

## How a /flow-interactive session flows

Same colours. The session you talk to is the coordinator; each code request goes to one executor
subagent in its own worktree, up to three at once; the coordinator reviews each one before it lands,
and steps 5–7 run under a landing grant one executor holds at a time.

```mermaid
flowchart TD
    start["Session start<br/>Jira · worktree · flow.plan"]:::agent
    rec["Record the request"]:::agent
    look["1 · Look<br/>live state, then code"]:::agent
    big{{"Big request?<br/>run here or file Jira"}}:::you
    bs{{"2 · Brainstorm, rarely"}}:::you
    exec["3 · Execute<br/>request worktree + brief"]:::agent
    impl["3a · Implement<br/>test-first"]:::agent
    ver["4 · Lint + targeted tests<br/>ready:"]:::guard
    rd["4b · review-decide (headless)<br/>skip, or primary + at most one"]:::head
    rv["4b · Review<br/>one fresh reviewer per slot"]:::agent
    fixr["Executor fixes the findings"]:::agent
    grant{"Landing grant free?"}:::guard
    land["5 · Land<br/>merge and push"]:::guard
    rei["6 · Reinstall"]:::guard
    trig{"UI files changed?"}:::guard
    ui["7 · UI check<br/>live page screenshot"]:::agent
    endr["8 · End<br/>request-end guard · worktree removed"]:::guard
    stop{{"Explicit stop"}}:::you
    sr["Self-review"]:::agent
    done["Cleanup · Jira Done · FINISHED"]:::guard

    start --> rec --> look
    look -- big --> big
    big -- "run here" --> bs
    big -- "file Jira" --> endr
    look -- "needs a brainstorm" --> bs --> exec
    look -- "changes code" --> exec
    look -- "no code · answered" --> endr
    exec --> impl --> ver
    ver -. red .-> impl
    ver --> rd
    rd -- skip --> grant
    rd -- "panel" --> rv
    rv -- "findings" --> fixr --> ver
    rv -- "clean" --> grant
    grant -- "no · wait" --> grant
    grant -- yes --> land --> rei --> trig
    trig -- yes --> ui --> endr
    trig -- no --> endr
    ui -. defect .-> ver
    endr -- "next message" --> rec
    endr --> stop --> sr --> done

    pj["pair-judge (headless)<br/>picks model + effort<br/>for each executor"]:::head
    pj -.-> exec
    done -.-> flowd[("flowd<br/>records every request")]:::store

    classDef you fill:#fde3cf,stroke:#c2410c,color:#111
    classDef agent fill:#dbe7fb,stroke:#1a5fd0,color:#111
    classDef head fill:#e6dcf7,stroke:#6d3fc0,color:#111
    classDef guard fill:#d9f0e1,stroke:#1f7a45,color:#111
    classDef store fill:#eee,stroke:#666,color:#111
```

Canonical: `skills/flow-interactive/SKILL.md`.

## Commands

`<name>` is optional everywhere: with one open change it is picked, otherwise you are asked. The
one flag is `--base <branch>` on the run that creates a change (`/flow`, `/flow-plan`).

| Command | What it does |
|---------|--------------|
| `/flow <name>` | The whole pipeline, one command, re-entrant |
| `/flow-interactive [key or name]` | A conversational session: each request is implemented, verified and landed on its own; an explicit stop self-reviews and cleans up |
| `/flow-plan` | Thinking-partner mode, no implementation; a captured session creates the change at `STARTED` |
| `/flow-learn-quiz` | Teacher mode: quizzes you on a change |

## The pipeline in three states

| State | What happens | Your gate |
|-------|--------------|-----------|
| `STARTED` | Brainstorm, you answer every ambiguity and approve the design, then spectre artifacts and `tasks.md` | `/clear`, then `/flow <name>` |
| `IN_PROGRESS` | Implement in a worktree (TDD per task), review panel, lint and tests, staged diff | Only when a question is open: otherwise the same run lands it. Describe a fix and `/flow` re-runs without moving the state; a bare `/flow` lands it |
| `FINISHED` | Cleanup: verify the merge, save to flowd, remove worktrees and branches, issue to Done | none |

- **The gate is the state.** No command exists just to record that you reviewed something.
- **Landing** follows the project's `## default landing route`: open a PR, merge and push, or manual.
- **A plan check** (`flow-guard plan-check`) reads the plan cold and decides the implementer groups,
  review panel, the pair each reviewer runs on, and visual verification; nothing in a
  project configures them.

Canonical: `skills/flow-contracts/pipeline.md` (state machine), `finish-contract-run1.md` and
`finish-contract-run2.md` (landing and cleanup). The skill map is `skills/README.md`.

### The steps a run marks

Every step a run marks in `flowd`, by key. `stats/internal/stages/names_test.go` parses this table and
fails if it drifts from the code, so edit both together. Which phase
file marks each key is **Stage keys** (`skills/flow-contracts/pipeline.md`).

| Key | Name |
|-----|------|
| `flow.plan` | Plan — kickoff to the plan gate |
| `flow.implement` | Implement |
| `flow.review` | Review |
| `flow.verify` | Verify: workspace isolation, lint and test |
| `flow.land` | Land |
| `flow.self-review` | Run the self-review pass (run 1) |
| `flow.pipeline-fix` | Pipeline fix — a fix to the flow tooling a run makes |
| `flow.cleanup` | Cleanup (run 2) ▸ |
| `plan.session` | Plan session — `/flow-plan` research up to a capture's kickoff |

▸ marks a stage with substructure; its procedure lives in the phase file under `skills/flow/`.

## What is where

| Path | Holds |
|------|-------|
| `skills/` | The `/flow*` skills; `flow-contracts/` holds the on-demand contracts |
| `commands-claude/` | Slash-command wrappers for `/flow` and `/flow-interactive` (`/flow-plan` is its skill's own). Required: without them `/flow` is an unknown command |
| `rules/` | Rules (always-on by their own `alwaysApply`) and `agent-baseline.md` for subagents |
| `agents/` | Subagent types `flow-{low,medium,high,xhigh}` and `flow-planner` (its effort set at dispatch) |
| `stats/` | `flowd`, the `flow` CLI, every guard (`internal/guard/`), the hooks (`internal/guard/hook/`, built into `~/.claude/hooks/flow-guard-hook` from `cmd/flow-guard-hook`) and the web UI (`web/`) |
| `scripts/` | `flow-guard`, the bootstrap that builds and runs every guard |
| `mods/` | Claude Code plugins, e.g. `flow-task-list` |
| `templates/` | The `CLAUDE.md` a project install copies in when it has none |
| `experiments/` | Measurements behind design choices, e.g. `rag/` |
| `docs/` | The detail pages linked above |
| `spectre/peers` | Declared peer repositories (name and relative path) for cross-repo changes (`skills/flow/cross-repo-worktrees.md`) |
| `.flow/project.md` | This repository's own flow config: lint, test, run, stop |
| `setup.sh` | The installer's bootstrap: builds `flow` from this checkout and runs `flow setup` (`stats/cmd/flow/setup.go`) |

## Developing this repository

From `stats/`: `gofmt -w .`, `go vet ./...`, and `cd web && npx tsc -b` must exit clean. Tests are
targeted plus smoke, always; a full suite runs only when you ask (`rules/global.mdc`). The
smoke set and the test commands are `.flow/project.md`'s `## test`; the full lint list is its `## lint`. After a change
lands, run `./setup.sh global` and `make -C stats restart` so the next run uses it. Edits to existing
skills, commands and hooks are live (symlinks); an always-on rule needs the re-run.
