# flow project configuration — agents

## apps

| App | Repo root | Kind | URL | Notes |
|-----|-----------|------|-----|-------|
| flow sources | `/Users/tweety53/Projects/agents` | Go + Markdown | — | Skills, rules, agents, `setup.sh`. |
| flow stats daemon | `/Users/tweety53/Projects/agents/stats` | Go + React/Vite | `http://127.0.0.1:4173` | `flowd` (loopback-only) + `flow-postgres` on port 5433. Never stopped or reloaded by agents. |

### artifact tree

`.flow/`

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

**A workspace's own derived resources are not protected, and removing them is correct.** The
`flow_<id_underscored>` database and the bucket an apply worktree derives are per-change artifacts:
`flow-guard workspace remove <id>` drops them during cleanup exactly as declared below, and that must keep working. The line is the one **Workspace isolation**
(`skills/flow-contracts/core.md`) draws on: what is isolated is the logical
resource, never the service that holds it. This section protects the service and the dev workspace's
own logical resources; it says nothing about anyone else's.

**Nothing worktree-local exists to stop.** A worktree gets its own database and port, and
no `/flow` step starts a daemon against them.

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

## workspace isolation

| Resource | Variable | Default | In a workspace |
|----------|----------|---------|----------------|
| `database` | `FLOWD_DSN` | `postgres://flow:flow@localhost:5433/flow?sslmode=disable` | `postgres://flow:flow@localhost:5433/flow_<id_underscored>?sslmode=disable` |
| `port` | `FLOWD_PORT` | `4173` | `+<offset>` |
| `url` | `FLOW_ADDR` | `http://127.0.0.1:4173` | `http://127.0.0.1:<value:FLOWD_PORT>` |
| `url` | `FLOW_RECORDS_ADDR` | `http://127.0.0.1:4173` | `http://127.0.0.1:4173` |

**The `FLOW_RECORDS_ADDR` row is deliberately not isolated, and its token-free workspace cell is
the statement of that.** The record family (`flow record`, `flow stage`, `flow state`, `flow policy`, `flow self-review finding`, `flow self-review findings`, `flow self-review bundle`, `flow change save`, `flow change file`, `flow interactive land`) resolves
its store address from it, so an apply worktree's dispatch and finding rows land in the
persistent store the main checkout serves, and a deferred self-review bundle still finds them
after `flow-guard workspace remove` has dropped the `database` row's resource; stage marks, state
rows and settings must outlive the worktree's daemon as the records do. The cell could not use the `database` word: that row is
taken, and cleanup removes what it names — the persistent store must never be a removal target.

| Command | Runs |
|---------|------|
| `create` | `flow-guard workspace create <id>` |
| `remove` | `flow-guard workspace remove <id>` |

**`FLOW_STATE_DIR` and `FLOW_TRANSCRIPTS_DIR` are deliberately not isolated.** The `Resource`
column above is a closed vocabulary — `database`, `bucket`, `cache index`, `port`, `url`, and no
other word — and a directory path is none of those five, so neither variable gets a row; this is a
decision, not an oversight. The consequence is bounded: every worktree's `flowd` still harvests
from the one real transcripts root, but each writes the result into its *own* isolated database from
the table above, so the harvested data ends up duplicated across worktrees rather than shared through
one database. Neither variable crosses the boundary this section exists to protect.
