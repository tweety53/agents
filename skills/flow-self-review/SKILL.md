---
name: flow-self-review
description: Run a change's self-review pass, a read-only one-shot dispatch — inside `/flow`'s integrate and `/flow-interactive`'s stop, or standalone from the context bundle flowd saved at cleanup; file at most three high-impact findings in the flow store, fixing and landing nothing. Standalone, not a pipeline stage.
user-invocable: false
allowed-tools: Bash(git:*), Bash(flow:*)
license: MIT
compatibility: Standalone, requires the change's default branch, or its `--base` branch, to be checked out and a context bundle saved in flowd.
---

The self-review pass over the bundle `/flow`'s run 1 (**Run the self-review pass**,
`skills/flow/land.md`) or **Explicit stop** (`skills/flow-interactive/SKILL.md`) assembles, or,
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
read-only subagent, key `self-review-<name>-pass`, on the pair
`flow-guard pair-judge self-review-pass <prompt>` picks, its prompt naming the bundle and `<sr-dir>` and carrying this step
and the baseline pointer. This session — never the subagent; the dispatch hook leaves
`self-review-…` keys to it — opens the row just before the dispatch and closes it on the hand-back:

```bash
flow record dispatch begin -change <name> -role reviewer -policy-role self-review-pass -model <model> -effort <effort> -key self-review-<name>-pass -session-token self-review-<name>
flow record dispatch end -change <name> -key self-review-<name>-pass -session-token self-review-<name> -outcome completed
```

The pass hands back `findings.md`'s content — each finding as `F<n>`, its angle, evidence, severity
(**Severity**, `skills/flow/reviewers.md`), scope, and its top three by impact — which this session
writes to `<sr-dir>/findings.md` byte for byte. Each of the top three also carries every field step 3
files: kind, title, quantified impact, root cause, proposal with its effort, and files; this session
files them as handed back and invents none. Every suspected defect is traced to a verdict first:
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
never filed. **It is never dropped:** inside a run the pass stops at the end of this step — no fix,
no filing, no store row, no report, nothing committed — and the `flow.self-review` mark closes
`-outcome stopped`, the change keeps its state and the run continues straight into the fix run that
defect names, in the same invocation, never a handoff; the next run meets no committed report and
runs the pass again. A UI-path commit that landed after the last HEAD `visual-verdict` passed is
such a defect, never a risk line or a `noted` finding. Met by a standalone pass over a saved bundle,
the closing report names it for the operator to start that fix run.

### 3. File at most three findings

Only a Critical or Important finding is filed, at most three, the pass's top ranked; zero is normal.
Nothing is asked and no Jira issue is created: the operator approves or declines each on the
Self-review dashboard from the filed row alone, so each is written for a reader who has not seen the
run — plain words before any pipeline term, every example what a person would have seen. A filed
finding carries:

- `-kind` — `fix` (a problem met, and the change that avoids it), `cut` (something that can go:
  it never fires, never loads, or costs more than it saves) or `simplify` (it can shrink without
  losing what it protects);
- `-title` — the finding in at most 80 characters;
- `-impact` — the pain this run showed, quantified (fix rounds, minutes, tokens, a missed defect);
- `-evidence` — anchors the operator can open: `path:line`, a guard or test exit, a dispatch, finding
  or round number;
- `-root-cause` — why it happened, one or two sentences;
- `-proposal` — what to change or delete, ending in its effort `S`, `M` or `L`;
- `-files` — the paths the proposal touches, comma-separated; the dashboard counts earlier findings
  naming one of them as the finding's recurrence.

Before filing, `flow self-review declined -change <name> -files <the same paths>` lists the
project's findings the operator declined that name one of those files. One that proposes the same
change is not suggested again: the finding is recorded `noted` instead (step 4), its note naming the
declined row as `<change>#<id>`.

A worked filed finding (`TestSelfReviewFindingExampleIsComplete`,
`stats/internal/repotest/worked_examples_test.go`):

```bash
flow self-review finding -change kan-1167-panel-diff -kind fix -severity important \
  -title 'Reviewer prompts over 256 KB fail their first read' \
  -impact 'every reviewer of the change re-read its prompt in pages; 2 dispatches, ~40k tokens' \
  -evidence 'dispatch 38: 421.9 KB diff read failed; dispatch 39: 269.9 KB prompt read failed' \
  -root-cause 'write-panel-diff inlines the whole diff into the prompt whatever its size.' \
  -proposal 'over 200 KB, the prompt names the diff file by path instead of inlining it. Effort: S' \
  -files stats/internal/guard/plans/writepaneldiff.go,skills/flow/review-panel.md
```

### 4. Record every finding in the flow store

One call per finding: each filed one as step 3 shows, the rest `noted` with the grade the pass gave,
if any, `minor` included:

```bash
flow self-review finding -change <name> -angle <label> -note '<the finding, one line>' [-severity critical|important|minor]
```

When a landed commit implements a filed finding, `flow self-review finding-implement <id> -commit
<sha>` marks it. A row counts as recorded once `flow self-review findings -change <name>` lists it;
a store that still refuses is reported `BLOCKED` with its output.

### 5. Delete the scratch directory

Delete `<sr-dir>` once step 4's listing holds every row.

### 6. Report

One line per finding — its angle, what it was, `suggested` or `noted` — and each product defect met.
