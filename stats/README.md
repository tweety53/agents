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

`flow-guard` (`cmd/flow-guard`) runs the Go ports of the repository's guard
scripts. Every guard is called as `flow-guard <name>`, which resolves on `PATH` to
`~/.local/bin/flow-guard`, the binary `setup.sh global` builds from the main
checkout, that checkout baked in as `FLOW_GUARD_REPO_ROOT`. A guard edit is in
force once it lands and the reinstall runs; a worktree's tests build their own.

Every guard `flow-guard` dispatches is also recorded in flowd's `guard_runs`
table: the guard, its exit code
classified as `clear`, `fired` or `cannot-answer`, and its runtime, and — on a run that fired or could not answer — the distinct reason ids the guard recorded, in first-seen order, in its `reasons` column (NULL on a clear run); `SELECT guard, unnest(reasons) AS reason, count(*) FROM guard_runs GROUP BY 1, 2 ORDER BY 3 DESC` ranks them. That is
what the SPA's **Flow guards** view reads to rank guards by fires, never-fired
and run time, leaving out flow-guard's helper commands (`records.GuardHelpers`). The
write is best-effort and spawns nothing on the guard's exit: one JSON line
appended to `guard-runs.jsonl` under the state root (`FLOW_STATE_DIR`, else
the default), which the dev daemon ingests every few seconds beside
`hook-runs.jsonl`, keying each line to its worktree's project. It never
changes a guard's exit code, and a line whose project the store does not
know (a guard run inside a test fixture's repository) is dropped. `FLOW_GUARD_TELEMETRY=off` turns it off.

### Heavy-run slots

A `run-verify-list` `test` or `visual` list holds one of
flowd's heavy-run slots for as long as they run, so at most `FLOWD_HEAVY_SLOTS`
(default 2; anything but a positive integer refuses startup) run at once across
every worktree. The slots live in flowd's memory (`internal/api/slots.go`):
`POST /api/v1/slots/acquire`, `POST /api/v1/slots/release`, and
`GET /api/v1/slots`, which lists the holders. A holder whose pid is gone, or
that went 60 seconds without renewing, is dropped. The guard asks the shared
flowd `FLOW_RECORDS_ADDR` names (then `FLOW_ADDR`), never a workspace's
isolated one, so the cap holds across workspace-isolated worktrees. A guard
that cannot reach flowd runs without a slot (`internal/guard/core/heavyslot.go`).

## Agent roles

Every role's allowed pairs live in flowd's store, seeded once by migration
`0061_role_pairs.sql`; `skills/flow-contracts/model-policy.md`'s **Allowed pairs** section is
canonical for what the tiers mean. `flow policy get` prints them (and caches them for when flowd is
down), and flowd serves them on `GET /api/v1/policy`,
`PUT /api/v1/policy/roles/{role}` and `POST /api/v1/policy/roles` (several roles in one edit).

flowd serves the current roles with their pairs on `GET /api/v1/roles` — the role ids, groups and
`Does` lines embedded from `internal/modelpolicy/embedded/model-policy.md`, which
`make policy-copy` (run by `make web-dist`) copies from the repository at build time. The stats
SPA's **Agent roles** view draws that table, grouped by the pipeline stage each role runs in, each
role's base and opt-in pairs editable and saved straight to the store.

## Role costs

`GET /api/v1/stats/role-costs?from=&to=[&project=]` folds every dispatch started in the period by
the allowed-pairs role it ran as — `api.RoleOf` derives it from the stored role and the dispatch
key, a key no rule places counting as `other` — into its dispatches, cost, summed agent time
(parallel agents add up), median run, failed count and model · effort split, grouped by pipeline stage and costliest first within one, with
the weekly spend per role. Roles are derived at read time; no stored row changes. Each headless model call a guard makes -- `pair-judge`'s
judge and `plan-check`'s decider -- is recorded with that guard's run (`guard_runs.headless_*`,
migration `0082_guard_run_headless.sql`) and counted as one run of its role; calls made before
that migration were never stored. The stats SPA's
**Role costs** view draws it.

## Time split

Every stage run and dispatch row carries
the time split flowd stored for it: `llmMs`, `toolMs` (`toolMsBy` per tool, Bash by
command word) and `humanMs`. The rule (`harvest.TimeSplit`): each gap between two consecutive
timestamped transcript lines belongs to the line that ends it — an assistant line ends LLM time, and
so does a compaction summary (`isCompactSummary`) for its `compact_boundary`'s `durationMs`, the idle
before it staying human; a user line answering a `tool_use` ends tool time, and so does one of any
`origin.kind` but `human` (filed under its kind: `peer` for a subagent's message,
`task-notification`, `coordinator`, `auto-continuation`) and one a hook wrote (`rowSource` `hook`, or
a meta line opening `Stop hook feedback:`, filed under `hook`); a harness meta line with no origin
(a reminder or image) leaves its gap to the line after it unless that line is an assistant line,
when it ends the wait itself; any other user line (a user message after an assistant turn) ends
human time; gaps never overlap, so the three sum to the row's covered span.
`GET /api/v1/stats/run/{project}/{change}` sums the stored dispatch splits into
`totals.agentTimeSplit`, and splits `totals.idleMs` the same way into `totals.idleSplit`: the
gaps of the session transcript of every session the change's stage runs were marked in (whichever
agent marked them), each kept only where it lies inside an idle / parent segment, so its three sum to the share of idle those transcripts cover. The output is
stable for the same rows.

flowd's harvest tick stores the split (`cmd/flowd/timesplits.go`, `0115_time_splits.sql`). A stage
run is linked to the transcript of the agent that marked it, derived from its
`cc-<session id>-<agent>` session token — the session's own `<session>.jsonl` for `main`, the
agent's `subagents/agent-<id>.jsonl` otherwise; an `mf-`/`fi-` token gets no link and no split.
An ended dispatch gets its agent transcript's split at once; an ended stage run once its transcript
has a line at or past its end, or 15 minutes after it. Each row is computed once; a retime or
restamp of either instant clears it for the next tick to recompute. An open row has no split.

## Confidence estimates

Nothing files estimates any more: the `flow confidence` CLI and the implementer's filing step are
removed, and the store refuses an implement-stage estimate. Estimates filed before that stay readable;
flowd serves the tags on `/api/v1/confidence-tags` and the SPA's **Confidence** page, planning
estimates only, on `/api/v1/stats/confidence-summary`: four tiles (plans scored, average score, to
review, low below 70%), the plans to review lowest score first — each approved or declined in place
(`PATCH /api/v1/confidence/{project}/estimates/{id}/review`) — the decided plans newest first, and the
average score for each of the last 12 weeks. Older implement-stage rows stay stored and never show.
The run page shows no confidence.

## Quota snapshots

`flow quota snapshot` records the account's weekly-quota % without typing: it reads the Claude Code
status-line JSON on stdin and, when `.rate_limits.seven_day.used_percentage` (0-100) is present and
flowd's latest snapshot is not within the past hour (or there is none), asks flowd to store it. It
makes one `GET /api/v1/quota-snapshots/latest` (204 when empty) and at most one
`PUT /api/v1/quota-snapshots` with `{"pct": 0..100}`, which flowd stamps with its own now and
stores only when it holds no snapshot from the past hour (one atomic insert, answering success
either way), under a 500 ms timeout (`-timeout`, `-addr`), and exits 0 silently when the field
is absent, the hour is not up, or flowd is unreachable. Snapshots are kept at most hourly in
`quota_snapshots`; `GET /api/v1/quota-snapshots?from=&to=` (RFC 3339 instants) reads a half-open
window of at most 366 days.

The operator's status line must pipe into it on every refresh: in `~/.claude/statusline-command.sh`,
right after `input=$(cat)`, add

```bash
printf '%s' "$input" | flow quota snapshot >/dev/null 2>&1 &
```

The SPA's **Daily costs** view puts on each day's bar the quota % that day used — the day's last
snapshot less the day before's last, or the day's last itself when it dropped, a new quota week —
and the day's overall dollars per 1 % of quota; a day lacking a snapshot on either side shows none.
There is no manual entry: migration 0144 moved the earlier hand-entered readings into
`quota_snapshots` (each reading for day D at noon UTC of D−1, as the last snapshot of the day before) and dropped `quota_readings`.

## Jira transitions

The daemon can perform the pipeline's Jira status transitions itself: the
four-position forward-only table (To Do, In Progress, In Review, Done) with
retries against a transient Atlassian outage, so a landing run is not
stranded by one failing call. The mechanism lives in
`internal/jira`; flowd serves it at `POST /api/v1/jira/transition` (the `flow jira` CLI that drove
it is removed).

The target is a position name in any of its usual spellings — `In Review`
and `Code Review` resolve alike. An issue already at or past the target is
a success reported as `already <status> (no transition)`; nothing ever
moves backward, and a status matching no position is refused with its name
rather than guessed at.

The block is off until the daemon is given credentials. All three
environment variables are one unit — set them together or not at all;
`flowd` refuses to start on any partial combination:

| Variable | Meaning |
|----------|---------|
| `FLOWD_JIRA_SITE` | the site's base URL, e.g. `https://tweety53.atlassian.net` |
| `FLOWD_JIRA_EMAIL` | the Atlassian account's email |
| `FLOWD_JIRA_TOKEN` | that account's API token (id.atlassian.com → Security → API tokens) |

An unconfigured daemon starts normally and answers every transition with a
503 naming the variables — the pipeline treats any such failure as one
`Jira: skipped — <reason>` line and carries on, per the never-blocking
Jira contract. When run under the launchd agent, add the three variables
as an `EnvironmentVariables` dictionary in the installed plist (an
operator step, like loading the agent itself); when run from a shell,
export them first.

### Older issues

A late review's `older:` lines — defects a fix diff did not cause — are collected in the worktree's `.flow/sdd/older-defects.md` during the fix loop and, once the
surviving ones are settled (before the `IN_PROGRESS` write), recorded with
`flow record older -change <name> -text '<defect> — <file:line>'` (`POST
/api/v1/records/{project}/{change}/older`; `flow record older -list` and `GET
/api/v1/older/{project}` read the project's rows across changes, each with `filedIn`, the Jira
key it went to, empty until filed). At landing `flow-guard older-file <name>` calls `POST
/api/v1/jira/older` with `{"project", "change"}`: every unfiled row of the project becomes one
`- <text> (<change>)` line in a Task titled exactly `Older issues <PROJECT> #<n>`, `<PROJECT>` the
prefix of the change's `jiraIssue`. Lines go to the highest-numbered open bucket while it holds
fewer than 10, then to a new bucket numbered one past the highest of any status. Each row is marked
with its bucket's key, and a line a bucket already carries is not added again, so a rerun files
nothing twice. No Jira block (503), no Jira issue on the change (422) or a Jira failure leaves the
rows unfiled for the next landing; the guard prints `⚠ Jira: skipped — <reason>` and exits 0.

## Pricing

`flowd` seeds the published Anthropic per-model rates (`internal/store
/pricing_seed.go`, read from
https://platform.claude.com/docs/en/about-claude/pricing on 2026-08-14)
into the `pricing` table at every startup — an upsert, so this is a no-op
on every run after the first. Once a harvest batch commits, the daemon
prices every stage run it touched: each model's tokens are charged at
that model's own rate in effect at the run's start, with cache-creation
writes split into their two real rates (a 5-minute write costs 1.25x base
input, a 1-hour write costs 2x — collapsing them onto one rate silently
misprices whichever kind dominates), and fast-mode input/output rates
applied when the harness recorded `speed: "fast"`. A model absent from
the seed, a cache-creation write whose split was never recorded, or a
fast-speed run against a model with no published fast rate all price as
**unavailable**, never at a guessed or invented rate — the same
absence-is-not-a-value rule this store's metrics bag follows everywhere
else. See `internal/store/pricing.go` and `internal/store/pricing_seed.go`
for the mechanism, and `internal/harvest/attribute.go`'s `Bucket` for how
the cache-creation split reaches the metrics bag in the first place.

A dispatch is priced at the rate of the model its transcript says served
it (`signals.served_models`, the key with the most turns), never the alias
it was given. To price stage runs harvested before a pricing change again,
`POST /api/v1/pricing/reprice` with `{"since": "<YYYY-MM-DD>"}`: it answers how many runs
priced and how many were skipped for want of tokens or a rate.

Each dispatch row is also priced at its served model's rate in effect at
its start, set on its own `metrics.cost_usd` and repriced by
the same endpoint. Readers show it as a breakdown only, never added to
a stage total, since the stage run's `models.<m>` already holds those
tokens.

A transcript record goes to the stage window of its session that contains
its timestamp; a record between two stage windows goes to the stage that
began last before it, up to the change's finish, and a record before the
session's first mark goes to none. The spend the earlier rule dropped
between windows is back-filled once, when `flowd` starts, from the
transcripts still on disk — only the bytes already harvested, before the
watcher's first cycle — and the `harvest_backfills` row `stage-gap-cost`
records that it ran, so it never runs again.

The run costs views count the parent's own command time from
`guard_runs`: a guard run belongs to the change whose `-worktrees/<change>`
segment the worktree it was pointed at carries — the first argument that
is a directory under such a path, else its working directory. Parent
commands are those runs' union outside every dispatch row, and idle /
parent is the wall clock left over.

## Checking attribution by hand

A stage run recorded with `session_id` NULL leaves the harvester attributing
transcript offsets to nothing: the dashboards just look empty and nothing fails
loudly.

While a `flow-postgres` stack and `flowd` are both running (see above),
and while a real `/flow*` command is mid-run (so a change and at least
one stage mark already exist):

```bash
# 1. Find the change's most recent stage run.
curl -s 'http://127.0.0.1:4173/api/v1/stage-runs?project=<project-key>&name=<change-name>&sort=-started_at&limit=1' | jq .

# 2. Wait one harvest cycle (5s, cmd/flowd's harvestInterval) -- longer
#    if the mark's own turn hasn't flushed to the transcript yet.
sleep 6

# 3. Re-query the same stage run by id.
curl -s 'http://127.0.0.1:4173/api/v1/stage-runs?id=<id>' | jq '.stageRuns[0] | {sessionId, metrics}'
```

Expect `sessionId` to be a real session id, not `null`, and `metrics` to
carry a non-empty `tokens` object and a `cost_usd` — not `{}`. A stage
still short of its first flushed turn, or run on a harness that writes no
transcript, stays `sessionId: null` with empty `metrics`
honestly — that is the *recorded, not measured* state (see "Pricing"
above and this repository's `run-telemetry` capability), not a
symptom by itself. What is a symptom: every stage run staying unbound
minutes after it should have flushed, across every change. On Claude Code `sessionId` is set by the mark itself from
`CLAUDE_CODE_SESSION_ID` and is present before the first harvest
cycle; only `metrics` waits on the harvester.

A dispatch row begun late is corrected through flowd's `POST
/api/v1/records/{project}/{change}/dispatches/retime`, which requires a reason; the row's first
original instants are kept in its `retimed` column across later retimes, beside the latest reason.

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
