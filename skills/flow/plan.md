# Plan

`/flow`'s planning phase, from kickoff to the plan gate: resolve the change, write `STARTED`,
create the worktree, settle the design with the operator, write the artifacts and the plan, check
the plan, and hand off. Loaded by `skills/flow/SKILL.md` on a creating run and on a run finding
`STARTED`.

## 1. Kickoff

**Resolve the linked Jira issue first** — it decides the change name — per **Resolution (how
`jiraIssue` is decided)** (`skills/flow-contracts/core.md`). This is the only phase that resolves
a key. Then the name:

- **With a linked issue**, enumerate the candidate set (**Change name resolution (all `/flow*`
  commands)**, `skills/flow-contracts/core.md`): exactly one candidate whose name starts with
  `<lowercased-key>-` is this change, resumed at its recorded state, announcing which; more than
  one is an **AskUserQuestion** listing each (name, state, last modified); none means the name is
  `<lowercased-key>-<slug>` (**Change naming**, `skills/flow-contracts/core.md`).
- **Without one**, the descriptive slug alone, kebab-cased from the name or description given;
  with neither given, the candidate set restricted to changes with incomplete planning artifacts.

A name already recorded at `STARTED` continues at **Resuming at `STARTED`** below.

**Transition the issue to In Progress now** (**Transitions**, `skills/flow-contracts/core.md`). A
failure is one skipped-with-reason line and planning continues.

**Mark `flow.plan` begun and write `STARTED`** (**State file**, `skills/flow-contracts/core.md`):

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
```

```json
{
  "state": "STARTED",
  "branch": null,
  "worktrees": {},
  "artifactUrl": null,
  "jiraIssue": "<resolved key, or null>",
  "prUrl": null,
  "updatedBy": "/flow"
}
```

**Then create the worktree, before any file is read or written for this change.** From here on
the main checkout is never read, checked out, staged, committed or written by any phase of
`/flow`; every path below resolves inside `<project>-worktrees/<name>`.

```bash
flow-guard kickoff-worktree <project> <name> [<base>]
```

It adds the worktree on `spectre/<name>` — tracking the remote branch when an earlier run pushed
it, else a new branch from `origin/<default-branch>` — records it in the state, runs the project's
`## worktree setup` commands and pushes the branch (**Branch backup**,
`skills/flow-contracts/git-boundaries.md`). `<base>` is the run's `--base <branch>`
(`skills/flow/SKILL.md`), omitted when none was given. Exit 0 prints `worktree: <abs-worktree>` and
`merge-base: <sha>`. Exit 1 or 2 ends the turn, naming the command and its output.

## Resuming at `STARTED`

Find where the run left off from what is on disk, never from a judgement of how finished a file
looks. `<sdd>` is `<abs-worktree>/.superpowers/sdd`; take the first point that holds and state it:
"resuming `<name>` at `<point>`."

1. **No worktree** — `git worktree list` names no `<project>-worktrees/<name>`: run the worktree
   step of **1. Kickoff**, then take the next point.
2. **Design not approved** — no `<sdd>/planner/round-<r>.md` `## Answers` records the operator's
   explicit approve: resume **2. Design** at the round after the last one, its relay first when
   that round has no `## Answers`.
3. **Plan not done** — `flow record decisions -change <name>` names no decision: a final planner
   (**3. Artifacts and plan**), its prompt naming every artifact already under `<changeRoot>` —
   it keeps what is written and completes what is missing — then **4. Plan check** onward.
4. **Otherwise** — go to `skills/flow/implement.md`, which follows the newest recorded decision.

## 2. Design

**The parent never brainstorms or writes the plan itself; a `planner` dispatch does.** Write the
ticket — the Jira issue, or the operator's request verbatim — to
`<sdd>/planner/ticket.md` first. Every planner dispatch is fresh and one-shot, on
`subagent_type: flow-planner`, `model` and `effort` from the `planner` role's pair (**Model and
effort**, `skills/flow-contracts/model-policy.md`); its prompt carries `Role: planner`, the two
agent-baseline sentences, the report-tersely line, the change name, the absolute worktree, this
file's path and the line **"Dispatch no agent: read the code yourself with Read, Grep, Glob and
Bash."** Its `description` opens `plan-<n>`, `<n>` counting this run's planner dispatches from 1.
No `fork` from kickoff to the plan gate.

**A design round.** The planner reads the ticket, `<sdd>/planner/findings.md`, the latest
`round-<r>.md` with its `## Answers` — never an earlier round file — and the code, then writes
`<sdd>/planner/round-<r>.md`. **Findings outlive the round:** what it learned from the code — each
fact with its `path:line` — is appended to `findings.md`, so a later round reads it instead of
exploring again. The round file holds:

- `## Summary` — at most ten lines: what the answers settled and what is still open; no
  auto-taken decision;
- the design draft, carrying `### Settled` — every answer so far, the operator's words verbatim
  beside the question — so the latest round file alone is the design's whole state;
- `## Questions` — each `### Q<n>. <question>` with `**Context:**` (two to five plain sentences an
  operator who has not read the code can decide from: what is decided, where it shows, why it is
  open, what each option changes; no ids or shorthand) and two to four options, each with its
  one-line consequence, one marked recommended where one honestly is; the convergence confirm last;
- `## Auto-taken` — one line per ambiguity it took itself, `<decision id>: <chosen> — <what it was
  chosen over>`.

It asks the operator nothing.

**What is asked.** An ambiguity — any requirement, scenario, name, format, state, edge case,
ordering (the key or sort pairing two collections included), error behaviour or scope boundary
the request, the ticket, a mockup and the code leave open — is asked when the operator would care:
the options are different approaches; none can honestly be recommended (an answer contradicting an
earlier one, both quoted, included); a wrong pick is costly to undo once landed (persisted data, a
public API, file format, CLI or cross-repository contract, a deletion, permissions, security,
privacy, money); the pick adds or drops something the ticket or a mockup states; or the options
differ by a task or more with no lead from the ticket. Every other ambiguity takes its recommended
option under `## Auto-taken` and as a `## Decisions` entry. Now-or-later is never asked: now is
taken. A question stays held until the operator's own answer closes it; silence answers nothing.
A ticket that already carries the design answers what it settles; only what it leaves open is
asked, and the approval is never taken from it. A reported defect is confirmed on the base first;
one already fixed is recorded with its fixing commit and planned no task. A design over about 15
tasks or 25 frames asks which slices to split into; the answer narrows this change to the first
slice, and each other slice is filed once planning ends as its own Story opening `Split from
<KEY>` and moved to **Slice queue** (**Transitions**, `skills/flow-contracts/core.md`).

**Relay.** The parent publishes the prototype with the Artifact tool when the round wrote or
changed it, prints the round's `## Summary` verbatim and the round file's absolute path (the
prototype's URL beside them), prints each question's `**Context:**`, asks `## Questions` verbatim
and no other — four to an **AskUserQuestion** call in file order, the prototype URL appended to the
question that depends on it, or else to the confirm — and appends the answers verbatim under the
round file's `## Answers`. It never answers a question itself. An operator message mid-planning is
appended the same way. Before asking anything, a non-empty `## Undrawn` is drawn first (**UI and
mockups**, below).

**Convergence.** A round ends on **Anything unclear before I move on?** with **Approve the design
and move on** *(recommended)* and **Another round — I have something**, preceded by what the round
believes settled. Asked alone, its approve option's `preview` carries the full design draft. Only
an explicit approve ends the rounds; any other answer, silence included, dispatches round `<r+1>`.
No round count ends planning. Under `## decisions: recommended` (**Auto-resolution**,
`skills/flow-contracts/core.md`) approve is taken unasked.

### UI and mockups

Only when the change carries UI or can alter what a user sees.

- **Mockups** are read from where `## visual verification` declares them
  (`skills/flow-contracts/project-configuration-visual.md`), never copied into an app repository; a
  design a missing mockup specifies is not approvable until it is there.
- **Shared constants** the frames share — bar heights, title y, colours, row heights, label
  wording — are read from the app's own token file and listed in `design.md` under
  `## Shared constants`, ``- `<name>`: <value> — <token and file>``. A frame that disagrees is
  corrected, or the list changed by a recorded decision; two cited frames that disagree name the
  governing frame and why. Every colour a cited frame uses maps to a theme token, never a hex.
- **A computed rule** behind rows, titles or copy is run for each cited frame; every mismatch is
  decided before approval.
- **Every visible element a task builds is drawn before approval.** List in `design.md` under
  `## Undrawn` each element, state, icon, copy string, alignment and chrome variant no cited frame
  draws, and each icon the project's icon set lacks. With a `design repo` row declared, the parent
  dispatches **The designer** (`skills/flow/designer-brief.md`) for the whole list before asking
  anything; without one, the planner draws every item into the prototype and empties the list. The
  answer to an undrawn item is always draw, never a question. The design is not approvable while
  `## Undrawn` holds an item.
- **A visible change with no mockup is prototyped**: a clickable single HTML file under `<sdd>/`
  with sample data, built on the app's own shell, theme, tokens and component classes, drawing the
  proposed page alone, iterated each round until approved. The planner only writes the file; the
  parent publishes it (where it cannot, prints the path and says so). `design.md`'s `## Context`
  cites the approved file and its URL as the spec implementation and `flow.verify` compare against;
  any later departure from it is fixed to match (**A departure from the mockup**,
  `skills/flow-contracts/core.md`).

## 3. Artifacts and plan

One final planner dispatch, after the approve, from the approved round file and its answers:

```bash
spectre new "<name>"   # in the worktree; exit 1 `already exists` on a resume: revise in place, never --force
```

It fills `<changeRoot>` (`<project>-worktrees/<name>/spectre/changes/<name>/`, gitignored, never
staged), keeping every stub heading:

- **`proposal.md`** — `## Why` and `## What changes`.
- **`design.md`** — `## Context`; `## Decisions`; `## Open questions`, present and empty (an entry
  an earlier design left open is asked before the plan is written); `## Recommended approach`;
  `## Critical files`; `## Existing code to reuse` (path and symbol, or `none — <reason>`);
  `## Verification`; `## Non-goals` and `## Risks` (each may be `none — <reason>`); `## Reads` for a
  new or changed query, list endpoint or scheduled scan — per read its most rows, what bounds it and
  its index, else `None`; `## Live check` for a change touching a running service or stored state,
  else `None`. A `## Decisions` entry is `### <the decision>` with `**ID:**` (kebab-case, assigned
  once), `**Chosen:** <option> — <rationale>` and `**Considered:** <each option and why it lost>`;
  an overturned decision gets a new entry naming the old ID, never an edit.
- **`tasks.md`** — written to superpowers:writing-plans quality (read from its file, on Claude Code
  the newest `~/.claude/plugins/cache/*/superpowers/*/skills/writing-plans/SKILL.md`), in spectre's
  shape: a column-0 `- [ ] <n>. <title>`, `<n>` a flat integer, its steps `  - [ ] **Step N: …**`
  beneath. Each task carries, each on its own column-0 line, `**Files:**` (repo-relative,
  backticked), `**Tests:**` (backticked, or `none`), `**After:**` (`Task <id>[, <id>…]` or `none`),
  optional `**Size:**` (`small|medium|big`; `big` for a task filling most of an implementer's
  context) and `**Commit:**` (the subject, its scope the module its files carry).

**Keep the plan plain:** a behaviour the design decides is pinned by a named test, built so the
nearest wrong version of the rule fails it, its expected value walked through the rule; a task's
verify step runs its own lint and tests by name and installs nothing; a premise about a tool or
library is checked first and the task says what the check showed; a multi-repository plan sorts
tasks under `## <repository>` headings; every signature stays within the limits the project's lint configuration declares; a task cites its
decision as `**Decision:** <id>`; a task verifying a reported behaviour opens with "reproduce on the
untouched tree before any edit"; UI tests reach controls by role, label, text or test id and never
wait out a production timeout; a capture task writes once then runs `verify` once on the same specs;
a mockup view gets a full-page capture per cited frame with a fixture reaching its state; a change
that alters user-visible behaviour, a command, a flag, a file format or the pipeline plans a task
naming `<project>/README.md`; a rule whose reasoning lives in `docs/rationale/` lists that appendix.

It runs `spectre validate "<name>"`, repairs every exit-1 finding (exit 2 stops the plan), and
returns `PLAN-WRITTEN` — or `QUESTIONS` the moment writing surfaces an ambiguity **2. Design** would
ask, the next `round-<r>.md` holding it; the parent relays it and a fresh final dispatch takes the
answers. A dispatch returning a failure it could not clear is redispatched fresh once with that
output; a second failure stops the run with both returns.

## 4. Plan check

```bash
flow-guard plan-check <worktree> <changeRoot> <abs-worktree>/.superpowers/sdd/decision.json
```

Its header is canonical for the call and its exits; `skills/flow/plan-check-prompt.md` is
canonical for the checks and the decision. It writes `<sdd>/plan-check.md` and the decision; exit 1
(the decision unusable twice — there is no made-up fallback) and exit 2 stop the run with its
stderr. The report's last line decides:

- **`PLAN-CHECK-CLEAN`** — go on.
- **`PLAN-CHECK-FINDINGS <n>`** — one fresh final planner, its prompt naming the report, triages:
  it fixes in the artifacts each finding with one obvious fix; a finding whose fix would change a
  `## Decisions` entry returns `QUESTIONS`, quoting it verbatim beside the options, relayed as a
  round; each finding still standing goes into `design.md`'s `## Risks` as `Accepted: <finding> —
  <why>`, a contest naming the `path:line` it rests on. It re-runs `spectre validate` and returns
  `PLAN-WRITTEN`; nothing is checked a second time.
- **`PLAN-CHECK-NOT-RUN`** — say so on the `**Plan check:**` line and go on, never as clean.

**A changed `tasks.md` re-decides once**, whenever it changed after the check — triage or an
operator's change: `flow-guard plan-check … -decide-only` rewrites `decision.json` (or keeps it when
the plan's shape is unchanged) and leaves `plan-check.md` as it is.

Record the decision, end the mark and print the handoff:

```bash
flow record decision -change <name> -file <abs-worktree>/.superpowers/sdd/decision.json
flow stage end -command '/flow' -stage flow.plan -outcome completed <name>
```

**A plan the operator wants changed** — a message before `/flow <name>` runs — is written verbatim
to the latest round file's `## Answers` and taken by a fresh final planner as a `QUESTIONS` return
is; then re-decide and print the handoff again.

## The `STARTED` handoff block

**`/flow` has no gate question**: the run ends here, and the next `/flow <name>` implements on a
fresh context. The block is the run's final message, whole; a conditional line prints only when
its condition holds.

````text
## Plan ready

<2–4 lines: what the plan implements, in product terms, from `proposal.md`'s `## What changes`>

**Decision:** <groups as task lists> · panel <slot (pair), …> · visual <verify>
**Design:** <absolute path of design.md>
**Plan check:** <absolute path of the report — clean | <n> fixed, <n> accepted | not run>
**Prototype:** <the Artifact URL `design.md`'s `## Context` cites — only when it cites one; where none could be published, the file's path and that it was not published>
**Jira:** <the skip reason, or the line appended to the description — only when a Jira call failed or the run appended>

Next:
/clear
```
/flow <name>
```
````
