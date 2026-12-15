# Agent Instructions (agents)

Lint and tests: `.flow/project.md`, `## lint` and `## test`.

## Test rules (HARD)

Full rules and enforcement table: `docs/testing-rules.md`.

- Pure unit by default; Postgres, subprocess, real git and `httptest.NewServer` only in allow-listed `//go:build integration` files (the list grows only with operator approval).
- One test per behaviour or branch; no per-ticket or retired-migration test files; no copy, label, CSS or config-echo tests.
- No `time.Sleep`; a bug fix adds at most one regression test at the lowest layer.
- A new or changed store query adds a case to its family's test in `store_integration_test.go`.
- Fixtures at most 50 KB; a unit test runs in under 0.5 s.

## Repo Rules

- **No incident history in instruction files.** Rules, skills, and prompts state the rule and reason, never the incident behind it.
- **No scripts in bash.** New scripts and guard logic go in Go under `stats/internal/guard/`, registered in `guard.Registry`, tested beside it, and invoked as `flow-guard <name>`. Every non-zero guard exit calls `core.Reason(env, <kebab-id>)`. `setup.sh` is the only bash file.
- **Never stop the dev stats stack.** Do not stop or drop `flowd` (`127.0.0.1:4173`), `flow-postgres` (port `5433`), or the `flow` database — every project's `/flow` runs write through them.
- **Reinstall after landing.** After a change to this repo lands, run from the main checkout:

```bash
./setup.sh global
make -C stats restart
```
