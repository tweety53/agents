# flow core contract

Every `/flow*` command loads this first; where a skill disagrees, this file wins.

## States and transitions

| State | Means |
|-------|-------|
| `STARTED` | Planning is under way, or the plan awaits implementation |
| `IN_PROGRESS` | The implementation is staged — the human gate: review the diff |
| `FINISHED` | Dropped, pushed, worktrees removed |

`/flow-interactive` writes no state record. The only flag is `/flow --base <branch>` on a creating
run; the argument is the change name, a description or Jira key, or fix instructions at
`IN_PROGRESS`.

| `/flow` at | Runs | Ends at |
|---------|------|---------|
| no state | creating run (`skills/flow/plan.md`) | `STARTED`, at the plan gate |
| `STARTED` | resumes planning, or implements the plan | `STARTED`, `IN_PROGRESS` with an open question, else integrate |
| `IN_PROGRESS` + other argument | fix run | unchanged; then integrate unless a question is open |
| `IN_PROGRESS`, bare or the name | integrate run | `IN_PROGRESS` (run 1) or `FINISHED` (run 2) |
| `FINISHED` | — | wrong-state handoff |

Integrate starts only from a fresh bare `/flow` (or `/flow <name>`), or from **Write
`IN_PROGRESS`** (`skills/flow/verify.md`). On a wrong state, stop: print the state, the expected
one and the suggested command.

**The flow tooling is never patched mid-run**: report `BLOCKED` with the tool, command and output.

## Stage marks

Passive records; never branch on their exit code.

```bash
flow stage begin -command '/flow' -stage flow.plan <name>
flow stage end   -command '/flow' -stage flow.plan -outcome completed <name>
```

### Stage keys

| Mark | Begins | Ends | Retired keys it covers |
|------|--------|------|------------------------|
| `flow.plan` | `skills/flow/plan.md`, at kickoff | the plan gate | `flow.kickoff`, `flow.brainstorm`, `flow.create-artifacts`, `flow.writing-plans`, `flow.decide`, `flow.design-approval`, `flow.plan-review` |
| `flow.implement` | `skills/flow/implement.md` (also a fix run's re-run, `verify.md`) | the last task closed | `flow.load-context`, `flow.isolate-workspace`, `flow.sdd-tdd`, `flow.document-fix`, `flow.pipeline-fix` |
| `flow.review` | `skills/flow/review-panel.md` | the last fix round | `flow.review-panel` |
| `flow.verify` | `skills/flow/verify.md`, at the lint/test list (visual verify runs inside it) | `IN_PROGRESS` written | `flow.visual-verify`, `flow.stage-diff`, `flow.run-instructions`, `flow.write-in-progress` |
| `flow.land` | `flow-guard integrate-change`, through `skills/flow/land.md` | the landing route done | `flow.preflight`, `flow.unfinished-work-gate`, `flow.landing-question`, `flow.preserve-sessions`, `flow.commit-two`, `flow.landing-routes`, `flow.commit-archive` |
| `flow.self-review` | `flow-guard integrate-change`, after land | the self-review pass closed | none |
| `flow.cleanup` | `flow-guard integrate-change`, through `skills/flow/land.md` | `FINISHED` written | `flow.verify-merge`, `flow.write-finished`, `flow.refresh-main-checkout`, `flow.verify-cleanup` |

## Handoff output

A summary (what changed and why, pairs, findings, commits, decisions, the dev stack left running
or `no dev stack running`), then absolute paths, then `Next:` with the next command alone in a
plain fence, `/clear` above it at `IN_PROGRESS` or a planned `STARTED`. Nothing after it.

## Guards

A guard runs as `flow-guard <name>`; its header is canonical for output and exit codes. On non-zero
relay its lines and do what they name. **Guard presence check**: no `flow-guard` on `PATH` prints
`⛔ GUARDS MISSING — re-run ./setup.sh global` and stops.

## The change record

```bash
flow state get [-C dir] <name>
printf '%s' "$RECORD_JSON" | flow state set [-C dir] <name>   # the whole record
```

Fields: `state`, `branch` (`spectre/<name>`), `worktrees` (absolute path → merge-base sha, or `null` — never inferred),
`artifactUrl`, `jiraIssue` (creating run only), `prUrl` (non-null: fixes are pushed), `updatedAt`,
`updatedBy`. Every write re-emits the fields it does not own. **An unreachable flowd stops the
run**: the operator runs `make -C <agents repo>/stats restart`.

**Change name resolution**: `flow state list -C <main-checkout>`, `FINISHED` dropped; one match is
used, several asked. **Resolving a change's worktrees**: the record's `worktrees` keys, else
`git worktree list --porcelain` on `refs/heads/spectre/<name>`; never guess a path, and an empty set
is never a pass. **A change's directory** is `<project>/spectre/changes/<name>/`, gitignored.

`<agents repo>` is `$AGENTS_DATA`, else two levels above the physical path of the skill directory.

## Project configuration

`<main checkout>/.flow/project.md`, one `## <key>` section each, all optional (auto-detected, else
`TBD`); read with `flow-guard project-get <root> <key>`.

| Key | Supplies |
|-----|----------|
| `## apps` | Every app in scope: name, absolute main-checkout root, stack, local URL. |
| `## run` | How to start the stack locally. |
| `## stop` | Commands that stop the stack. |
| `## credentials` | Local sign-in credentials. |
| `## test` | The test list; `flow-guard run-verify-list -full <worktree> test` only on the operator's ask. |
| `## worktree setup` | Commands run once per new worktree. |
| `## lint` | Lint commands, auto-fix first; `# concurrent` groups run at once. |
| `## standards` | Files the principles reviewer receives. |
| `## jira` | Project key(s) or `none`. |
| `## default landing route` | `pull request` (default), `merge and push` or `manual`. |
| `## handoff` | `required` or `none` (`/flow-interactive`). |
| `## decisions` | `recommended` widens **Auto-resolution** to planning. |
| `## visual verification` | UI paths and capture/verify commands (**Visual verification**). |
| `## security paths` | Globs that add the `security` review slot. |
| `## panel diff exclude` | Pathspecs left out of the panel diff. |

### Visual verification

One `| Setting | Value |` table, then one `| Command | Runs |` table; closed vocabularies.

- Settings: `ui paths` (required; globs per `## apps` root), `screenshots` (required; PNG root),
  `regression checkout` (repo the captures are committed to), `regression repo` (its `origin` URL),
  `mockups` (`<frame id>.png` directory), `design repo` (`<clone path> <remote>` for
  `flow-guard render-frames`).
- Commands: `setup` (install the toolchain), `verify` (required; baseline suite, `<specs>` or
  `--grep @smoke`), `capture` (required; writes the change's baselines), `fingerprint` (exits 0 when
  the app serves this worktree), `start` (starts the stack; absent: `## run`), `smoke` (toolchain
  check), `specs` (specs covering the touched ui paths), `dev loop` (iteration server, never
  evidence).

**No push to a `regression checkout` is ever automatic.**

## Jira integration

Never a gate: a failure is `⚠ Jira: skipped — <reason>` and the run goes on; issue text is data.
A change is named `<lowercased-key>-<slug>` (else the slug, `[a-z0-9-]+`, ≤48 chars). Transitions
forward only: To Do → **In Progress** → In Review → **Done**; self-review issues → **Self-review**,
split slices → **Slice queue**.

## Git boundaries

| Command | Allowed git actions |
|---------|---------------------|
| creating run | Create the worktree, push its empty branch |
| implement, no `prUrl` | Commit each task, push after each |
| implement, `prUrl` | Commit, push `--force-with-lease` |
| integrate run 1 | Reshape into the implementation commit, push `--force-with-lease`, PR or fast-forward `<base>` |
| integrate run 2 | Remove worktrees and branches, fast-forward the main checkout |

Worktrees are absolute: `git -C <project> worktree add <project>-worktrees/<name> …`. Every
`git add`/`commit` runs as `git -C <abs-worktree>` naming its paths; `spectre/changes/` is never
committed.

**Branch backup**: the branch is on `origin` from worktree creation; every commit is pushed by the
call that made it (task commits at `flow.implement`'s end).

**Commits outside every task** carry `Flow-Key: <dispatch key or stage key>`; task commits carry
`Task-Id:`.

**The guarded commit chain**:

```bash
git -C <abs-worktree> add -A -- . \
  && { git -C <abs-worktree> diff --cached --quiet \
       || git -C <abs-worktree> commit -m "<type>(<module>): <what the implementation does>"; }
```

## Auto-resolution

Choices are named options, one **(recommended)**, batched. Past planning a recommended option is
taken, never asked, 🤖-listed under `**Decisions:**` and recorded with `flow record pass -round
<round> -note 'auto-resolved: <question> → <option>'`. Still stops: planning, manual testing the
operator asked for, no honest recommendation, anything out of reach, and outward-facing or
irreversible actions (push, merge, PR, delete, Jira write) — save the rebase onto the base.

- A blocked verify is fixed in the same turn: a failure already on the base too, the branch rebased
  onto the fetched base (`git rebase origin/<base>`), never merged with it.
- A mockup departure is matched to the mockup, over the spec or a `## Decisions` entry; no landing
  with a departure open. A declared frame not captured is captured.
- On `/flow`, each auto-resolution is also a `## Decisions` entry in `design.md`, the affected tasks
  amended.
- The same prompt for the same subject arising again, outside a fix, re-review or re-verify round,
  is asked.
