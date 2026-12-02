---
name: flow-self-review
description: Run a change's self-review pass, a read-only one-shot dispatch — inside `/flow`'s integrate and `/flow-interactive`'s stop, or standalone from the context bundle flowd saved at cleanup; file at most three high-impact findings in the flow store, fixing and landing nothing. Standalone, not a pipeline stage.
user-invocable: false
allowed-tools: Bash(git:*), Bash(flow:*)
license: MIT
compatibility: Standalone, requires the change's default branch, or its `--base` branch, to be checked out and a context bundle saved in flowd.
---

The self-review pass over the bundle `/flow`'s run 1 (`skills/flow-contracts/finish-contract-run1.md`,
canonical for its shape) or **Explicit stop** (`skills/flow-interactive/SKILL.md`) assembles, or,
standalone, the one flowd saved at cleanup. This file is canonical for the seven angles, what is
filed and the store rows. It takes one argument, the change name; it writes no change record and
marks no `flow stage`. **Announce at start:** "Using flow-self-review."

**The pass is read-only and filing-only.** It fixes nothing, lands nothing, creates no worktree or
branch and dispatches no fixer or reviewer: its output is at most three high-impact findings filed
as `suggested`, every other in-scope finding recorded `noted`.

## Workflow

### 1. Resolve and refuse

Standalone only: write `flow self-review bundle -change <name>`'s stdout, run from the main checkout,
to `<sr-dir>/bundle.md` (`<sr-dir>` is `<flow state dir>/self-review/<name>/`), never printing it;
its exit 1 prints `no saved bundle for <name>` or `flowd unreachable` and stops. `git branch
--show-current` must be the change's landing branch, never its own; any other prints the branch and
stops. Inside a run the bundle is already at `<sr-dir>/bundle.md` and the pass starts at step 2.

### 2. Read the bundle and run the seven angles

A change already holding a completed `self-review-<name>-pass` row (`flow record dispatches
-change <name>`) keeps `<sr-dir>` whole, dispatches nothing and resumes at step 3 from
`<sr-dir>/findings.md`. Otherwise empty `<sr-dir>` of all but `bundle.md` and dispatch one fresh
read-only subagent, key `self-review-<name>-pass`, on the pair `flow-guard pair-judge
self-review-pass <prompt>` picks, its prompt naming the bundle and `<sr-dir>` and carrying this step
and the baseline pointer. This session — never the subagent; the dispatch hook leaves
`self-review-…` keys to it — opens the row just before the dispatch and closes it on the hand-back:

```bash
flow record dispatch begin -change <name> -role reviewer -policy-role self-review-pass -model <model> -effort <effort> -key self-review-<name>-pass -session-token self-review-<name>
flow record dispatch end -change <name> -key self-review-<name>-pass -session-token self-review-<name> -outcome completed
```

The pass hands back `findings.md`'s content — each finding as `F<n>`, its angle, theme tag, evidence, severity
(**Severity**, `skills/flow/reviewers.md`), scope, and its top three by impact — which this session
writes to `<sr-dir>/findings.md` byte for byte. Every suspected defect is traced to a verdict first:
disproved, it is `noted` with the evidence. Every angle is reported, an empty one saying so:

| Angle | Label |
|-------|-------|
| A problem met, and the pipeline change that avoids it | `flow-fix` |
| What went well, and how to repeat it | `flow-improvement` |
| A prompt gap that cost a review or visual fix round — a reviewer miss, a false positive, an implementer rule missing | `flow-prompt-tuning` |
| Tokens or wall-clock spent working or waiting, and how to cut it without quality loss | `flow-cost` |
| Automation that would have avoided a problem or a manual step | `flow-automation` |
| An instruction, guard or section that can shrink without losing what it protects | `flow-simplify` |
| One that can go: it never fires, never loads, or costs more than it saves | `flow-cut` |

The pass covers the pipeline and the project's dev tooling, nothing else. A product-code defect is
never filed: inside a run the pass stops at the end of this step and the run fixes it (**the
sweep**, `skills/flow-contracts/known-bugs.md`).

### 3. File at most three findings

Only a Critical or Important finding is filed, at most three, the pass's top ranked; zero is normal.
Nothing is asked and no Jira issue is created: the operator approves or declines each on the
Self-review dashboard. Each carries a `-detail` written for a reader who has not seen the run —
plain words before any pipeline term, every example what a person would have seen — with these
headings in this order: `## Proposal`, `## What happened`, `## Examples`, `## Current text` and
`## Proposed change` (each omitted when it has nothing), `## Effort and risk` (lines `Effort: S|M|L`,
`Touches: <files>`, `Risk: <one line>`, and on a finding about a guard `Guard: new — <guard>|extends <guard>`),
`## Benefit`, `## Done when` (`- [ ]` items) and `## Trace`.

A worked `suggested` `-detail`, a `flow-cost` finding graded Important
(`TestSelfReviewDetailExampleHasTheHeadings`, `stats/internal/repotest/worked_examples_test.go`):

```markdown
## Proposal
On a large change, the reviewer prompt names the diff file instead of containing the whole diff.

## What happened
Review agents got a prompt file of about 270 KB, over the 256 KB an agent can read at once. Each first read failed and the agent had to page through, costing tokens on every reviewer.

## Examples
- Dispatch 38: reading the 421.9 KB diff failed.
- Dispatch 39: reading the 269.9 KB reviewer prompt failed.

## Proposed change
write-panel-diff prints the diff's size, and a prompt over 200 KB names the diff by path only.

## Effort and risk
Effort: S
Touches: stats/internal/guard/plans/writepaneldiff.go, skills/flow/review-panel.md
Risk: a reviewer skips hunks it would have read inline.
Guard: extends write-panel-diff

## Benefit
No failed first read; fewer tokens.

## Done when
- [ ] A reviewer prompt for a 400 KB diff is under 256 KB

## Trace
Bundle, failed tool calls, dispatches 38 and 39.
```

### 4. Record every finding in the flow store

One call per finding, the filed ones `suggested` (`-severity` and `-detail` required), the rest
`noted` with the grade the pass gave, if any, `minor` included:

```bash
flow self-review finding -change <name> -angle <label> -disposition suggested|noted [-severity critical|important|minor] -note '[theme: <tag>] <the finding, one line>' [-detail '<markdown>']
```

`-note` opens with `[theme: <tag>]`, a short kebab-case name of the finding's cause, reusing the tag
an earlier finding of the same cause took (`flow self-review similar` shows it); the dashboard's
recurrence counts read it.

Before each `suggested` one, `flow self-review similar '<the finding in a few words>'` lists earlier
findings; a close match declined on the dashboard makes it `noted`, its note naming it. When a
landed commit implements a `suggested` finding, `flow self-review finding-implement <id> -commit
<sha>` marks it. A row counts as recorded once `flow self-review findings -change <name>` lists it;
a store that still refuses is reported `BLOCKED` with its output.

### 5. Delete the scratch directory

Delete `<sr-dir>` once step 4's listing holds every row.

### 6. Report

One line per finding — its angle, what it was, `suggested` or `noted` — and each product defect met.
