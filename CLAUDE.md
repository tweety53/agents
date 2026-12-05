# Agent Instructions (agents)

Lint and tests: `.flow/project.md`, `## lint` and `## test`.

## Repo Rules

- **No incident history in instruction files.** Rules, skills, and prompts state the rule and reason, never the incident behind it.
- **No scripts in bash.** New scripts and guard logic go in Go under `stats/internal/guard/`, registered in `guard.Registry`, tested beside it, and invoked as `flow-guard <name>`. Every non-zero guard exit calls `core.Reason(env, <kebab-id>)`. `setup.sh` is the only bash file.
- **Never stop the dev stats stack.** Do not stop or drop `flowd` (`127.0.0.1:4173`), `flow-postgres` (port `5433`), or the `flow` database — every project's `/flow` runs write through them.
- **Reinstall after landing.** After a change to this repo lands, run from the main checkout:

```bash
./setup.sh global
make -C stats restart
```
