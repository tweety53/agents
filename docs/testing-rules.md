# Testing rules (HARD)

Go and Vitest tests in this repo follow these rules. A change that needs to break one asks the operator first.

## Rules

1. **Pure unit by default.** A test touches no Postgres, subprocess, real git or network. Commands run through `core.Env.Exec` (`guardtest.FakeExec` in tests).
2. **Integration only in allow-listed files.** Postgres, subprocess, real git and `httptest.NewServer` live only in `//go:build integration` files. The allow-list grows only with operator approval.
3. **One test per behaviour.** Table-drive variants of one behaviour; do not split a family into many top-level tests.
4. **No per-ticket or retired-migration test files.** No `kan-*` or `V<nn>*` names; no `*_migration_test.go`, `legacy*` or `drop_*` files.
5. **No copy, label, CSS or config-echo tests.** Do not assert strings, styles or config values that the code merely repeats.
6. **No fixed sleeps.** No `time.Sleep`. Use `testing/synctest`, channel handshakes or explicit timestamps. Integration files may poll with a ticker and a deadline. `time.After` is allowed only as a deadline in a `select` that also waits on an event.
7. **A bug fix adds at most one regression case**, in the test of the behaviour it broke; a new test only when that behaviour has none.
8. **Store queries extend their family.** A new or changed store query adds a case to its family's test in `stats/internal/store/store_integration_test.go`, never a new test.
9. **Fixtures are at most 50 KB.**
10. **A unit test runs in under 0.5 s.**
11. **No numbered references in Go comments.** A comment under `stats/`, tests included, holds no `KAN-<number>` (any case), no `F<number>` (upper case) and no `task`, `pass` or `round` (singular or plural, any case) followed by a space or hyphen and a number. Write a format with placeholders (`F<n>`, `task-<id>`): a number points at a past change the reader cannot see.

## Enforcement

| Rule | Enforced by |
| --- | --- |
| 2, 4, 6, 9 | `TestHygienePolicy` rows |
| 11 | `TestNoNumberedReferencesInComments` |
| Git-config pins | review only |
| Guard registry key set | review only |
| `cmd/flow` builds without make | review only |
| 1, 3, 5, 7, 8, 10 | review only |
