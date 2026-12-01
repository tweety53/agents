---
name: flow-self-review
description: Run a change's self-review pass, a read-only one-shot dispatch — inside `/flow`'s integrate and `/flow-interactive`'s stop, or standalone from the context bundle flowd saved at cleanup; file at most three high-impact findings in the flow store, fixing and landing nothing. Standalone, not a pipeline stage.
user-invocable: false
allowed-tools: Bash(git:*), Bash(flow:*)
license: MIT
compatibility: Standalone, requires the change's default branch, or its `--base` branch, to be checked out and a context bundle saved in flowd.
---

Run a change's self-review reasoning pass — the only one the pipeline has — over the bundle
`/flow`'s run 1 (**Run the self-review pass**,
`skills/flow-contracts/finish-contract-run1.md`, canonical for that bundle's shape) or **Explicit stop**
(`skills/flow-interactive/SKILL.md`) assembles: inside that run, or standalone, over the one
run 2's cleanup saved in flowd (`flow change save`). This file is canonical for the seven angles, what is filed and the store record. **The pass
does not run in this session**: step 2 dispatches it, one-shot, on the pair this file names —
never the model this session runs on.

**The pass is read-only and filing-only.** It fixes nothing, lands nothing, creates no worktree
or branch, and dispatches no fixer or reviewer: its whole output is at most three high-impact
findings filed through `flow self-review` (step 3), and every other finding recorded `noted`.

**This is not a pipeline stage.** It takes one change name, writes no
per-change state file, and marks no `flow stage` call.

**No flags.** The only argument is the change name.

**Announce at start:** "Using flow-self-review."

## Workflow

### 1. Resolve and refuse

Read the bundle with `flow self-review bundle -change <name>`, run from the main checkout — outside
the change's worktree it prints the bundle flowd saved —
writing its stdout to `<sr-dir>/bundle.md`, never printing it. Its exit 1 — flowd holding none,
or flowd unreachable, its stderr saying which: print `no saved bundle for <name>` or
`flowd unreachable` with that line, and stop.

`git branch --show-current` must be `<landing-branch>`: `<default-branch>` (the project's own default branch), or a `--base` change's `<base>` — a branch other than the change's own (`spectre/<name>`, `<name>` on `/flow-interactive`). A
checkout on any other branch: print the branch and stop.

**Both refusals bind a standalone pass only.** A pass run inside `/flow`'s integrate or
`/flow-interactive`'s stop has its bundle at `<sr-dir>/bundle.md`, runs on the change branch, and starts at step 2.

### 2. Read the bundle and run the seven angles

**This session passes file paths, never file contents.** Every handoff between this file's steps
is a file in `<sr-dir>`, `<state-dir>/self-review/<name>/`, `<state-dir>` being the path `flow
state dir` prints — outside every checkout, never committed. The one exception is the pass's own output: the harness refuses a subagent's Write under `<sr-dir>`, so the pass hands back `findings.md`'s full content and this session writes it. This session reads each dispatch's
hand-back, never the files it names, save where a step below says it reads one; every judgement —
which findings are filed, and when a step runs again — stays this session's.
Before the pass is dispatched, this session empties `<sr-dir>` of every file but `bundle.md`, so a re-run never fills an earlier run's draft. A pass already run is never run again: while the change holds a completed `self-review-<name>-pass` row (`flow record dispatches -change <name>`), this session keeps `<sr-dir>` whole, dispatches no pass and resumes at step 3 from `<sr-dir>/findings.md`.

Dispatch the pass, in-run and standalone alike: key `self-review-<name>-pass`, on the pair
`flow-guard pair-judge self-review-pass <the prompt's file>` picks from the `self-review-pass` row
of **Allowed pairs** (`skills/flow-contracts/model-policy.md`) — the `<model> <effort>` below — its prompt naming the bundle's path — `<bundle>`
standalone, `<sr-dir>/bundle.md` in-run — and `<sr-dir>`, and carrying this step's rules and READ-ONLY REVIEW. It hands back the full content of `<sr-dir>/findings.md`: every finding under an `F<n>` id, with its angle, its
evidence, its severity, its theme, `uncategorized` when none fits (**The theme list**, `skills/flow-self-review/themes.md`, which the pass reads), whether it is in scope, and the at most three it ranks highest by impact.
Beside that content it hands back its per-angle counts, those top ids, and whether it met a product defect. Before step 3, this session writes the returned file to its target path, byte for byte. This session keeps the filing and the
store rows. This session opens the pass's dispatch row itself, just before the dispatch — the
dispatch hook leaves `self-review-…` keys to it — and closes it when the pass hands back:

```bash
flow record dispatch begin -change <name> -role reviewer -policy-role self-review-pass -model <model> -effort <effort> -key self-review-<name>-pass -session-token self-review-<name>
flow record dispatch end -change <name> -key self-review-<name>-pass -session-token self-review-<name> -outcome completed
```

**Every suspected defect is traced to a verdict before the pass returns it.** Reproduced, it is a
finding; disproved, it is `noted`, the evidence that disproved it in its line. "Not traced",
"unverified" or a cause left unknown is never a classification: the pass traces it, read-only,
before it returns.

The pass runs the seven-angle table over the bundle, every angle explicit —
present-but-empty for an angle with no findings, never omitted:

| # | Angle | Label |
|---|-------|-------|
| 1 | Problems encountered, and what pipeline change would avoid them | `flow-fix` |
| 2 | What went well, and how to reproduce it | `flow-improvement` |
| 3 | Instruction gaps that cost review-panel or visual-verify fix rounds, and the generic implementer or reviewer prompt update that would have avoided them | `flow-prompt-tuning` |
| 4 | Token, time and wall-clock cost the run spent working or waiting, and what pipeline change would reduce it without quality loss | `flow-cost` |
| 5 | A guard, check, hook, refusal, lint rule, script or other automation that would have avoided a problem or removed a manual step | `flow-automation` |
| 6 | An instruction, guard or skill section that can be made smaller — merged, shortened or relaxed — without losing what it protects | `flow-simplify` |
| 7 | An instruction, guard or skill section that can be deleted outright: it never fires, never loads, or costs more friction than it saves | `flow-cut` |

A silent angle and a skipped angle are indistinguishable to a reader, which is why an empty angle says so.

Angles 6 and 7 read `<sr-dir>/prune-candidates.md`, the stdout of `flow-guard prune-candidates`, which this session writes after emptying `<sr-dir>` and names in the pass prompt beside the bundle: the registered guards that never ran and those that ran and never refused over the last 30 days, and each guard or hook with two or more incidents in that window — its count, minutes lost and latest symptom — and each `.md` under `skills/` no session loaded in that window, by the loads the removed `flow-skill-load` hook recorded per file, never per section, annotated with the condition of a conditional load set that names it. Skill loads are no longer recorded, so a never-loaded line rests only on loads recorded before that hook's removal and is never a candidate by itself; a window holding none prints `never-loaded: no load recorded in the window`. Its `never-loaded window:` line opens at the earliest recorded load, and the never-loaded lines say nothing about any time before it. Its exit 2 leaves its stderr line in that file instead, and the two angles then read the bundle alone. A line is a candidate, never a finding: the pass reads the guard's or section's text and call sites and reports a finding only where removing or shrinking it loses nothing the pipeline needs — a guard that never refuses because the mistake it catches stopped happening is a `flow-cut` finding; one that never refuses because it runs before every caller already got it right is not. Every finding of these two angles quotes the prune-candidates line it rests on in its `## Examples`.

Angles 1 and 5 read the bundle's `failed tool calls per dispatch` section — each dispatch's failed
tool calls, their trimmed error and the call that fixed them (absent when none failed). A failure
the agent caused and corrected is a finding when it recurs or its cause is a pipeline gap; it takes
the `agent-command-mistake` theme. No credential, `.env`, `~/.claude` or `~/.config` content is in it.

Angle 3 reads the run's review-panel findings and its visual-verify findings, each judged alone on its own severity — no severity
needs another alongside it. A Critical finding qualifies; an Important finding qualifies; a Minor
finding qualifies only when the pass judges it genuinely useful, meaning it is in a class the
prompts should handle and would recur. The verifier grades no severity: a visual-verify departure blocks the handoff
(`skills/flow/visual-verify.md`, **Steps 3–13**), so it is judged as an Important. A finding qualifies only when its root cause is a generic
gap in instructions:

- **`implementer`** — a rule in the implementer instructions (`skills/flow/implementer-brief.md`,
  `skills/flow/implement.md`, `skills/flow/fixer-brief.md`, `skills/flow/engineering-principles.md`) would have prevented the
  bad code.
- **`reviewer`** — either a **miss**, a defect raised only in a later round or by a later slot that
  a first-round reviewer instruction (`skills/flow/*-reviewer-prompt.md`) would have caught, or a **false positive**, a finding later
  disproved or withdrawn that cost a fix round for nothing. A visual-verify finding's reviewer
  is the verifier: its miss or false positive targets `skills/flow/visual-verify-verifier.md` or
  `skills/flow/visual-verify.md`.

A **late-round miss** — a finding a slot first raises in round 1 or later on a hunk that same slot
already reviewed, unchanged, in an earlier round — is traced to why the earlier rounds missed it,
whatever its severity: the pass compares that slot's earlier dispatches with the round that raised
it — the slot's reviewer prompt file at the change's merge base, the diff each was given, the
findings it returned. A generic instruction gap is a `reviewer` miss finding naming the rounds that missed it; any other cause — a re-run shown only the delta, or reviewer variance the
bundle cannot explain — is an angle-3 finding naming that cause.

An angle-3 finding's note opens with its trace, `prompt: <file> | slot: <slot> round <r> | fix: <sha>` — the prompt file the update belongs in, the review slot and round that raised the defect, and the commit that fixed it in the change — then states the defect class in one sentence with no names from the task, quotes the
current prompt text that shows no rule covers the class, names the prompt file the update belongs
in, and says why the update generalises rather than patching one incident. A finding that fails any
of those is not reported. **Zero findings is a normal result** — the angle then carries the
none-marker like any empty angle.

The visual-verify step is analysed on both of its halves, because its fix rounds are where a run
most often spends repeated rounds: its prompts, by the findings above, and its tooling — the capture,
the mockup comparison, the scripts and browser setup `skills/flow/visual-verify.md` drives. A
tooling gap that cost a visual-verify fix round — a capture that missed the state the defect was in,
a comparison that could not see it, a setup step that failed and was redone — is an angle-3 finding.

A `BLOCKED` stop the bundle records — a run halted by a defect of the flow tooling (**Fewest
operator actions**, `skills/flow-contracts/core.md`) — is an angle-1 finding like any other.

**A finding is filed only from the seven angles, and none is fixed.** An observation with nothing
to change is recorded `noted`, never filed. **The pass covers
the pipeline and the project's own dev tooling — build scripts, dev-stack and test-harness
config, guards — and nothing else.** A finding about the project's own product code is out of
scope: it is never filed, and goes to a fix run instead — a pass inside a run stops
here, at the end of this step (**the sweep**, `skills/flow-contracts/known-bugs.md`). A landing HEAD
whose UI no visual verifier saw is such a finding, never a risk line. The draft carries no
section beyond the seven angles.

**One combined pass** — never three separate reads. The pass covers what the bundle holds and
nothing beyond it.

### 3. File at most three findings

Nothing is asked and no Jira issue is created: the operator reads the suggestions on the Self-review
dashboard's **To review** tab, approves or declines each, and creates and plans any task themselves.
Only a high-impact finding is filed: a Critical or Important one (**Calibration**, `skills/flow/primary-reviewer-prompt.md`), and
**at most three per pass** — the three the pass ranks highest, from any angle; zero is a normal result. A Minor
finding is never recorded as a suggestion — `flow self-review finding` refuses `suggested` with `-severity minor` — and is
left out of the report. Each filed finding is recorded in step 4 as `suggested` (after its similarity check), one row each,
carrying its full `-detail`, written for the operator who decides on it and has not seen the run: one markdown body
with these headings, in this order — `## Proposal` (the one change asked for, one or two sentences), `## What happened`
(the situation in plain words: what the run was doing, what went wrong or well, and why that matters), `## Examples`
(the concrete incidents, one bullet each: `<where it happened> — <what happened>`), `## Current text` (the exact
sentence of the current prompt or contract that shows the gap, quoted; omit for a finding with no such text),
`## Proposed change` (each file and a fenced `diff` of the edit; omit when the change is not an edit),
`## Effort and risk` (three lines, `Effort: S|M|L`, `Touches: <files>`, `Risk: <one line>`, and a fourth, `Guard: new — <the guard's name> | extends <the existing flow-guard it extends>`, on a finding about a guard — one that adds a check, a refusal or a verdict — so the operator sees at once whether it asks for a new guard or more from one that exists, by searching `guard.Registry` first), `## Benefit` (what stops
happening or gets cheaper), `## Done when` (a checklist, one `- [ ]` item each) and `## Trace` (the prompt file, the
review slot and round that raised the defect, and the change's fix commit sha for a `flow-prompt-tuning` finding;
the bundle section or log line the finding came from for any other), so a later change can be tied back to
what prompted it.

**The detail is written to be read cold.** Say what happened as a short story in everyday words — the
situation, the thing that went wrong, what it cost — before any term of this pipeline; each pipeline term
(a slot, a round, a gate, a shard, a theme tag) is glossed in a few words the first time it appears, and a task
number, finding id or sha is never the only way a thing is named. Every example says what a person would have
seen, not only which step failed. State cause and effect in one sentence each, so the reader never has to join two
sections to see why the proposal follows from the evidence; never a finding-id-only reference to another
finding. A reader who knows the project but not this run must be able to approve or decline from the body alone.

A worked `suggested` `-detail`, a `flow-cost` finding graded Important
(`TestSelfReviewDetailExampleHasTheHeadings`, `stats/internal/repotest/worked_examples_test.go`,
checks its headings):

```markdown
## Proposal
On a large change, the reviewer prompt names the diff file instead of containing the whole diff.

## What happened
Review agents got a prompt file of about 270 KB, over the 256 KB an agent can read at once. Each first read failed and the agent had to page through, costing tokens on every reviewer.

## Examples
- Dispatch 38: reading the 421.9 KB diff failed.
- Dispatch 39: reading the 269.9 KB reviewer prompt failed.
- Dispatch 40: reading a 270 KB reviewer prompt failed.

## Proposed change
build-slot-prompt writes the diff path and a per-file index once the diff passes about 200 KB.

## Effort and risk
Effort: S
Touches: stats/internal/guard/buildslotprompt*.go
Risk: a reviewer skips hunks it would have read inline.
Guard: extends build-slot-prompt

## Benefit
No failed first read; fewer tokens.

## Done when
- [ ] The prompt for a 400 KB diff is under 256 KB
- [ ] A test pins the size

## Trace
Bundle, failed tool calls, dispatches 38 to 40.
```

### 4. Record every finding in the flow store

One call per finding, every disposition alike, before step 5 — the filed ones `suggested`, every
other in-scope finding `noted`:

```bash
flow self-review finding -change <name> -angle <label> -disposition suggested|declined|noted [-severity critical|important|minor] -note '<the finding, one line>' [-detail '<markdown>']
```

`-note` opens with the finding's theme prefix, `uncategorized` for a finding no tag fits (**The theme list**, `skills/flow-self-review/themes.md`).
Before recording each `suggested` finding, and before an `uncategorized` one, the pass runs `flow self-review similar '<the finding in a few words>'` and reads the earlier findings it prints; it ranks the project's recorded findings by their wording, and a close match shows which theme the earlier one took. Each hit carries its `disposition` and, on a suggestion, its `reviewStatus`. A close match to an earlier suggestion with `reviewStatus` **declined** is recorded `noted`, never `suggested`, its note naming the match. A close match to one still `to-review` is still recorded `suggested`, its `## Examples` naming the earlier finding.

When a landed commit implements a `suggested` finding, `flow self-review finding-implement <id> -commit <sha>` marks it: it leaves `to-review` as `approved` with the reason `implemented in <sha>`, repeating it changes nothing, and an unknown id exits 1. Never record a second finding for the same thing.
`-detail` is required for `suggested`; `-severity` is the grade the pass gave the finding, required for `suggested`, which `flow self-review finding` refuses without it, and omitted for `declined` or `noted` when the pass gave none. A store failure is one
warning line and the pass continues to the listing below.
A row is stated as recorded only once `flow self-review findings -change <name>` lists it: read that listing before step 6 and record every row it lacks again; a store that still refuses is reported `BLOCKED` with its output (**The flow tooling is never patched mid-run**, `skills/flow-contracts/core.md`).

### 5. Delete the scratch directory

No report is written or committed: the findings live in flowd. Delete `<sr-dir>` once step 4's
listing holds every row.

### 6. Report

One line per finding — its angle, what it was, and `suggested` or `noted` — then
the suggestions recorded (the count), each theme miss the pass handed back, and each product defect the pass met (**the sweep**,
`skills/flow-contracts/known-bugs.md`).

## Guardrails

- **Never** edit, commit, push or land anything: the pass and this session are read-only, save
  `<sr-dir>` and the `flow self-review` store rows.
