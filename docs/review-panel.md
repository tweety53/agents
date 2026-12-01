# Review panel

After the code is written, the whole branch is reviewed by a panel of reviewers, each a separate
agent with one job, each running alone in its own fresh agent. The plan review picks the reviewers
the change gives something to read
([Planning](planning.md#the-decision-how-it-is-built-and-reviewed)), and each reviewer's model is
picked right before it starts ([Roles and models](roles-and-models.md)); `primary` is always in the
panel. A project configures nothing by hand.

## Review panel setup

| Reviewer | Looks for | Picked when the change |
|----------|-----------|------------------------|
| `primary` | Plan alignment and senior code review. | always |
| `principles` | The engineering principles: small functions, clear names, no hidden coupling. | adds or restructures code |
| `test-sanity` | Would each test the diff adds fail if its behaviour broke? | adds or changes a test |
| `performance` | Call and query cost: repeats, N+1, unbounded reads, over-fetch, indexes, transactions, writes, timeouts, caching, blocking, locks, memory, payload, frontend. | adds a call, query, write, migration, client, cache, startup or request-path work, collection processing or frontend render |
| `failure-modes` | Error returns, timeouts, partial writes, concurrent re-entry. | adds or changes I/O, persistence or concurrency |
| `security` | Injection, authorisation, secrets, trust boundary. | is security-related, by the decider's judgment; a file matching the project's `## security paths` adds it on its own |
| `mutation` | Breaks the code on purpose to prove the tests notice, in its own throwaway copy of the worktree. | adds logic a test should catch breaking |

A documentation-only change gets `primary` alone. After a fix round only the reviewers that raised
a finding run again.

## On `/flow-interactive`

Each code request is reviewed before it lands, by the same reviewers, prompts, recording and
fix rounds, with two differences: a separate decider call (`flow-guard review-decide`) picks
`primary` plus at most one other reviewer — `security` whenever a file matches `## security paths`
— and the model each first-pass reviewer runs on (fix-round re-runs take the pair judge's pick), and may skip the review of a request that gives a reviewer nothing to catch; `mutation` is not
run per request. Only that request waits for its review; the others keep running.

## What else holds

- **The panel runs as decided.** Nothing adds a reviewer because a diff is large or touches a
  certain area; beyond the decision, a reviewer joins only when you ask for it, for that run.
- **Reviewers only read.** Their findings go to a separate fix agent, and a defect several
  reviewers raise is fixed once.
- **One review sees everything.** A change spanning several repositories is reviewed as one
  combined diff, so a seam between two repositories is in one reviewer's view.
- **No round limit.** Fix rounds repeat until the panel closes clean.

Canonical: [`skills/flow/review-panel.md`](../skills/flow/review-panel.md) (dispatch),
[`skills/flow/review-panel-fix-round.md`](../skills/flow/review-panel-fix-round.md) (fix rounds),
[`skills/flow/fragments/review-catalog.md`](../skills/flow/fragments/review-catalog.md) (how reviewers are
picked), [`skills/flow-interactive/SKILL.md`](../skills/flow-interactive/SKILL.md) (the per-request review) and each reviewer's own `skills/flow/<reviewer>-reviewer-prompt.md` (`mutation`'s brief is in
the dispatch file).
