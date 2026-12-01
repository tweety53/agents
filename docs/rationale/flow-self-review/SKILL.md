# flow-self-review — rationale

Reasoning behind `skills/flow-self-review/SKILL.md`: why its rules are shaped as they are.
Moved here verbatim from the run-loaded file; **no `/flow-self-review` run loads this file.** Each
heading names the source file and the section the passage came from.

## SKILL.md — read-only and filing-only

The pass fixes nothing: every finding becomes a filed issue, so a fix gets its own planned and reviewed change instead of riding the finished change's branch.

## SKILL.md — 2. Read the bundle and run the four angles

The harness refuses a subagent's Write of `findings.md` and `report-draft.md` ("Subagents should
return findings as text, not write report files"), while the pass's case files were written, so the pass returns the two files' text and this
session writes them.

### Angle 3 — prompt tuning

The angle borrows from `/claude-api prompt-audit` and its eval-hillclimb guide: describe the
behaviour, never paste the incident's content into the prompt; scale a change to how many cases
show the behaviour, never to one vivid failure. The replay/apply skill and its case files were removed: a finding is filed as one Jira task whose note opens with its trace — prompt
file, review slot and round, the change's fix sha — which is all a later prompt change needs to be
tied back to the review result that prompted it.
