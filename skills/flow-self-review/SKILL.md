---
name: flow-self-review
description: Run a change's self-review pass, a read-only one-shot dispatch — inside `/flow`'s integrate and `/flow-interactive`'s stop, or standalone from the context bundle flowd saved at cleanup; file at most three high-impact findings in the flow store, fixing and landing nothing. Standalone, not a pipeline stage.
user-invocable: false
allowed-tools: Bash(git:*), Bash(flow:*)
license: MIT
compatibility: Standalone, requires the change's default branch, or its `--base` branch, to be checked out and a context bundle saved in flowd.
---

Read-only, filing-only self-review pass over the context bundle (`skills/flow/land.md`,
`skills/flow-interactive/SKILL.md`, or standalone from flowd). Writes no change record, marks no
`flow stage`, fixes and lands nothing; files at most 3 high-impact findings `suggested`, records
others `noted`.

## Workflow

### 1. Resolve and refuse (standalone only)

From the main checkout (must be on the change's landing branch), write
`flow self-review bundle -change <name>` to `<sr-dir>/bundle.md`
(`<sr-dir>` = `<flow state dir>/self-review/<name>/`); exit 1 stops. Inside a run, start at step 2.

### 2. Read the bundle and run the seven angles

If `flow record dispatches -change <name>` already has a completed `self-review-<name>-pass`, resume
at step 3 from `<sr-dir>/findings.md`. Otherwise clean `<sr-dir>` except `bundle.md` and dispatch
one fresh read-only subagent (`Role: self-review-pass`, key `self-review-<name>-pass`, pair from
`flow-guard pair-judge self-review-pass <prompt>`, baseline pointer, bundle path, `<sr-dir>`, and
this step). Open and close the dispatch row from this session:

```bash
flow record dispatch begin -change <name> -role reviewer -policy-role self-review-pass -model <model> -effort <effort> -key self-review-<name>-pass -session-token self-review-<name>
flow record dispatch end -change <name> -key self-review-<name>-pass -session-token self-review-<name> -outcome completed
```

Write the pass's `findings.md` byte-for-byte to `<sr-dir>/findings.md` (each finding: `F<n>`, angle,
evidence, severity per `skills/flow/reviewers.md`, scope; top 3 carrying step-3 fields). Trace
suspected defects to a verdict; disproved → `noted` with evidence. Report every angle:

| Angle | Label |
|-------|-------|
| Problem met, and pipeline change that avoids it | `flow-fix` |
| What went well, and how to repeat it | `flow-improvement` |
| Prompt gap that cost a review/visual fix round | `flow-prompt-tuning` |
| Tokens or wall-clock cut without quality loss | `flow-cost` |
| Automation avoiding a problem or manual step | `flow-automation` |
| Instruction, guard or section that can shrink | `flow-simplify` |
| Something that can go: unused or costs more than it saves | `flow-cut` |

Covers pipeline and dev tooling only. A product-code defect (including a UI-path commit landed after
the last HEAD `visual-verdict` pass) is never filed or dropped: inside a run, stop at step 2 with
nothing filed, close `flow.self-review -outcome stopped`, and enter a fix run for that defect;
standalone, report it to the operator.

### 3. File at most three findings

File at most 3 Critical/Important findings (zero is normal); no Jira issues, no prompts. Write each
for a reader who has not seen the run (plain words before pipeline terms). Before filing, check
`flow self-review declined -change <name> -files <paths>`; if the same change was declined, record
`noted` referencing `<change>#<id>`.

```bash
flow self-review finding -change kan-1167-panel-diff -kind fix -severity important \
  -title 'Reviewer prompts over 256 KB fail their first read' \
  -impact 'every reviewer of the change re-read its prompt in pages; 2 dispatches, ~40k tokens' \
  -evidence 'dispatch 38: 421.9 KB diff read failed; dispatch 39: 269.9 KB prompt read failed' \
  -root-cause 'the reviewer prompt inlines the whole panel diff whatever its size.' \
  -proposal 'over 200 KB, the prompt names the diff file by path instead of inlining it. Effort: S' \
  -files skills/flow/review-panel.md
```

`-kind` is `fix`, `cut`, or `simplify`; `-title` ≤80 chars; `-proposal` ends in `Effort: S|M|L`.

### 4. Record remaining findings

```bash
flow self-review finding -change <name> -angle <label> -note '<finding, one line>' [-severity critical|important|minor]
```

Mark a landed fix commit with `flow self-review finding-implement <id> -commit <sha>`. Confirm every
row appears in `flow self-review findings -change <name>`.

### 5. Delete and report

Delete `<sr-dir>` once step 4's listing holds every row. Report one line per finding (angle, summary,
`suggested` or `noted`) plus any product defect met.
