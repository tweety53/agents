# Lasting tests

Applies to every project and every test a change adds or edits.

Core behaviour decides whether a test lasts; its package and level do not. A **lasting test** checks a core behaviour the change delivers: one decided in the plan or request, a refusal with consequences (access, validation, idempotency, data loss), or a defect a user can reach. It may sit in any package and at any level (unit, mocked or not, integration, API, e2e), within the project's own test rules. A test that checks no core behaviour does not last, wherever it sits.

Two kinds of test are removed wherever they sit, and never committed:

- **Intermediate:** a test of an intermediate step, written while building. Delete it before the commit.
- **Patch:** a side test bolted on to close a review finding, an uncaught mutant or a fix's changed lines, instead of checking a behaviour.

Rules:

- **Red first,** proved on the lasting test: `Red: <test> — <failure>`, where the failure is the missing behaviour, not a stack that is down or stale.
- **A test gap** is a core behaviour with no lasting test, nothing else.
- **A gap or a regression** is closed by a case in that behaviour's test; a new test only when the behaviour has none. That case is the regression test other files ask for.
- **An uncaught mutant** is closed by a case in the test of the behaviour it breaks, by deleting code whose effect nobody can observe, or by accepting it with a reason.
- **Moving a test** to another level or package is allowed when needed, as long as the behaviour it checks stays covered.
- **Existing tests** are not swept by a change that does not touch them.

## Running a stack

When a lasting test needs the app running and the project declares both `## workspace isolation` and `## stop`, an implementer or fixer may start an isolated stack from its own worktree:

1. `flow-guard prepare-workspace --create <own worktree>` and export every line it prints; never start a stack on the project's default ports or data.
2. Start it with `## visual verification`'s `start`, else `## run`; restart it after an edit it does not reload.
3. Stop it with `## stop` before reporting; never stop a stack you did not start.

Without both sections, start no stack: prove red with a test that runs without the app, else report `Red: none — <why>`. The test-proof reviewer never starts one: a mutant only a stack test covers is listed in its report as `not run`, not as a finding.
