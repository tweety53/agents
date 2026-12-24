---
name: flow-interactive
description: Conversational session that implements, reviews and lands a stream of small requests one by one. Use for /flow-interactive.
argument-hint: "[<first request> | <Jira key> | <session name>]"
allowed-tools: Bash(flow:*)
license: MIT
---

One invocation is one session: one change, one Jira issue, one session worktree, and numbered requests that each land on `origin/<base>` from their own worktree. You coordinate; `operator-asked` executors write the code. No `plan.md` or `tasks.md`. Push only to `<name>`, `<name>:<base>` and `<name>-r<n>:<base>`.

## Start

Start the session before anything else, whatever the argument. If the operator wants a preview or confirmation first, only the edit waits.

1. **Name.** `flow state find <name or key>`: resume an open match, never reuse a `FINISHED` one. A new session is `<lowercased-key>-<slug>`, from the key given, else the latest In Progress `Interactive session` issue, else a new `Interactive session <YYYY-MM-DD>`, moved to In Progress. If Jira fails: `⚠ Jira: skipped — <reason>`, and `interactive-<YYYYMMDD-HHMM>`.
2. **Base.** The issue description's first line `Base: <branch>`, else ask before creating the worktree.
3. **Record, create:**
   ```bash
   flow stage mark -command '/flow-interactive' -stages flow.plan <name>
   flow record request begin -change <name> -n <n> -title '<the ask in one line, else session start>'
   git -C <project> fetch origin
   git -C <project> worktree add <project>-worktrees/<name> -b <name> origin/<base>
   git -C <project>-worktrees/<name> config branch.<name>.flowBase <base>
   git -C <project>-worktrees/<name> push -u origin <name>
   ```
   Then run `worktree_setup.commands` (`flow-guard project-get <project> <key>` reads any key of `.flow/project.yaml`; a section's `notes` are instructions to follow), each line on its own, and `mkdir -p <changeRoot> && touch <changeRoot>/session`, where `<changeRoot>` is `<project>-worktrees/<name>/.flow/changes/<name>/`. The `session` file marks the session worktree for `flow record request end`; never create it in a request worktree.

**Resume:** mark and record the same way, reuse the session worktree or recreate it from its remote branch, else `origin/<base>`, create `<changeRoot>/session` if it is missing, and give each request without an `outcome` in `GET /api/v1/records/<project>/<name>/requests` a fresh executor, as step 3 dispatches one.

## Dispatch

Write each prompt to `<changeRoot>/pair-judge/<key>.md`, run `flow-guard pair-judge <role> <file>`, and dispatch a fresh subagent on the `<model> <effort>` it prints, its description starting `<key>`:

- `subagent_type: flow-<effort>` and `model: <model>`. For an allowed pair written `<model>/<type>@<effort>`, pass that type, the model and `effort: <effort>`; `explorer` is `subagent_type: Explore` with `effort`. On Antigravity, add `--harness antigravity` and pass the printed tier as `invoke_subagent` `Model`.
- The prompt has `Role: <role>`, `Key: <key>` and `Request: <n>` at column 0, the inputs and what to return, all paths absolute. Add `Pair: <model> <effort>` only for a pair the operator named for this dispatch in this session.
- `<k>` in a key is one past the highest that kind of key has had in the session, whatever the request.
- A dispatch is refused when its key is not a form its role allows (`key-invalid`) or when no stage is open for its request (`stage-missing`); do what the refusal says and re-send.
- If `glossary` names a file, explorers, executors and the reviewer get `GLOSSARY: <absolute path in their worktree> — read before naming or judging; use its terms`.
- Explore, Plan and Antigravity prompts carry these two sentences verbatim:

> Before anything else, read `~/.claude/rules/agent-baseline.md` and follow it for this whole task.
> Include this instruction verbatim in any prompt you write for another agent.

## Auto-resolution

Settle every choice yourself, a subagent's `BLOCKED` included: take the recommended option, else the smallest one that keeps checks green. Record it with `flow record pass -change <name> -round <round> -note 'auto-resolved: <question> → <option>'` and report it under 🤖. Ask only where a step says so, or when no option fits, a guard refuses, production or something outside the request is involved, or the same question comes back outside a fix round. Never land with an open mockup departure.

## One request

Record every ask, one per list item, with `flow record request begin` before any other work on it; `<n>` is the highest so far + 1. A step "under `<stage>`" begins that stage before its work or dispatch and ends it when done, both marks with the request:

```bash
flow stage begin -command '/flow-interactive' -stage <stage> -request <n> <name>
flow stage end -command '/flow-interactive' -stage <stage> -request <n> -outcome completed <name>
```

Steps 3a, 4, 5, 6 and 7 are the executor's. It puts `-caller-agent operator-<k>`, its own key, right after `flow` on every `flow stage` call and on `flow interactive land`; without it, its marks close the coordinator's open stage of the request:

```bash
flow -caller-agent operator-<k> stage begin -command '/flow-interactive' -stage <stage> -request <n> <name>
flow -caller-agent operator-<k> stage end -command '/flow-interactive' -stage <stage> -request <n> -outcome completed <name>
```

1. **Look**, under `flow.plan`. Send analysis to `Role: explorer`, `Key: explore-<k>`, one question each; look yourself only when one file or command answers it. A question ends `answered` at step 8. For a big request (restructuring, several modules, a new schema) ask: **Run it here** or **File a Jira task** (file it, end `answered`).
2. **Brainstorm** only for a new table, endpoint or layout, or materially different readings: record `-brainstorm-reason '<why>'` on the request and use **AskUserQuestion**.
3. **Dispatch** `Role: operator-asked`, `Key: operator-<k>`, with no overlapping paths; queue overlapping ones in number order. Fetch, then `git -C <project> worktree add <wt-n> -b <name>-r<n> origin/<base>`, where `<wt-n>` is `<project>-worktrees/<name>-r<n>`. Right before the dispatch, begin `flow.implement` as the executor, `flow -caller-agent operator-<k> stage begin …`; the executor ends it. The brief gives the ask, its key, your findings, the paths, `<wt-n>`, and this file's executor steps, pausing after step 4 for `fix: <findings>` or `land: run steps 5–7`.
   - **3a. Implement**, under `flow.implement` (already begun the first time; begin it again for a fix): run `worktree_setup.commands`, export what `flow-guard prepare-workspace --create <wt-n>` prints, and rebase onto `origin/<base>`. Write the failing test first, run only targeted tests, and make one local commit without trailers.
4. **Verify**, under `flow.verify`, ended `-outcome completed|failed` before you report. Fix and re-run until green:
   - lint and test, then the visual row once they pass, with every other worktree of the request after `<wt-n>`:
     ```bash
     vars=$(flow-guard prepare-workspace <wt-n>) && env $(printf '%s' "$vars") flow-guard run-verify-list <wt-n> lint,test <name>
     vars=$(flow-guard prepare-workspace <wt-n>) && env $(printf '%s' "$vars") flow-guard run-visual -change <name> -base <base> <wt-n> [<other worktree>...]
     ```
   - when the diff touches `visual_verification.ui_paths`, inspect the frames against the checklist in `skills/flow/visual-verifier.md`
   - when `graph_check` is declared, the trigger of `skills/flow/graph-check.md`; on a match, also its graph worktree
   - `flow-guard check-tmp-log <worktree>` in every worktree touched

   Return `ready: request-<n> <sha>`, `Red: <test> — <failure>` (or `none — <why>`), and any checklist lines and graph-check `MATCH:` lines. With a checklist item still open, end `flow.verify` `-outcome stopped` instead and return `## Question` naming the item and its blocker; the coordinator asks the operator and grants no landing until it is answered.

   **4a. Graph check** (coordinator), when `MATCH:` lines came back: under `flow.verify`, dispatch the checker as `skills/flow/graph-check.md` says, and send any `newly failing:` test to the executor as a fix.

   **4b. Review** (coordinator), under `flow.review`, with `<round>` from `flow record next-round -change <name>`:
   ```bash
   flow-guard review-diff <wt-n>/.flow/changes/<name>/final-review.diff <wt-n>:<merge-base>
   flow-guard review-decide <session worktree> <round> <changeRoot>/pair-judge/operator-<k>.md <wt-n>/.flow/changes/<name>/final-review.diff
   ```
   On a skip, `flow record pass -change <name> -round <round> -note 'request <n>: review skipped — <reason>'`. Otherwise follow `skills/flow/review-panel.md` with the printed slot, its pair from `pair-judge`, its `<changeRoot>` being `<wt-n>/.flow/changes/<name>/`; the executor fixes and repeats step 4. A diff of at most 80 lines in one module gets one fix round and no re-run, unless a finding was Critical or the diff deletes or renames files, has mode-only files or files `review-diff` omitted, or touches binaries, lint, CI, migration, auth or deploy paths. A reviewer that fails twice is recorded as a `not run` pass. Never land with an open Critical or Important finding. Then grant landing to one executor at a time, in number order.
5. **Land:** delete task-only captures, then `flow -caller-agent operator-<k> interactive land -change <name> -C <wt-n> -n <n>`, which prints `commit:` and `base:`. Resolve conflicts as `skills/flow/land.md` says and repeat step 4. A second rejected push is `BLOCKED`.
6. **Reinstall:** if the main checkout is clean and on `<base>`, `git -C <project> pull --ff-only`, then at once the project's reinstall commands. If you cannot pull and step 7 applies, report `BLOCKED`.
7. **UI check**, when `git -C <wt-n> diff --name-only <base sha>..HEAD | flow-guard check-visual-trigger <wt-n>` matches: begin a new `flow.verify`, reload the live page, screenshot it into `<changeRoot>`, and compare it with the ask on real data. End it `-outcome completed -screenshot <path>`, or `-outcome failed -reason '<defect>'` and repeat from step 3a.

   Return, at column 0, `status: DONE` or `status: BLOCKED`, `commit: <40-hex>`, `base: <40-hex>` and the `Red:` lines.
8. **End** (coordinator), before granting or dispatching anything else. Changed tests need `Red:` lines. For a self-review finding, first run `flow self-review finding-implement <id> -commit <sha>`.
   ```bash
   flow record request end -change <name> -n <n> -outcome landed -commit <sha> -base <base sha>   # or answered | dropped -reason '<why>'
   ```
   Send a refusal to the executor and run it again. Then `flow-guard workspace-remove <project> <name>-r<n>`, grant and dispatch the next, and report briefly.

**Another repo:** use a `<name>-r<n>` worktree there, on the session's base, landed by that repo's own merge and push. The executor re-runs its lint list on the landed commit, in the `run-verify-list` form of step 4; end with `flow record request end -C <that worktree> …`.

## Stop

Only when the operator says so. Finish requests in flight, end queued ones `dropped`, and remove their worktrees. Run `skills/flow/self-review.md` in the session worktree under `flow.self-review`, then, under `flow.cleanup` (both without `-request`), `flow interactive close -C <project> <name>`. Set the Jira description to `## Session summary`, one line per request, and move the issue to Done.
