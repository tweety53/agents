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
if [ -n "${FLOW_VERIFY_FULL:-}" ]; then cd stats && make -s web-dist && GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test -p 1 -tags integration -race -count=1 ./...; else GOFLAGS=-tags=integration rts go run --root . --module stats --prepare "make -s web-dist" --state "$HOME/.cache/rts/agents.json"; fi
flow-guard changed-paths . 'stats/web/**' 'stats/internal/api/**' -- npm --prefix stats/web test
```

There is no smoke set: untagged tests are all fast and hermetic. Integration-tagged tests (real Postgres, git, exec) live only in the allow-listed files (`TestHygienePolicy`, `stats/internal/repotest/hygiene_test.go`) and run through `-tags integration`. rts gets the tag through `GOFLAGS`, not `--go-arg`, so its own `go list` sees the tagged files too and an edit to an integration test or a package only they import reselects it. The web gate is the guard itself: `changed-paths … -- <cmd>` runs the SPA suite and exits with its code on every outcome but a clean no-match of `stats/web/**` and `stats/internal/api/**` (a usage error, a git error or a panic runs it; a missing `flow-guard` fails the line with 127); it runs under `FLOW_VERIFY_FULL` too, so the full run needs no separate web line. Full runs use `-tags integration -race`, no `-short`. Rules: `docs/testing-rules.md`.

The default run's Go packages go through `rts` (regression test selection, https://github.com/tweety53/rts, `cargo install --git` that URL): it runs only the packages whose inputs changed since they last passed — their code, and the files, environment and programs their tests were seen to use — and remembers the green ones in `~/.cache/rts/agents.json`, which every worktree shares. Its `rts: {…}` lines carry the counts; deleting the state file makes the next run every package. rts learns a package's inputs from the files read while its tests run, so the default run does nothing beside it: the SPA suite is its own gated line. The full run calls `go test` itself, the three suites at once, and remembers nothing.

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

## visual verification

`ui paths` names the SPA source (`stats/web/**`) and the package that embeds and serves its build
(`stats/internal/web/**`); Go API code draws no frame. The app under test is the live dev stack at
`http://127.0.0.1:4173`, which a capture never stops or restarts; it serves the main checkout's
build, so a change's own look shows once it has landed and `make -C stats restart` has run (step 7
of `/flow-interactive`). `capture` (`stats/web/scripts/capture.mjs`) opens the dashboard home, the
run page of the first listed change and Daily costs headless, light theme, 1440x900, full page,
waits for network idle and for every "Loading…" to clear, and writes `stats/web/.captures/*.png` (git-ignored). It exits non-zero when
the app is down, a request fails or a page errors, or a PNG is missing. There are no mockups or
baselines: the screenshots go to the verifier, who checks them against the operator's ask.
`<specs>` is accepted and ignored; the route list is fixed.

| Setting | Value |
|---------|-------|
| `ui paths` | `stats/web/**`, `stats/internal/web/**` |
| `screenshots` | `stats/web/.captures` |

| Command | Runs |
|---------|------|
| `setup` | `cd stats/web && npm ci && npx playwright install chromium` |
| `verify` | `cd stats/web && node scripts/capture.mjs <specs>` |
| `capture` | `cd stats/web && node scripts/capture.mjs` |

## stop

No command. Never stop or drop `flowd` (`127.0.0.1:4173`), `flow-postgres` (port `5433`), or the `flow` database. The only sanctioned restart is `make -C <main>/stats restart` after landing a `stats/` change.

A workspace's own derived `flow_<id_underscored>` database is a per-change artifact;
`flow-guard workspace remove <id>` drops it during cleanup. Nothing worktree-local needs stopping.

## jira

KAN

## default landing route

merge and push

## handoff

none

## workspace isolation

| Resource | Variable | Default | In a workspace |
|----------|----------|---------|----------------|
| `database` | `FLOWD_DSN` | `postgres://flow:flow@localhost:5433/flow?sslmode=disable` | `postgres://flow:flow@localhost:5433/flow_<id_underscored>?sslmode=disable` |
| `port` | `FLOWD_PORT` | `4173` | `+<offset>` |
| `url` | `FLOW_ADDR` | `http://127.0.0.1:4173` | `http://127.0.0.1:<value:FLOWD_PORT>` |
| `url` | `FLOW_RECORDS_ADDR` | `http://127.0.0.1:4173` | `http://127.0.0.1:4173` |

`FLOW_RECORDS_ADDR` is not isolated on purpose: the record family (`flow record`, `flow stage`,
`flow state`, `flow policy`, `flow self-review ...`, `flow change ...`, `flow interactive land`)
resolves its store address from it, and that persistent store must outlive the worktree and never be
a removal target.

| Command | Runs |
|---------|------|
| `create` | `flow-guard workspace create <id>` |
| `remove` | `flow-guard workspace remove <id>` |

`FLOW_STATE_DIR` and `FLOW_TRANSCRIPTS_DIR` are not isolated (the `Resource` column is closed to `database`, `bucket`, `cache index`, `port`, `url`).
