# flow project configuration — agents

## apps

| App | Repo root | Kind | URL | Notes |
|-----|-----------|------|-----|-------|
| flow sources | `/Users/tweety53/Projects/agents` | Go + Markdown | — | Skills, rules, agents, `setup.sh`. |
| flow stats daemon | `/Users/tweety53/Projects/agents/stats` | Go + React/Vite | `http://127.0.0.1:4173` | `flowd` (loopback-only) + `flow-postgres` on port 5433. Never stopped or reloaded by agents. |

### artifact tree

`spectre/`

## run

Installer dry-run:

```bash
SANDBOX="$(mktemp -d)"
HOME="$SANDBOX" ./setup.sh global
```

Stats daemon (manual foreground only — no automated stage runs these):

```bash
cd stats && docker compose up -d
cd stats && make build
cd stats && ./bin/flowd
```

## test

```bash
cd stats && GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 ./internal/guard/...
cd stats && make -s web-dist && GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 $(go list ./... | grep -v -e '/internal/guard$' -e '/internal/guard/')
cd stats && make -s web-dist && cd web && npm test
claude plugin test mods/flow-task-list
```

Default run is the smoke set (`-short`): every light test (<1 s) plus `// smoke: core` tests; heavy tests call `smoke.Heavy(t)` (`stats/internal/smoke`). Full suite runs under `FLOW_VERIFY_FULL=1` (`-race`, no skips) only when asked.

## lint

```bash
# concurrent
cd stats && gofmt -l .
# concurrent
cd stats && make -s web-dist && go vet ./...
# concurrent
cd stats && make -s web-dist && cd web && npx tsc -b
```

Auto-fix (Go only): `cd stats && gofmt -w .`.

## stop

No command. Never stop or drop `flowd` (`127.0.0.1:4173`), `flow-postgres` (port `5433`), or the `flow` database. The only sanctioned restart is `make -C <main>/stats restart` after landing a `stats/` change.

## standards

- `CLAUDE.md`

## jira

KAN

## default landing route

merge and push

## handoff

none

## decisions

recommended
