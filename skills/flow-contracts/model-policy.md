# Model policy

Which `{model, effort}` pair each dispatch runs on. flowd embeds this file's role tables.

## Model policy

**Every dispatch runs on its role's pair** — the decided pair, else the pair judge's pick. The parent
session runs on the harness's own model. **An explicit operator instruction overrides a role's
pair, in either direction**, for that run. Every dispatch's row records the pair it ran on; where
the dispatcher cannot know the model it records `unknown (agent-defined)`, never a guess, and
neither the write into the store nor the render out of it fills in a model slug. The model
is set at dispatch time, never through a command's `model:` frontmatter. This overrides
superpowers:subagent-driven-development's model guidance and escalation.

## Model and effort

Write the dispatch's prompt to `<abs-worktree>/.superpowers/sdd/pair-judge/<key>.md` (`explore-<n>` /
`design-<n>` for Explore or Plan agents), then:

```bash
flow-guard pair-judge <role> <abs-worktree>/.superpowers/sdd/pair-judge/<key>.md
```

It prints `<model> <effort> <judge|fallback|single> <reason>` and saves it as `<key>.pick`, which the
dispatch hook records. It never blocks: a judge that cannot answer prints the role's first pair
(`fallback`); a role it does not cover (exit 2) runs on its first `base` pair from `flow policy
get`; a role with one `base` pair needs no call. Besides the prompt it reads only the file parts the
prompt names: `` `<abs-path>#<heading>` `` or `<abs-path>:<a>-<b>`.

**Decided pairs**: each pass-1 panel slot (`panel-<round>-<id>[-<repo>]`, role `panel-reviewer`)
runs on its slot's `pair` from `decision.json`, with no judge call and no `-pair-pick`; every other
dispatch, or a decided pair the role no longer admits, takes the judge's pick. On
`/flow-interactive`, `flow-guard review-decide` writes each reviewer's `.pick`.

A pair is a model and an agent type joined by `/`: `opus/flow-low` is `subagent_type: flow-low` on
`model: opus`; `opus/flow-planner@medium` adds `effort: medium`.

## Allowed pairs

**flowd's store is canonical for which pairs a role may run on** (`flow policy get`, edited in the
Agent roles view); the tables below name the roles. A dispatch names its role with a `Role: <role
id>` line. **base** pairs are always admitted; **opt-in** pairs only after the operator's say-so,
recorded with `flow policy grant -change <name> -roles <role>[,…]` and carried as `Operator pair:
<role>` in the prompt (lapses at `FINISHED`). With flowd down `flow policy get` answers from its
cache, else the dispatch runs on the session's own pair. Each `###` heading is the stage a role runs
in.

### Planning

| Role | Does |
|---|---|
| `explorer` | Reads the codebase to answer a planner's question. |
| `plan-designer` | Proposes a design or plan for the planner to choose from. |
| `designer` | Draws, in a worktree of the project's design repo and in its own style, every element the planner's design lists as undrawn. |
| `planner` | Writes the design and the task plan. |
| `decider` | Reviews the approved plan and decides the implementer groups, the review panel's slots, each one's pair, and visual verification (headless, `plan-check`); on `/flow-interactive`, each request's review panel (headless, `review-decide`). |

### Implementation

| Role | Does |
|---|---|
| `implementer` | Writes the code for a group of tasks, tests first. |
| `no-progress-fixer` | Takes over a fix loop that made no progress — any loop's fixer, with every earlier round's report. |
| `operator-asked` | Runs a task the operator asked a subagent for, in their own words, inside a /flow-interactive request. |

### Review

| Role | Does |
|---|---|
| `panel-reviewer` | Reviews the whole branch, first pass. |
| `panel-rerun` | Re-reviews the branch after a fix round. |
| `panel-fix` | Fixes what the review panel found. |
| `minor-fix` | Fixes a review round's Minors when the round raised nothing worse. |

### Verification

| Role | Does |
|---|---|
| `visual-verifier` | Screenshots the UI and compares it with the mockup. |

### Self-review

| Role | Does |
|---|---|
| `self-review-pass` | Reviews a finished change and the run that built it. |

### Fix loop

| Role | Does |
|---|---|
| `loop-plan` | Plans the fixes of a loop change; no skill dispatches it since the self-review pass became read-only. |
| `loop-fix` | Makes one planned fix. |
| `loop-review-1` | First review of that fix. |
| `loop-review-r` | Re-review once that fix is corrected. |

### General

| Role | Does |
|---|---|
| `general` | Triages a failing test `flow-guard run-verify-list` marks `undecided`, and any task no other role fits; the operator adds pairs in the Agent roles view. |

### Pair choice

| Role | Does |
|---|---|
| `pair-judge` | Picks each dispatch's model and effort from its role's allowed pairs. |

### Choosing a role

**Never invent a role name.** Every `flow-*` dispatch carries a `Role: <id>` line naming a role above,
on a pair it admits. A prompt with no `Role:` line whose `Key:` shape exactly one site of **Dispatch
sites** (`skills/flow/implement.md`) dispatches is checked as that site's role; a shape two roles
share, such as `panel-<round>-<slot>`, still owes the line. A task no role fits takes `general`.

| Situation | Role |
|---|---|
| A conflict or red check after a rebase or base sync, fixed outside any loop | `minor-fix` |
| A fix loop that made no progress | `no-progress-fixer` |
| Screenshot recapture, browser driving or a capture run | `visual-verifier` |
| Triaging a failing test `flow-guard run-verify-list` marks `undecided` | `general` |
| Anything else | `general` |

## Harness mapping

`<parent model>` and `<parent effort>` name the session's own pair (`unknown (agent-defined)` when
unstated). No dispatch runs at a model's built-in effort.
