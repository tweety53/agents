<!-- The review catalog both deciders read: flow-guard plan-check appends this file after
skills/flow/plan-check-prompt.md, flow-guard review-decide after
skills/flow-interactive/review-decide-prompt.md. -->

## The review catalog

Each reviewer runs in its own dispatch; pick one only when its last column holds.

| id | Reviews | Has something to read when the change |
|----|---------|----------------------------------------|
| `primary` | plan alignment and senior code review | always |
| `principles` | the engineering principles — small functions, clear names, no hidden coupling | adds or restructures code |
| `test-sanity` | would each test the diff adds or changes fail if its behaviour broke | adds or changes a test |
| `performance` | call and query cost | adds a call, query, write, migration, client, cache, startup or request-path work, collection processing or frontend render |
| `failure-modes` | error returns, timeouts, partial writes, concurrent re-entry | adds or changes I/O, persistence or concurrency |
| `security` | injection, authorisation, secrets, trust boundary | is security-related; a file matching `## security paths` is evidence, and the guard adds `security` itself on such a match |
| `mutation` | sabotage-proofing: breaks the code on purpose to prove the tests notice | adds logic a test should catch breaking |
