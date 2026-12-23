---
name: flow-interactive
description: Conversational /flow session — one invocation is one change, one Jira issue and one session worktree, and a stream of requests the main session coordinates. Each request is looked at live by the coordinator, then one pair-judged operator-asked subagent — up to three at once, each in its request's own worktree — implements it test-first and verifies it, the coordinator reviews it with the primary reviewer alone (or none, when the decider skips it), and it lands it by merge and push, reinstalls and, when it touches ui paths, checks the live page; an explicit stop runs one self-review pass, cleanup and FINISHED. Every request is recorded in flowd; no change artifacts. Use for /flow-interactive.
allowed-tools: Bash(flow:*)
license: MIT
---

One `/flow-interactive` invocation is one **session**: one store change, one Jira issue, one session worktree, and **requests** (`flow record request`), each shipped to `origin/<base>` (`flow-guard resolve-base-branch <worktree>`) from its own worktree with stage marks carrying `-request <n>`. Main session is **coordinator**; code requests run in fresh `operator-asked` subagents (up to 3 in parallel) and are reviewed before landing. No change artifacts.

Load `skills/flow-contracts/core.md` first. Argument is empty, a first request, a Jira key, or an open session name. Push only to `<name>`, `<name>:<base>`, `<name>-r<n>:<base>`.

## Session start & resume

Every invocation starts the session first, whatever the argument; a question is a request that ends `answered`. Start order: the `flow.plan` mark below, then an open request (`flow record request begin`), before any other tool call, so every ask is tracked. `<n>` = highest + 1 (`1` for a new session; an empty argument records `session start`). An ask to preview, draft, or confirm first holds only the edit: start the session, record the request, show the draft in step 1 (Look), then wait.

Before `flow.plan`, look a name or key up in every project with `flow state find <name>`: an open match resumes (**Resume**, `-C` its project); a `FINISHED` one is never marked or reused — name a new session instead. Name a new session `<lowercased-key>-<slug>` after its Jira issue (key in args, else latest In Progress `Interactive session`, else create `Interactive session <YYYY-MM-DD>`, no description, In Progress); with no Jira issue, name it `interactive-<YYYYMMDD-HHMM>` (Jira failure: `⚠ Jira: skipped — <reason>`).

```bash
flow stage mark -command '/flow-interactive' -stages flow.plan <name>
flow record request begin -change <name> -n <n> -title '<the ask in one line, else session start>'
flow-guard project-get <project> "default landing route" --enum "pull request" "merge and push" manual
flow-guard project-get <project> handoff --enum required none
git -C <project> fetch origin
git -C <project> worktree add <project>-worktrees/<name> -b <name> origin/<base>
git -C <project>-worktrees/<name> push -u origin <name>
```
`<base>` comes from the Jira issue: its description's very first line must be `Base: <branch>`. Absent, unreadable, or no Jira issue → ask the operator which branch before creating the worktree; never default to origin/HEAD silently. When the base is not the default, record it: `git -C <project>-worktrees/<name> config branch.<name>.flowBase <base>` (request branches inherit it).

Route must be `merge and push` and `handoff` not `required` (else stop naming the section). Run `## worktree setup`, `mkdir -p <changeRoot>` (`<changeRoot>` = `<project>-worktrees/<name>/.flow/sdd/<name>/`), and read `## lint`, `## test`, `## visual verification`, `## run` once.

**Resume:** mark `flow.plan` and record the request as above, reuse/recreate session worktree from remote branch else `origin/<base>`, continue numbering, and dispatch open requests (`GET /api/v1/records/<project>/<change>/requests` with no `outcome`) to fresh executors.

## One request

Record every operator ask immediately before any dispatch (`<n>` = highest + 1; one per list item — `dispatch-tracker` denies code dispatches without an open `Request: <n>`):
```bash
flow record request begin -change <name> -n <n> -title '<one line>'
```
Take recommended options unasked (**Auto-resolution**, `core.md`).

1. **Look** (under `flow.plan -request <n>`): analysis is delegated by default.
   - **Analysis** = reading code/docs/logs/stores, investigating a failure, answering a how/why/what-does-X-do question, analysing a self-review finding or a Jira/context lookup, scoping a request, researching options. Dispatch `explorer` (`core.md` **Dispatch envelope**; `Role: explorer`, `Key: explore-<k>` with `<k>` = highest + 1 in the session, `Request: <n>`, `subagent_type: Explore`, read-only, `model:` on an allowed `flow policy get` pair): one question per dispatch, up to 3 in parallel for independent questions. The brief carries the question, the worktree/paths, what to return (findings with `file:line`, a recommendation, unknowns) and the baseline pointer. The coordinator keeps only the conclusion.
   - **Inline** (no dispatch) only when the target is known and trivial: one file or one command, or a live-state check (`flow state`, `git status`, one grep).
   - Non-code asks that end `answered` (questions, analysis, proposals) run their analysis in an explorer dispatch too; the coordinator relays its findings and recommendation.
   - Explorer output feeds the rules below. Big requests (restructuring, several modules, new schema): ask **Run it here** vs **File a Jira task** (if Jira, file it and end `answered`). Non-code asks end `answered` at step 8.
2. **Brainstorm** (rare — new table/endpoint/layout or materially different readings): record `-brainstorm-reason '<why>'` and ask via **AskUserQuestion**.
3. **Execute:** code requests always run in a fresh `operator-asked` subagent (never coordinator). Create `<wt-n>` = `<project>-worktrees/<name>-r<n>` (`git -C <project> fetch origin && git -C <project> worktree add <wt-n> -b <name>-r<n> origin/<base>`; `<base>` is the session's base in every repo, never that repo's default). In-flight count is `git worktree list` entries on `refs/heads/<name>-r*`; dispatch while <3 and paths don't overlap an in-flight brief, else queue in number order.
   Dispatch using `core.md`'s **Dispatch envelope**:
   - `Role: operator-asked`, `Key: operator-<k>`, `Request: <n>`, baseline pointer
   - Give worktree `<wt-n>`, branch `<name>-r<n>`, the ask, step-1 findings, paths, and tell it to run steps 3a–7 of this file (stopping after step 4 with `ready: request-<n> <sha>` and waiting for `"fix: <findings>"` or `"land: run steps 5–7"`).
   - Multi-repo requests use that repo's worktree, land via that repo's merge-and-push route (not `flow interactive land`), and close with `flow record request end -C <that-wt> …`.
   - Executor setup: `## worktree setup`, `flow-guard prepare-workspace --create <wt-n>` (export vars).
   - **3a. Implement** (`flow.implement -request <n>`): rebase onto `origin/<base>`, failing test first and intermediate tests deleted (`skills/flow/lasting-tests.md`, which also says when to start a stack), comments per `skills/flow/comments.md`, one local commit on `<name>-r<n>` (module scope, no trailer/Task-Id). Report `Red: <test> — <failure>` (or `none — <why>`). Prove red once per request (not per attempt); while iterating run only the one targeted test and keep the build warm (dev server, `gradle --continuous`, watch mode) instead of a cold rebuild per attempt; the full lint/test/visual lists run once, at step 4.
4. **Verify** (`flow.verify -request <n>`, `end` always takes `-outcome completed|failed`, must show in flowd before `ready:`): `flow-guard run-verify-list <wt-n> lint <change>`, `## test`, and on `ui paths` diff `flow-guard run-verify-list <wt-n> visual <change>` (`skills/flow/visual-verify.md`); when the project declares `## graph check` (else skip), capture `changed=$(git -C <wt-n> -c core.quotePath=false diff --name-only origin/<base>..HEAD)` (a failed diff fails the step; no bare pipe) and run `printf '%s\n' "$changed" | flow-guard check-graph-trigger <wt-n>`: exit 0 → create the graph repo's `<name>-r<n>` worktree and dispatch one fresh `graph-checker` per `skills/flow/graph-check.md` with the app running; exit 1 or exit 2 `GRAPH-TRIGGER-NOT-CONFIGURED` → skip; any other exit 2 → blocking. Require `flow-guard check-tmp-log` exit 0 in every touched worktree. Fix failures and re-run; never land red. Return `ready: request-<n> <sha>` + `Red:` lines (on a `ui paths` diff, also the checklist item lines; on a graph check, its `links added:` / `links changed:` / `newly failing:` lines).
   - **4b. Review** (coordinator, as `skills/flow/review-panel.md`, except `review-decide` picks `primary` alone or skips, executor fixes, and the small-diff rule below). `review-decide` skips a trivial diff (one file, ≤3 changed lines) without asking; a deletion/rename/binary/mode-only/omitted file or a lint/CI/migration/auth/deploy path is never trivial.
     `<round>` is `flow record next-round -change <name>`, read once per review (re-read after a fix round) and used for `review-decide`, the key `panel-<round>-<id>` and the skip pass:
     ```bash
     flow-guard review-diff <wt-n>/.flow/sdd/final-review.diff <wt-n>:<merge-base>
     flow-guard review-decide <abs-worktree> <round> <abs-worktree>/.flow/sdd/pair-judge/operator-<k>.md <wt-n>/.flow/sdd/final-review.diff
     ```
     Dispatch the printed `primary` slot (or `flow record pass -change <name> -round <round> -note 'request <n>: review skipped — <reason>'`). Record findings (`flow record finding -change <name> -from <abs-worktree>/.flow/sdd/findings-<round>.jsonl`, `review-panel.md` step 3), (the request-end gate refuses while a panel report declares more findings than the store holds for its round and slot), then send them to the executor (`"fix: <findings>"`), which fixes, re-runs step 4, and returns `ready:`; re-run raisers on `panel-rerun` until Critical/Important clean (reviewer failing twice → record pass `not run`). **Small-diff rule** (exception to `review-panel.md`): a small diff (one module in one repo, ≤80 changed lines, none of the never-trivial files or paths above) gets one fix round and no re-run unless a finding was Critical; a finding the round leaves open is still fixed by the executor before landing — never land with an open Critical/Important. When clean, pass the single-holder **landing grant** in number order (`SendMessage`: `"land: run steps 5–7"`, `Key: operator-<k>`).
5. **Land** (executor under grant): delete/commit task-only captures, resolve rebase conflicts per `skills/flow/land.md` + re-run step 4 (second push rejection → ⛔ blocked):
   ```bash
   flow interactive land -change <name> -C <wt-n> -n <n>
   ```
   Prints `commit: <sha>` and `base: <sha>`.
6. **Reinstall** (executor under grant): `git -C <project> pull --ff-only` when main checkout is on `<base>` and clean (no `flow-guard` between pull and reinstall), then project reinstall commands. Skipped pull → ⛔ blocked if step 7 applies.
7. **UI check** (executor under grant, when `flow-guard check-visual-trigger <wt-n>` matches `git diff --name-only <base>..HEAD`): begin `flow.verify -request <n>`, reload live page, then screenshot into `<changeRoot>` (it must postdate that begin), verify against ask (and real data if defaults changed), end `completed -screenshot <path>` or `failed -reason '<defect>'` (then fix + steps 4–7). Return `status: DONE | BLOCKED`, `commit:`, `base:`, `Red:`, and any open notes. Multi-repo: before returning, the executor itself re-runs `flow-guard run-verify-list <that-wt> lint <change>` on the landed commit and, when step 7 applies, takes the screenshot in its own worktree, so step 8's `flow record request end -C <that-wt>` passes first time; the coordinator never re-stamps.
8. **End** (coordinator, immediately on landing report before granting/dispatching anything else): require `Red:` lines when tests changed; for self-review finding requests run `flow self-review finding-implement <id> -commit <sha>` first:
   ```bash
   flow record request end -change <name> -n <n> -outcome landed -commit <sha> -base <base-sha>   # or answered | dropped -reason '<why>'
   ```
   On refusal, send refusal text to executor and re-run. Pass grant, dispatch queue head, remove worktree (`flow-guard workspace-remove <project> <name>-r<n>`), report briefly.

## Explicit stop

Finish in-flight requests, drop queued ones, remove `<name>-r<n>` worktrees via `flow-guard workspace-remove`, run **Self-review pass** (`skills/flow/land.md`, bracketed by `flow.self-review`), then bracket `flow.cleanup`:
```bash
flow interactive close -C <project> <name>
```
Set Jira description to `## Session summary` (one line per request) and move to Done.
