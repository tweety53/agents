# Graph check

Run by `/flow`'s verify and `/flow-interactive`'s for every worktree whose project declares `graph_check`. A hand-kept test-selection graph links backend files to the routes, tables and jobs they touch; recordings cannot see those links, so a wrong link silently skips tests.

## Trigger

Per worktree of the change (or request). Capture the diff first, then feed it to the guard, never as a bare pipe:

```bash
changed=$(git -C <wt> -c core.quotePath=false diff --name-only <merge-base>..HEAD) || { echo "graph check: git diff failed in <wt>"; exit 1; }   # a failed diff fails the step
printf '%s\n' "$changed" | flow-guard check-graph-trigger <wt>
```

- Exit 0: dispatch the checker (below).
- Exit 1: skip.
- Exit 2 with `GRAPH-TRIGGER-NOT-CONFIGURED`: `graph_check` is not declared; skip.
- Any other exit 2 (the settings file is invalid or outdated, or `graph_check.paths` is empty): blocking; fix the file and re-run, never treat it as a pass.

## Graph worktree

Before dispatching, the dispatcher makes sure the graph-owning repo (the repo holding `graph_check.graph`, a path relative to the project root) has a worktree in the change, on the same branch name and base as the change's other worktrees:

- `/flow-interactive` executor: `git -C <graph repo> fetch origin && git -C <graph repo> worktree add <graph repo>-worktrees/<name>-r<n> -b <name>-r<n> origin/<base>` (skip when it exists). It is one of the request's repos: it is verified in step 4, lands in step 5 through that repo's merge-and-push route to `<base>`, and its worktree is removed with the request's.
- `/flow` executor: `flow-guard kickoff-worktree -C <main checkout of the change's project> <graph repo main checkout> <name>` (it records the worktree in the change's state), so integrate and land push its commit with the change's other repos.

## Dispatch

The coordinator (interactive) or executor (`/flow`) dispatches ONE fresh `graph-checker`, under `flow.verify` (your skill's **Dispatch** section, `Role: graph-checker`, `Key: graph-check-<k>` with `<k>` numeric, the highest `graph-check-` number in the session + 1, `Request: <n>` in a session) with: the worktree, its merge base, the matched `MATCH:` lines, the `graph_check` settings (its `notes` included), the app URL per `apps` and `run` (start it first if it is down), the graph worktree above, and `REPORT FILE: <changeRoot>/graph-check-<k>-report.md`.

## Contract (graph-checker)

1. For each matched file, trace the code to every route, table and job it touches.
2. Confirm each link with running-app evidence: exercise the endpoint or job, read SQL logs. Temporary log lines are allowed only when each carries the marker `flow-guard check-tmp-log` names (run it once first; every message prints the marker).
3. Compare with the file's links in the graph; add missing links and correct wrong ones in the graph file, committed in the graph worktree (one commit, module scope).
4. Run `graph_check.select` and fix any test the newly selected set breaks only when the break is the change's own defect; report the rest.
5. Remove every marked line, then run `flow-guard check-tmp-log <wt>` in every worktree it touched (it searches tracked and untracked, non-ignored files from the repo root); exit 1 means a marker is left: remove it and re-run until exit 0. Never commit a marker.
6. Report: `status: DONE` or `status: BLOCKED`, `links added:` / `links changed:` (file → route/table/job, with the evidence), `commit: <40-hex>` per repo at column 0, `newly failing:` (test — failure, or `none`).

The dispatcher reads the report, re-runs `flow-guard check-tmp-log` on every touched worktree, and treats any `newly failing:` test as a failing check (`verify.md` **Failing checks**). The graph worktree's own diff never re-triggers: no project declares the graph file under `graph_check.paths`.
