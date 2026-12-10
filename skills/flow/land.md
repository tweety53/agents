# Land, self-review and cleanup

Loaded on bare `/flow` at `IN_PROGRESS` or from `skills/flow/verify.md`.

Run `flow-guard integrate-change` from the parent's shell outside every worktree (pass `--harness` / `--session-token` when given). Exit 0 ends on `NEXT:`; exit 1 ends on `STOP: <kind>` (fix and re-run once; if not yours — dirty main checkout, no remote, missing `gh` — report and ask); exit 2 stops.

## Prepare

Delete and commit task-only captures first, then:

```bash
flow-guard integrate-change prepare <main-checkout> <name>
```

`NEXT:` naming `cleanup` skips to **Run 2**. `STOP` handling: `unfinished-work` → finish per `verify.md`, re-run `prepare`; `sync-conflict` → **Conflict**, re-run `prepare`; `base-mismatch` → set `branch.<branch>.flowBase` per the stop line, re-run `prepare`; `no-remote` → report.

Take `ROUTE: <route>` unasked (`## default landing route`); only `ROUTE: ask` asks (**Open a pull request** *(recommended)*, **Merge and push**, or **Handle it manually**).

## Run 1 — commit and land

```bash
flow-guard integrate-change commit <main-checkout> <name> <worktree>="<type>(<module>): <subject>"...
flow-guard integrate-change land <main-checkout> <name> [--route "<route>"]
```

One subject per worktree `NEXT:` names. `STOP` handling: `sync-conflict` → **Conflict**, re-run `land`; `landing-route` → ask route, re-run with `--route`; `pr` (no `gh`) → print create-PR URL, ask if opened, re-run with `--pr-url <worktree>=<url|none>`.

## Conflict

Resolve in place keeping upstream *and* this change's intent, no conflict markers, `git add`, `git -C <worktree> rebase --continue`. Never `rebase --abort`, `--skip`, or `-X ours`/`-X theirs`.
- Modify/delete on a replaced file: carry upstream intent into the replacement, keep deleted, note in handoff.
- Conflicted visual-baseline PNG: recapture against the synced worktree, `git add`, stop any started stack, continue.
- Unresolvable conflict (other modify/delete, non-baseline binary, upstream removed needed code): leave rebase in place and ask.
- After resolving: run `## lint` and `## test` once (failure stops before landing) and note resolutions in handoff.

## Self-review pass

After `land`, in the canonical worktree, before cleanup (skip if `flow.self-review` is already completed): write `flow self-review bundle -C <canonical-wt> -change <name>` to `<sr-dir>/bundle.md`, run `skills/flow-self-review/SKILL.md`, and end `flow stage end -command '/flow' -stage flow.self-review -outcome completed <name>`. On a product defect, end `-outcome stopped` and enter a fix run.

**Merge and push** continues into **Run 2**; **pull request** and **manual** stop with a brief handoff (change, route, PR URL, next step, `/clear`, `/flow <name>`).

## Run 2 — cleanup

```bash
flow-guard integrate-change cleanup <main-checkout> <name>
```

Run with `timeout: 600000` (can restart `flowd`). `STOP` handling: `self-review-report` → run self-review pass, re-run; `change-save` → restore file, re-run; `worktree-cleanup` `REFUSED: … check 3` → Run 1 again.

Run `flow-guard older-file <name>` (files recorded `older:` defects in Jira; exits 0, `⚠ Jira: skipped — <reason>` on failure), then transition Jira to Done on `JIRA: transition <KEY> to Done` (failure: `⚠ Jira: skipped — <reason>`). Report finished status (change, worktrees, remote branch, main checkout, Jira, the `older-file` line, plus any `REFRESH-REFUSED`/`FLOWD-RESTART-FAILED` verbatim). No next command.
