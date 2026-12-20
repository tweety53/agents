# Graph check

Loaded by `flow.verify` (`skills/flow/verify.md`, `skills/flow-interactive/SKILL.md` step 4) for every worktree whose project declares `## graph check`. A hand-kept test-selection graph links backend files to the routes, tables and jobs they touch; recordings cannot see those links, so a wrong link silently skips tests.

## Project config

```markdown
## graph check

| Setting | Value |
|---------|-------|
| `paths` | comma-separated globs of the backend files the graph links (`src/**/*.php`) |
| `graph` | the graph file, relative to this project root (`../gymie-playwright/rts/graph.json`) |
| `select` | the command that runs the tests the graph selects for a diff (`cd ../gymie-playwright && npm run test:selected`) |
```

## Trigger

Run per worktree of the change (or request) whose project declares `## graph check`; a project without the section is not configured and is skipped. Capture the diff first, then feed it to the guard, never as a bare pipe:

```bash
changed=$(git -C <wt> -c core.quotePath=false diff --name-only <merge-base>..HEAD) || { echo "graph check: git diff failed in <wt>"; exit 1; }   # a failed diff fails the step
printf '%s\n' "$changed" | flow-guard check-graph-trigger <wt>
```

- Exit 0: dispatch the checker (below).
- Exit 1: skip.
- Exit 2 with `GRAPH-TRIGGER-NOT-CONFIGURED`: the section is not declared; skip.
- Any other exit 2 (the section is declared but cannot be read: twice, empty `paths`): blocking; fix the section and re-run, never treat it as a pass.

## Graph worktree

Before dispatching, the dispatcher makes sure the graph-owning repo (the repo holding `graph`) has a worktree in the change, on the same branch name and base as the change's other worktrees:

- `/flow-interactive` executor: `git -C <graph repo> fetch origin && git -C <graph repo> worktree add <graph repo>-worktrees/<name>-r<n> -b <name>-r<n> origin/<base>` (skip when it exists). It is one of the request's repos: it is verified in step 4, lands in step 5 through that repo's merge-and-push route to `<base>`, and its worktree is removed with the request's.
- `/flow` executor: `flow-guard kickoff-worktree -C <main checkout of the change's project> <graph repo main checkout> <name>` (it records the worktree in the change's state), so integrate and land push its commit with the change's other repos.

## Dispatch

The coordinator (interactive) or executor (`/flow`) dispatches ONE fresh `graph-checker` (`core.md` **Dispatch envelope**, `Role: graph-checker`, `Key: graph-check-<k>` with `<k>` numeric, the highest `graph-check-` number in the session + 1, `Request: <n>` in a session, `model:` on an allowed `flow policy get` pair) with: the worktree, its merge base, the matched `MATCH:` lines, the `## graph check` settings, the app URL per `## run` (start it first if it is down), the graph worktree above, and `REPORT FILE: <abs-worktree>/.flow/sdd/graph-check-<k>-report.md`.

## Contract (graph-checker)

1. For each matched file, trace the code to every route, table and job it touches.
2. Confirm each link with running-app evidence: exercise the endpoint or job, read SQL logs. Temporary log lines are allowed only when each carries the marker `flow-guard check-tmp-log` names (run it once first; every message prints the marker).
3. Compare with the file's links in the graph; add missing links and correct wrong ones in the graph file, committed in the graph worktree (one commit, module scope).
4. Run `select` and fix any test the newly selected set breaks only when the break is the change's own defect; report the rest.
5. Remove every marked line, then run `flow-guard check-tmp-log <wt>` in every worktree it touched (it searches tracked and untracked, non-ignored files from the repo root); exit 1 means a marker is left: remove it and re-run until exit 0. Never commit a marker.
6. Report: `status: DONE | BLOCKED`, `links added:` / `links changed:` (file → route/table/job, with the evidence), `commit:` per repo, `newly failing:` (test — failure, or `none`).

The dispatcher reads the report, re-runs `flow-guard check-tmp-log` on every touched worktree, and treats any `newly failing:` test as a failing check (`verify.md` **Failing checks**). The graph worktree's own diff never re-triggers: no project declares the graph file under `paths`.
