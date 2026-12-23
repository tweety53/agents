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
git diff --quiet "$(git merge-base HEAD origin/HEAD)" -- stats/web stats/internal/api || { make -s -C stats web-dist && npm --prefix stats/web test; }
```

Untagged tests are fast and hermetic; integration-tagged tests (real Postgres, git, exec) live only in allow-listed files (`stats/internal/repotest/hygiene_test.go`). rts gets the tag through `GOFLAGS` so an edit to an integration test reselects it. The SPA suite runs when the branch diff against the merge-base with `origin/HEAD` touches `stats/web` or `stats/internal/api`, after `make web-dist`, whose lock makes it wait for the one `npm ci` the other rows share. Full runs use `-tags integration -race`. Rules: `docs/testing-rules.md`.

`rts` (https://github.com/tweety53/rts, `cargo install --git` that URL) runs only packages whose inputs changed since they last passed, remembered in `~/.cache/rts/agents.json` (shared by every worktree; delete it to run every package). The full run calls `go test` itself and remembers nothing.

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

The app under test is the live dev stack at `http://127.0.0.1:4173`, never stopped or restarted by a capture; it serves the main checkout's build, so a change shows once landed and `make -C stats restart` has run. `capture` (`stats/web/scripts/capture.mjs`) screenshots the dashboard home, the first change's run page, Spend over time (day, week, and week split by model·effort and per change), Spend by stage, Reviewers and Flow guards (light theme, 1440x900, full page) into `stats/web/.captures/` (git-ignored) and exits non-zero when the app is down or a page errors. There are no mockups or baselines; `<specs>` is ignored.

| Setting | Value |
|---------|-------|
| `ui paths` | `stats/web/**`, `stats/internal/web/**` |
| `screenshots` | `stats/web/.captures` |

| Command | Runs |
|---------|------|
| `setup` | `cd stats/web && npm ci && npx playwright install chromium` |
| `verify` | `cd stats/web && node scripts/capture.mjs <specs>` |
| `capture` | `cd stats/web && node scripts/capture.mjs` |

## post-land

Restarts `flowd` and reinstalls the CLI when the landed commits touch `stats/`.

```bash
git diff --quiet "$FLOW_POST_LAND_FROM" "$FLOW_POST_LAND_TO" -- stats || make -C stats restart
```

## stop

No command. Never stop or drop `flowd` (`127.0.0.1:4173`), `flow-postgres` (port `5433`), or the `flow` database. The only sanctioned restart is `make -C <main>/stats restart` after landing a `stats/` change.

A workspace's own derived `flow_<id_underscored>` database is a per-change artifact;
`make -C stats workspace-remove ID=<id>` drops it during cleanup. Nothing worktree-local needs stopping.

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
| `create` | `make -C stats workspace-create ID=<id>` |
| `remove` | `make -C stats workspace-remove ID=<id>` |

`FLOW_STATE_DIR` and `FLOW_TRANSCRIPTS_DIR` are not isolated (the `Resource` column is closed to `database`, `bucket`, `cache index`, `port`, `url`).
