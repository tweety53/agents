# flow project configuration — agents

Read by globally installed flow skills.

## apps

This repository is mostly the source of the flow skills, commands, and rules, installed
elsewhere by `setup.sh` — that half has no port and no URL. It also holds `stats/`, a
PostgreSQL-backed Go service (`flowd`) with an embedded React SPA, plus a thin `flow` CLI. Both
halves live in the one repo and are covered below.

| App | Repo root | Kind | URL | Notes |
|-----|-----------|------|-----|-------|
| flow sources | `/Users/tweety53/Projects/agents` | Bash + Python + Go + Markdown | — | The skills/commands/rules half. Verification is the guard scripts below plus a sandboxed `setup.sh` run. |
| flow stats daemon | `/Users/tweety53/Projects/agents/stats` | Go + React/Vite | `http://127.0.0.1:4173` | `flowd`, loopback-only. Backed by a dedicated `flow-postgres` container on host port 5433, independent of any other Postgres stack on this machine. Also the one application `## apps` names that a fix run's reload rule (`skills/flow/verify.md`) never reloads — the same protection, not a separate one. |

**This repository is Go, with two bash files.** The Claude Code hooks are Go too, `flow-guard hook <name>`. The guards ported into `flow-guard` — among them `resolve-base-branch`, `check-visual-trigger`, `visual-verdict`, `check-foreign-staged`, and `prepare-workspace` — are Go (`stats/internal/guard/`), every one called as `flow-guard <name>` through `scripts/flow-guard`, the one bash bootstrap, which runs the binary built from this checkout; `setup.sh` is the only other bash file and stays bash.

**Every new guard, and any new logic added to an existing guard, is written in Go in `flow-guard`** — `stats/internal/guard/[<package>/]<name>.go`, in the subpackage of its family (`hook`, `gitops`, `plans`, `visual`, `integrate`) or in `guard` itself, registered in `core.Registry` (read as `guard.Registry`), tested beside it, called as `flow-guard <name>`; there is no per-guard script. A new `check-*` guard lands with its Go test, `<name, - replaced by _>_test.go` beside it, in the same change.

### artifact tree

The pipeline's artifact tree is `spectre/`.

## run

To exercise the installer without touching the real home directory:

```bash
SANDBOX="$(mktemp -d)"
HOME="$SANDBOX" ./setup.sh global
```

**The stats daemon.** Bring up the dedicated Postgres stack, then build and run `flowd`:

```bash
cd stats && docker compose up -d          # flow-postgres on host port 5433
cd stats && make build                    # builds the SPA, then both binaries into bin/
cd stats && ./bin/flowd
```

`flowd` binds `127.0.0.1:4173` (override with `FLOWD_PORT`) and refuses to start on any other
interface or on an unparsable `FLOWD_PORT` rather than defaulting silently. Running it this way is
for manual, foreground verification only — for a daemon that survives logout and restarts on
failure, see `stats/README.md`'s "Running the daemon at login" section and its launchd agent.
**No skill loads that agent**; loading it is an operator step, deliberately. **No automated stage runs these three commands either.**

## test

```bash
cd stats && GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 ./internal/guard/...
cd stats && make -s web-dist && GOMAXPROCS=$(( ($(getconf _NPROCESSORS_ONLN) + 2) / 3 )) go test ${FLOW_VERIFY_FULL:+-race} -short -count=1 $(go list ./... | grep -v -e '/internal/guard$' -e '/internal/guard/')
cd stats && make -s web-dist && cd web && npm test
claude plugin test mods/flow-task-list
```

The four suites run at once, so each Go suite runs on a third of the cores, rounded up —
`GOMAXPROCS` bounds the go command's build parallelism, its default `-p`, and each test binary's
threads and `-parallel` — beside the SPA's two worker threads (`stats/web/vite.config.ts`), so no
suite starves another.

**This list is the smoke set — the default run.** Both Go lines run under `-short`, and two kinds
of test run in it:

- **every light test.** A test is heavy when its cost is 1 s or more — its own `Elapsed` plus that
  of every descendant that paused for `t.Parallel()`, under the line's own flags less `-short` on an
  idle machine. A heavy test opens with `smoke.Heavy(t)` (`stats/internal/smoke`), which skips it
  in a `-short` run; a new test carries no mark and runs.
- **the core set.** A core test carries `// smoke: core — <the capability it proves>` as the last
  line of the comment directly above its `func` and never calls `smoke.Heavy`;
  `git grep -n '^// smoke: core' -- stats ':!stats/internal/smoke'` lists the set with its reasons,
  and the static test of `stats/internal/smoke` fails a test carrying both the tag and the call.

**A core test is gathered by one rubric.** Keep a heavy test only when it is the cheapest
success-path proof — through the registered command, the CLI's `run` or a real script — of
something every run executes, of a gate whose failure is silent, or of an operation that rewrites
or destroys; when no lighter test covers that path and `## lint` does not already run that guard
over the real tree; and when no other core test already runs it for real.

**The full suite is `scripts/flow-guard run-verify-list -full <worktree> test`**, the same list
with `FLOW_VERIFY_FULL=1` exported, under which `smoke.Heavy` skips nothing and both Go lines also
run `-race`. It runs only when the operator asks for it,
never unasked as part of a `/flow` run.

**`/flow-interactive` scopes these commands by hand**, and `smoke.Heavy` follows
the scope: a command naming tests with `-run` runs every test it names whatever else it carries,
and one scoped to a whole package drops `-short`.

`stats/internal/web/dist/` is gitignored and `stats/internal/web/embed.go`'s `//go:embed all:dist`
refuses to compile without it, so `make -s web-dist` (`stats/Makefile`) opens every line here and in
`## lint` that compiles `internal/web` or needs `stats/web/node_modules`: it runs `make web-build`,
`npm ci && npm run build` in `stats/web`, only when the build is absent.

The `flow-task-list` line runs the mod's tests on the harness's own runner: `claude plugin test <dir>` runs every `*.test.ts` and `*.test.tsx` under `<dir>` in an environment like the one the mod's hooks run in and supplies the `claude-code/testing` module they import, which nothing else in this repository resolves.

The first Go line is `go test` over `stats/internal/guard/` and its subpackages — every guard's tests, a new one
picked up with no edit here; the tests that exec a guard build `flow-guard` once per package run
into a temp `FLOW_GUARD_CACHE_DIR`, never the operator's cache. Each package's `TestMain` (`guardtest.Main`) fails the run when it leaves the
repository's `git status` changed — a test or reproducer writing into the checkout. The second Go line excludes
`internal/guard` and its subpackages, which the first runs, so each package runs once per verify. A new `check-*` guard lands with its Go test in the same change — plans declare it and
review panels look for it.

## lint

```bash
# concurrent
cd stats && gofmt -l .
# concurrent
cd stats && make -s web-dist && go vet ./...
# concurrent
cd stats && make -s web-dist && cd web && npx tsc -b
```

**`stats/` has an auto-fix command**: `cd stats && gofmt
-w .` reformats Go source before the `gofmt -l .` check above is run, per the Lint Fix Priority
rule's "run the auto-fix command first" step. There is no equivalent for the SPA — `web/package.json`
carries no lint or format script, only `tsc -b`'s type check, so a TypeScript violation is fixed by
hand.

**Every command in the list is currently expected to exit 0.**

**Every line is `# concurrent`:** `gofmt -l` only reads, `scripts/flow-guard` installs
its build by a rename, and `make -s web-dist` builds under a lock in the git dir — so the three run at
once. `cd stats && gofmt -w .` is never added here as a `# concurrent` line.

## stop

**This key declares no command, and that is the answer rather than an omission.** `/flow`'s
no `/flow` step runs this key before removing a worktree; there is
nothing here for a stack start or restart to run.

**What is protected is the dev workspace's service and its storage, and only those** — the empty-id
case of `## workspace isolation` below, which is what the main checkout resolves:

| Protected — never stopped, dropped or removed by any agent action | Why |
|---|---|
| `flowd` on `127.0.0.1:4173` | the store every `flow` call in every project writes through |
| the `flow-postgres` container on host port 5433 | the **service**, shared by every workspace |
| the default `flow` database inside it | the dev workspace's own storage |

Not `docker compose down`, not `launchctl unload`, not a `kill` on the daemon's pid, and not to make
a later step succeed. Stopping any of them mid-run fails every later `flow` write of that run with
exit 1 and takes the store away from every other session on this machine.

**The one sanctioned restart is the one a landing runs.** After a landing that moved `stats/`,
run 2's main-checkout refresh (`flow-guard integrate-change cleanup`) runs `make -C <main>/stats
restart` — after the push, from the landed code, at the end of the run that landed it — so the live
flowd and the installed `flow` CLI never keep the build the landing replaced.

**A workspace's own derived resources are not protected, and removing them is correct.** The
`flow_<id_underscored>` database and the bucket an apply worktree derives are per-change artifacts:
`scripts/flow-guard workspace remove <id>` drops them during the cleanup run exactly as the registry
requires, and that must keep working. The line is the one **Workspace isolation**
(`skills/flow-contracts/workspace.md`) already draws — what is isolated is the logical
resource, never the service that holds it. This section protects the service and the dev workspace's
own logical resources; it says nothing about anyone else's.

**Nothing worktree-local exists to stop.** A worktree gets its own database and port, and
no `/flow` step starts a daemon against them.

Stopping the dev stack is an **operator** action, deliberately. The commands live where the operator
starts it: `## run` above, and `stats/README.md`'s "Running the daemon at login" section for the
launchd agent.

## review panel citation check

```bash
```

## scripts

Every new script in this repository is written in Go: its logic goes in the `flow-guard` binary
(`stats/internal/guard/[<package>/]<name>.go`, registered in `guard.Registry`, with its cases in a Go test
beside it), called as `flow-guard <name>`. `scripts/flow-guard` is the one bash bootstrap that
builds and runs that binary; it and `setup.sh` stay bash, and the patches landed changes carried
are readable only in history.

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
after `scripts/flow-guard workspace remove` has dropped the `database` row's resource; stage marks, state
rows and settings must outlive the worktree's daemon as the records do. The cell could not use the `database` word: that row is
taken, and cleanup removes what it names — the persistent store must never be a removal target.

| Command | Runs |
|---------|------|
| `create` | `scripts/flow-guard workspace create <id>` |
| `remove` | `scripts/flow-guard workspace remove <id>` |

**`FLOW_STATE_DIR` and `FLOW_TRANSCRIPTS_DIR` are deliberately not isolated.** The `Resource`
column above is a closed vocabulary — `database`, `bucket`, `cache index`, `port`, `url`, and no
other word — and a directory path is none of those five, so neither variable gets a row; this is a
decision, not an oversight. The consequence is bounded: every worktree's `flowd` still harvests
from the one real transcripts root, but each writes the result into its *own* isolated database from
the table above, so the harvested data ends up duplicated across worktrees rather than shared through
one database. Neither variable crosses the boundary this section exists to protect.
