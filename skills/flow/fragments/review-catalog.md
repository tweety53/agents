<!-- The review catalog both deciders read: flow-guard plan-check appends this file after
skills/flow/plan-check-prompt.md, flow-guard review-decide after
skills/flow-interactive/review-decide-prompt.md. -->

## The review catalog

Each reviewer runs in its own dispatch; pick one only when its last column holds.

| id | Reviews | Has something to read when the change |
|----|---------|----------------------------------------|
| `primary` | plan alignment, correctness, failure handling, cost, security and engineering principles | always |
| `test-proof` | would the tests notice if the change broke: mutates the changed code, checks each added or changed test | adds logic a test should catch breaking, or adds or changes a test |
