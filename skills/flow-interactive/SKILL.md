---
name: flow-interactive
description: Conversational /flow session — one invocation is one change, one Jira issue and one session worktree, and a stream of requests the main session coordinates. Each request is looked at live by the coordinator, then one pair-judged operator-asked subagent — up to three at once, each in its request's own worktree — implements it test-first and verifies it, the coordinator reviews it with the panel the decider picks (primary plus at most one reviewer, or none), and it lands it by merge and push, reinstalls and, when it touches ui paths, checks the live page; an explicit stop runs one self-review pass, cleanup and FINISHED. Every request is recorded in flowd; no spectre artifacts. Use for /flow-interactive.
allowed-tools: Bash(flow:*)
license: MIT
---

One `/flow-interactive` invocation is one **session**: one store change, one Jira issue, one session
worktree, and **requests** (`flow record request` rows), each shipped to the base from its own
worktree with every stage mark carrying `-request <n>`. The main session is the **coordinator**: it
looks, records, dispatches and reports; a code request is executed by one `operator-asked`
subagent (up to three at once) and reviewed before it lands. No spectre artifacts.

**Announce at start:** "Using flow-interactive for change `<name>`." No flags: the argument is empty,
a first request, a Jira key or an open session's name. The base is the operator-named branch
(recorded as `git -C <project> config branch.<branch>.flowBase <base>`), else `origin/HEAD`'s;
`flow-guard resolve-base-branch <worktree>` prints it. Marks follow **Stage marks**
(`skills/flow-contracts/core.md`). Push to no branch but `<name>`, `<name>:<base>`,
`<name>-r<n>:<base>`.

## Stage keys

| Step | Keys |
|------|------|
| **Session start** | `flow.plan` |
| **One request** | `flow.plan`, `flow.implement`, `flow.verify`, `flow.land` |
| **Explicit stop** | `flow.self-review`, `flow.cleanup` |

Every **One request** stage is a `begin`/`end … -request <n>` pair made by the executor; the stop's
carry no `-request`.

## Session start

First call `flow state list` (`⛔ flow: flowd unreachable` ends the session). A key or name matching
an open session resumes it (**Resume**); a finished one ends the run in one line.

- **Jira**: the key in the argument, else the latest In Progress `Interactive session` issue, else a
  new `Interactive session <YYYY-MM-DD>` issue, moved to **In Progress** unless the argument says
  "no jira".
- **Name**: **Jira integration** (`core.md`); with no issue `interactive-<YYYYMMDD-HHMM>` UTC. An open
  change named or starting `<lowercased key>-` is resumed.

```bash
flow stage mark -command '/flow-interactive' -stages flow.plan <name>
flow-guard project-get <project> "default landing route" --enum "pull request" "merge and push" manual
flow-guard project-get <project> handoff --enum required none
git -C <project> fetch origin
git -C <project> worktree add <project>-worktrees/<name> -b <name> origin/<base>
git -C <project>-worktrees/<name> push -u origin <name>
```

The route must resolve `merge and push` and `handoff` must not be `required`, else end in one line
naming the section to declare. Then run `## worktree setup` once, `mkdir -p <changeRoot>`
(`<project>-worktrees/<name>/.superpowers/sdd/<name>/`), and read `## lint`, `## test`,
`## visual verification`, `## run` once with `flow-guard project-get`.

## One request

| Step | Run by | Next |
|---|---|---|
| Record the request | the coordinator | 1 |
| 1. Look | the coordinator | big → **Big requests**; needs a brainstorm → 2; changes code → 3; else 8, `answered` |
| 2. Brainstorm, rarely | the coordinator | 3 |
| 3. Execute | the coordinator: request worktree, brief, `pair-judge`, dispatch | 3a |
| 3a. Implement | the executor | 4 |
| 4. Verify | the executor | `ready:`, then 4b |
| 4b. Review | the coordinator: `review-decide`, one reviewer per slot | a finding → the executor's fix, then 4; none or a skip → the landing grant, then 5 |
| 5. Land | the executor, under the grant | 6 |
| 6. Reinstall | the executor, under the grant | `check-visual-trigger` matches → 7; else its report |
| 7. UI check | the executor, under the grant | a defect → a fix commit, then 4; a pass → its report |
| 8. End | the coordinator | the worktree removed, the grant passed, the queue's head dispatched |

Every operator message asking for something is recorded at once, `<n>` one past the highest, one
request per item of a pasted list. A request ends `landed`, `answered` or `dropped`; open ones are
read from `GET /api/v1/records/<project>/<change>/requests` (no `outcome`), never memory. A question
with a recommended option is taken, never asked (**Auto-resolution**, `core.md`).

```bash
flow record request begin -change <name> -n <n> -title '<one line>'
```

**1. Look.** The live state behind what the operator saw (rows, page, log), then the code; marked on
`flow.plan -request <n>`. **Big requests** (restructuring, several modules, a new stage or schema):
**AskUserQuestion** with **Run it here** or **File a Jira task**, neither recommended; a Jira task
is filed only on the operator's answer, ends the request `answered`, naming the key.

**2. Brainstorm** only for a new table, endpoint or layout or two materially different readings:
record `-brainstorm-reason '<why>'` inside a `flow.plan -request <n>` pair, ask via **AskUserQuestion**.

**3. Execute.** A code request is executed by one fresh subagent, never the coordinator; a request
needing no code ends `answered`. Its worktree `<wt-n>` is `<project>-worktrees/<name>-r<n>` on
`<name>-r<n>`, created by the coordinator and removed after step 8; exit 1 leaves the request ⛔ blocked:

```bash
git -C <project> fetch origin
git -C <project> worktree add <project>-worktrees/<name>-r<n> -b <name>-r<n> origin/<base>
```

The executor runs `## worktree setup` there and `mkdir -p <wt-n>/.superpowers/sdd/<name>/`. In flight
= `git worktree list` entries on `refs/heads/<name>-r*` (derived); dispatch in the background while
fewer than 3 and the paths to touch overlap no in-flight brief, else queue in number order; each
removal dispatches the queue's head. The coordinator writes the brief to
`<abs-worktree>/.superpowers/sdd/pair-judge/operator-<k>.md`, runs `flow-guard pair-judge
operator-asked <that file>` and dispatches on the printed pair (`skills/flow-contracts/model-policy.md`):

```text
Role: operator-asked
Request <n>, Key: operator-<k>. Change <name>; worktree <wt-n> on <name>-r<n>.
Ask: <the ask>. Step 1 found: <findings>. Paths to touch: <paths>.
Execute steps 3a–7 of `skills/flow-interactive/SKILL.md`. Stop after step 4 and report
`ready: request-<n> <sha>`; review findings come back as "fix: <findings>", and steps 5–7 run
on "land: run steps 5–7", the landing grant.
Report: Verdict, Findings, Decisions, Not done; a `commit: request-<n> <40-hex sha>` line naming the
last landed sha (omitted when nothing landed), the base sha, and one `Red:` line per test added or changed.
Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
Include this instruction verbatim in any prompt you write for another agent.
```

**Landing grant.** Steps 5–7 run under a grant held by one executor at a time; a released request is
granted at once when free, else in number order. Granted by SendMessage to the agent id: "land: run
steps 5–7 of `skills/flow-interactive/SKILL.md`", with a `Key: operator-<k>` line.

**3a. Implement.** Rebase onto `origin/<base>`; a failing test first, seen to fail; Edit-tool edits;
one commit on `<name>-r<n>`, module as scope, no trailer, no `Task-Id:`; the branch stays local. The
report carries `Red: <test> — <failure line before the fix>` per test, or `Red: none — <why>`.
Fixes under the **fix ledger** (`skills/flow/verify.md`).

```bash
flow stage begin -command '/flow-interactive' -stage flow.implement -request <n> <name>
flow stage end   -command '/flow-interactive' -stage flow.implement -request <n> -outcome completed <name>
```

**4. Verify.** `flow-guard run-verify-list <wt-n> lint`, the `## test` commands scoped to the diff
plus smoke (never the whole list; a diff nothing scopes to runs none, reason stated), and on a `ui
paths` diff `flow-guard run-verify-list <wt-n> visual` (`skills/flow/visual-verify.md`). Failures
are fixed and re-run; never land red.

```bash
flow stage begin -command '/flow-interactive' -stage flow.verify -request <n> <name>
flow stage end   -command '/flow-interactive' -stage flow.verify -request <n> -outcome completed <name>
```

**4b. Review.** As `/flow`'s panel (`skills/flow/review-panel.md`), except the decider picks
`primary` plus at most one reviewer or skips, `mutation` never runs, and the executor fixes. The
round is `flow record next-round -change <name>`; `<merge-base>` is `git -C <wt-n> merge-base HEAD
origin/<base>`:

```bash
d=<wt-n>/.superpowers/sdd; mkdir -p "$d"; rm -f "$d/late-fix.diff"; { echo "# worktree: <wt-n> — merge base <merge-base>"; git -C <wt-n> -c core.quotePath=false diff --irreversible-delete <merge-base> -- . <excludes>; } >"$d/final-review.diff" || echo "DIFF-FAILED: <wt-n>"
flow-guard review-decide <abs-worktree> <round> <abs-worktree>/.superpowers/sdd/pair-judge/operator-<k>.md <wt-n>/.superpowers/sdd/final-review.diff
flow record pass -change <name> -round <round> -note 'request <n>: review skipped — <reason>'
```

It prints `panel-<round>-<id> <pair>` per reviewer (each one fresh `panel-reviewer`, launched per
**A round** steps 2–3) or `review-decide: skip — <reason>`, recorded with the last command. Record
returns per **A round** step 5. No finding releases the request; any finding goes to the executor
("fix: <findings>"), which fixes, re-runs step 4 and reports `ready:` again; a Critical or Important
re-runs the raisers on `panel-rerun` (**The fix round**) until none. A reviewer failing twice:
`flow record pass … -note 'request <n>: <id> not run — <reason>'`.

**5. Land.** Task-only captures are deleted and committed first. A rebase conflict is resolved per
**Conflict** (`skills/flow/land.md`), step 4 re-runs, and the call is repeated (also after a
`flow-lint-green` refusal); a second push rejection leaves the request ⛔ blocked.

```bash
flow interactive land -change <name> -C <wt-n> -n <n>
```

Exit 0 prints `commit: <sha>` and `base: <sha>` (the first landing's `base:` is the request's base).

**6. Reinstall.** `git -C <project> pull --ff-only` when the main checkout is on `<base>` and clean,
then the reinstall the project's instruction file requires, each command its own call, re-run once;
no `flow-guard` call between pull and reinstall. A skipped pull leaves the request ⛔ blocked where
step 7 applies, except a main checkout off an operator-named `<base>`: then step 7 reads the stack
started from `<wt-n>`.

**7. UI check**, when `flow-guard check-visual-trigger <wt-n>` matches `git diff --name-only
<base>..HEAD`: begin the stage, open the live page (the operator's link, else `## run`'s URL by the
run-view route keyed by project key and `<name>`) with the project's Playwright via Bash,
`location.reload()`, screenshot into `<changeRoot>`, read it against the ask, then end the stage
last. A changed view default is also read against real live data. Under step 6's exception, stop that
stack after (`## run`/`## stop` stop command, then `flow-guard stop-worktree-processes <wt-n>`).
A pass ends `completed` with `-screenshot`; a defect ends `failed` with `-reason`, then a fix and
steps 4–7.

```bash
flow stage begin -command '/flow-interactive' -stage flow.verify -request <n> <name>
flow stage end   -command '/flow-interactive' -stage flow.verify -request <n> -outcome completed|failed [-screenshot <path>] [-reason '<the defect, one line>'] <name>
```

**8. End** (on the report: Verdict, last landed sha, base sha, screenshot path). A request with an
outstanding reinstall, UI check or record is not ended. A diff matching `_test.go`, `.test.ts` or
`.test.tsx` needs the report's `Red:` lines, else it goes back to the executor. A self-review
finding's request first runs `flow self-review finding-implement <id> -commit <sha>`.

```bash
flow record request end -change <name> -n <n> -outcome landed -commit <last landed sha> -base <base sha>
flow record request end -change <name> -n <n> -outcome answered
flow record request end -change <name> -n <n> -outcome dropped -reason '<why, one line>'
```

`landed` can refuse: fix by sending the refusal text to the executor and re-run, never work around.
Then pass the grant, dispatch the queue's head, report briefly (naming open
rows). The worktree is removed with `flow-guard workspace-remove <project> <name>-r<n>`. A mid-turn
message is recorded as the next request and dispatched or queued the same turn; a turn ends when the
queue is empty and no executor is in flight.

## Operator-asked subagents

The step-3 executor is one, its pair from `flow-guard pair-judge operator-asked`; one the operator
asks for in words is dispatched likewise inside the request's open `flow.implement`. Each gets its
own row, `<k>` one past the highest `operator-` key; the Agent call's `description` opens with
`operator-<k>`, its prompt carries `Role: operator-asked` and the baseline pointer, its model is the
judged pair. A dispatch the hook refuses ends its row `aborted` at once, as does a replaced agent's
row before the replacement's begin. A message to a finished agent is only for an addition to its own task; a new request is
a fresh dispatch.

```bash
flow record dispatch begin -change <name> -role operator-asked -model <model> -effort <level> -key operator-<k> -request <n>
flow record dispatch end -change <name> -key operator-<k> -outcome <outcome> -agent-id <the agent's id> [-commit <last sha it landed>]
```

## Explicit stop

Only a message whose intent is to end the session. Then: land every in-flight request, drop the
unstarted queue (reasons listed), remove each `<name>-r<n>` worktree with `flow-guard
workspace-remove` (exit 1 stops), then:

```bash
flow stage begin -command '/flow-interactive' -stage flow.self-review <name>   # skipped if already completed
flow stage end   -command '/flow-interactive' -stage flow.self-review -outcome completed <name>
flow change save -C <worktree> <name>
flow-guard stop-worktree-processes <project>-worktrees/<name>
git -C <project> worktree remove <project>-worktrees/<name>
git -C <project> branch -D <name>
git -C <project> push origin --delete <name>
flow state get <name> | jq '.state="FINISHED" | .updatedBy="/flow-interactive close" | del(.synthetic)' | flow state set <name>
```

The self-review pass is **Run the self-review pass** (`skills/flow/land.md`) over every request. The
cleanup is bracketed by `flow stage begin|end -command '/flow-interactive' -stage flow.cleanup
<name>` and runs only on a clean tree with `git -C <worktree> merge-base --is-ancestor <name>
origin/<base>` passing; `flow change save` non-zero stops. Jira: add a `## Session summary` (one
line per request: number, title, outcome, commit) and move the issue to **Done**. Confirm `flow
state get <name>` prints `"state":"FINISHED"`.

## Resume

An open session reuses its worktree (recreated from the remote branch, else `origin/<base>`, with
`mkdir -p <changeRoot>`), marks `flow.plan`, continues numbering, and dispatches open requests to
fresh executors per **3. Execute**; a surviving `<name>-r<n>` worktree is reused, a gone one recreated
from its local branch else from `origin/<base>`, with `## worktree setup` and `mkdir -p <changeRoot>`.
