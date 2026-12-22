# stats

The flow stats app: a PostgreSQL-backed Go service that keeps each
change's record, records per-stage telemetry, and serves both the
live pipeline state and aggregated statistics through a browser interface.

Design notes live in the source: each package's doc comment states the requirement it serves.


## Prerequisites

- Go 1.26.11 (`go version` to confirm).
- Docker, for the dedicated PostgreSQL stack in `docker-compose.yml`.

## The PostgreSQL stack

A dedicated `flow-postgres` container, independent of any other Postgres
stack already running on this machine (for example a `gymie-postgres`
container on port 5432). It listens on host port **5433** so the two never
collide — confirmed free on this machine before the port was chosen.

```bash
cd stats
docker compose up -d
```

This starts only `flow-postgres`; it does not stop or modify any other
running container.

For ad-hoc data repairs, connect with `psql postgres://flow:flow@localhost:5433/flow`.

### Migrations squash

The schema is one migration, `internal/store/migrations/0001_schema.sql`. A database built by the
earlier 0001..0147 migrations moves onto it once with `scripts/squash-cleanup.sql` (one
transaction: drops the retired tables, columns and functions, normalises legacy stage, role and
severity values, and resets `schema_migrations` to the one row; it aborts, changing nothing, on an
unmapped stage or role or a duplicate dispatch key). From the main checkout, in this order, each step only after the previous
succeeded: back up (stopping on an empty dump), build and install the new binaries, then run the
script and restart at once:

```bash
docker exec flow-postgres pg_dump -U flow -Fc flow > ~/flow-backup.dump && test -s ~/flow-backup.dump
./setup.sh global && make -C stats build
docker exec -i flow-postgres psql -U flow -d flow -v ON_ERROR_STOP=1 < stats/scripts/squash-cleanup.sql && make -C stats restart
```

The old flowd serves until that restart: during the script its writes wait on the script's locks,
after it a write naming a dropped column fails to its caller, so land with no `/flow` session
running. To go back, restore the dump and restart on the pre-squash checkout:
`docker exec -i flow-postgres pg_restore -U flow -d flow --clean --if-exists --single-transaction < ~/flow-backup.dump`.

## Dashboard

The views, in nav order: Live state board (the default, and where an unknown `#/` hash lands), Spend over time (`#/spend`), Spend by stage (`#/spend-stages`), Reviewers (with its Dynamics section), Flow guards, Self-review and Agent roles. A state-board row opens that change's run page (`#/run/<project>/<change>`), which ends in its time and cost breakdown.

Read endpoints the views share with other clients:

| Endpoint | Serves |
| --- | --- |
| `GET /api/v1/runs/{project}/{change}` | everything the run page shows, run timings included (there is no `/api/v1/stats/run/...` route) |
| `GET /api/v1/guards` | the guard groups, their notes and per-guard info |
| `GET /api/v1/slots` | the review panel's slots, current and retired, in name order |

## Running the tests

```bash
cd stats
make -s web-dist   # a fresh checkout has no built SPA to embed
go test ./...
```

Tests that need the compose stack's PostgreSQL skip themselves with a clear
message when the stack is not running, so `go test ./...` is always safe to
run without Docker.

## flow-guard

`flow-guard` is the `flow` binary invoked through a symlink (`cmd/flow/guard.go`); every guard runs as `flow-guard <name>`, resolving to `~/.local/bin/flow-guard`, which `setup.sh global` builds from the main checkout. Each dispatched guard is recorded in `guard_runs` (guard, exit class `clear`/`fired`/`cannot-answer`, runtime, `reasons`) through a JSON line in `guard-runs.jsonl` under `FLOW_STATE_DIR`; `FLOW_GUARD_TELEMETRY=off` disables it.

## Environment

| Variable | Meaning |
|----------|---------|
| `FLOWD_DSN` | PostgreSQL DSN (default `postgres://flow:flow@localhost:5433/flow?sslmode=disable`) |
| `FLOWD_PORT` | flowd port (default `4173`, loopback only) |
| `FLOW_ADDR`, `FLOW_RECORDS_ADDR` | store addresses the `flow` CLI calls |
| `FLOW_STATE_DIR` | state root (guard-run lines, caches) |
| `FLOWD_JIRA_SITE`, `FLOWD_JIRA_EMAIL`, `FLOWD_JIRA_TOKEN` | Jira filing of older defects (`POST /api/v1/jira/older`); set all three or none (`flowd` refuses a partial set). Under launchd, put them in the plist `EnvironmentVariables` |

## Pricing

`flowd` seeds Anthropic per-model rates (`internal/store/pricing_seed.go`) at startup and prices each harvested stage run and dispatch at its served model's rate. A missing rate or an unrecorded cache-creation split prices as unavailable, never a guess.

## Running the daemon at login

`stats/launchd/com.tweety53.flowd.plist` is a macOS user launchd agent
that starts `flowd` at login, restarts it if it exits non-zero (a clean
exit is never restarted, only a crash or failure is), and logs to
`~/Library/Logs/flowd.log`. It binds loopback only, the same guarantee
`flowd` itself enforces at startup regardless of how it is launched.

`make restart` also installs the `flow` CLI to `~/.local/bin/flow`, then starts `flowd` through this agent when it is loaded (`flow setup start-daemon`, `stats/cmd/flow/setup_daemon.go`), so the daemon keeps the agent's `EnvironmentVariables`, `FLOWD_JIRA_*` among them. With no agent loaded it starts `flowd` detached, appending its log to `/tmp/flow-live.log` (`LIVE_LOG`, `stats/Makefile`), without that environment. Postgres logs lock waits and statements slower than one second (`ALTER SYSTEM`, kan-1040), so a store stall leaves evidence in `docker logs flow-postgres`.

**Loading this agent is a manual operator step.** No skill or command in
this repository loads it — an agent left running unattended during this
change's development harvested 2,961 transcript offsets into the database
before anyone noticed, which is exactly the failure mode a
skill-triggered `launchctl load` would risk repeating. Install it
yourself:

```bash
# 1. Bring up the dedicated PostgreSQL stack (see above).
cd stats && docker compose up -d

# 2. Build the daemon binary the agent points at. The plist's
#    ProgramArguments is a fixed path, so build to that exact location —
#    the main checkout, not a worktree.
cd stats && make build

# 3. Install and load the agent.
cp stats/launchd/com.tweety53.flowd.plist ~/Library/LaunchAgents/
launchctl load ~/Library/LaunchAgents/com.tweety53.flowd.plist

# 4. Confirm it's up.
curl -s http://127.0.0.1:4173/api/v1/changes
```

To stop it:

```bash
launchctl unload ~/Library/LaunchAgents/com.tweety53.flowd.plist
```

Unloading stops the daemon without removing the binary or the Postgres
stack; every `flow` CLI call that needs the store exits 1 with one
`⛔ flow: flowd unreachable` line while it is down, recording nothing.

To update the binary after pulling new code, rebuild it with the same two
commands from step 2 above, then either `launchctl kickstart -k` the
agent or unload/reload it — `KeepAlive` does not pick up a replaced
binary on its own.