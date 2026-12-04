---
name: flow-interactive
description: Conversational /flow session — one invocation is one change, one Jira issue and one session worktree, and a stream of requests the main session coordinates. Each request is looked at live by the coordinator, then one pair-judged operator-asked subagent — up to three at once, each in its request's own worktree — implements it test-first and verifies it, the coordinator reviews it with the panel the decider picks (primary plus at most one reviewer, or none), and it lands it by merge and push, reinstalls and, when it touches ui paths, checks the live page; an explicit stop runs one self-review pass, cleanup and FINISHED. Every request is recorded in flowd; no spectre artifacts. Use for /flow-interactive.
allowed-tools: Bash(flow:*)
license: MIT
---

One `/flow-interactive` invocation is one **session**: one store change, one Jira issue, one session
worktree, and **requests** (`flow record request`), each shipped to base from its own worktree with
stage marks carrying `-request <n>`. Main session is the **coordinator**; code requests are executed
by fresh `operator-asked` subagents (up to 3 at once) and reviewed before landing. No spectre
artifacts.

Load `skills/flow-contracts/core.md` first. No flags: argument is empty, a first request, a Jira
key, or an open session's name. Base is the operator-named branch (`git -C <project> config
branch.<branch>.flowBase <base>`), else `origin/HEAD` (`flow-guard resolve-base-branch <worktree>`).
Push only to `<name>`, `<name>:<base>`, `<name>-r<n>:<base>`.

## Session start

Call `flow state list` (open changes only). A key/name matching one resumes it (**Resume**); else
`flow state get <key>` finding a FINISHED one ends in one line.

- **Jira**: key in args, else latest In Progress `Interactive session` issue, else new
  `Interactive session <YYYY-MM-DD>` moved to In Progress, created without a description (the stop
  step writes it) (unless args say "no jira"; failures never block: `⚠ Jira: skipped — <reason>`).
- **Name**: `<lowercased-key>-<slug>` (or `interactive-<YYYYMMDD-HHMM>` UTC).

```bash
flow stage mark -command '/flow-interactive' -stages flow.plan <name>
flow-guard project-get <project> "default landing route" --enum "pull request" "merge and push" manual
flow-guard project-get <project> handoff --enum required none
git -C <project> fetch origin
git -C <project> worktree add <project>-worktrees/<name> -b <name> origin/<base>
git -C <project>-worktrees/<name> push -u origin <name>
```

Route must be `merge and push` and `handoff` must not be `required` (else stop naming the section).
Run `## worktree setup` once, `mkdir -p <changeRoot>` (`<project>-worktrees/<name>/.superpowers/sdd/<name>/`),
and read `## lint`, `## test`, `## visual verification`, `## run` once.

## One request

| Step | Run by | Next |
|---|---|---|
| Record | coordinator | 1 |
| 1. Look | coordinator | big → ask here vs Jira; brainstorm → 2; code → 3; else 8 `answered` |
| 2. Brainstorm (rare) | coordinator | 3 |
| 3. Execute | coordinator: worktree, brief, `pair-judge`, dispatch | 3a |
| 3a. Implement | executor | 4 |
| 4. Verify | executor | `ready:`, then 4b |
| 4b. Review | coordinator: `review-decide`, reviewer(s) | finding → executor fix, then 4; clean/skip → landing grant, then 5 |
| 5. Land | executor (under grant) | 6 |
| 6. Reinstall | executor (under grant) | `check-visual-trigger` matches → 7; else report |
| 7. UI check | executor (under grant) | defect → fix commit, then 4; pass → report |
| 8. End | coordinator | remove worktree, pass grant, dispatch queue head |

Record every operator ask immediately, before any dispatch for it (`<n>` = highest + 1; one per
pasted list item): its dispatches, landing and outcome read under the request, so `dispatch-tracker`
denies an implementer, operator-asked or general dispatch whose prompt names no open request
(`Request: <n>` line or `<name>-r<n>` worktree; Explore, panel and self-review dispatches exempt):

```bash
flow record request begin -change <name> -n <n> -title '<one line>'
```

Open requests come from `GET /api/v1/records/<project>/<change>/requests` (no `outcome`). Take
recommended options unasked (**Auto-resolution**, `skills/flow-contracts/core.md`).

**1. Look.** Check live state (rows, page, log) then code under `flow.plan -request <n>`. Big
requests (restructuring, several modules, new stage/schema): ask **Run it here** vs **File a Jira
task** (neither recommended); if Jira, file it and end `answered` with the key.

**2. Brainstorm** only for a new table/endpoint/layout or materially different readings: record
`-brainstorm-reason '<why>'` inside `flow.plan -request <n>` and ask via **AskUserQuestion**.

**3. Execute.** Code requests run in a fresh `operator-asked` subagent, never the coordinator.
Create `<wt-n>` = `<project>-worktrees/<name>-r<n>` on `<name>-r<n>` (exit 1 → ⛔ blocked):

```bash
git -C <project> fetch origin
git -C <project> worktree add <project>-worktrees/<name>-r<n> -b <name>-r<n> origin/<base>
```

Executor runs `## worktree setup`, `flow-guard prepare-workspace <wt-n>`, the project's `create` row (**Workspace isolation**, `skills/flow-contracts/core.md`), and `mkdir -p <wt-n>/.superpowers/sdd/<name>/`. In-flight count is
`git worktree list` entries on `refs/heads/<name>-r*`; dispatch in background while <3 and paths do
not overlap an in-flight brief, else queue in number order. Write brief to
`<abs-worktree>/.superpowers/sdd/pair-judge/operator-<k>.md`, pick pair via
`flow-guard pair-judge operator-asked <file>`, and dispatch:

```text
Role: operator-asked
Key: operator-<k>
<baseline pointer>
Change: <name>
Request: <n>
Worktree: <wt-n>
Branch: <name>-r<n>
Ask: <ask>
Look-Findings: <step 1 findings>
Paths: <paths to touch>
Instructions: skills/flow-interactive/SKILL.md (steps 3a–7; stop after step 4 and wait for "fix: <findings>" or "land: run steps 5–7")
```

Executor output (at step 4, return `ready:`; after steps 5–7, return `status: DONE | BLOCKED`):

```text
ready: request-<n> <40-hex sha>             # step 4 only
status: DONE | BLOCKED                      # after steps 5–7 or on block
commit: request-<n> <40-hex sha>            # landed commit
base: <40-hex sha>                          # merge base
Red: <test> — <failure> | none — <why>      # one line per added/changed test
findings: <open findings, or none>
decisions: <decisions taken, or none>
not-done: <remaining work, or none>
```

**Landing grant.** Steps 5–7 run under a single-holder grant (granted in number order via
SendMessage: `"land: run steps 5–7 of skills/flow-interactive/SKILL.md"` with `Key: operator-<k>`).

**3a. Implement.** Rebase onto `origin/<base>`; failing test first; one commit on `<name>-r<n>`
(module scope, no trailer, no `Task-Id:`, local only). Report `Red: <test> — <failure>` (or
`Red: none — <why>`). Fixes follow the fix ledger (`skills/flow/verify.md`). Bracket with
`flow stage begin|end -command '/flow-interactive' -stage flow.implement -request <n> <name>`.

**4. Verify.** `flow-guard run-verify-list <wt-n> lint`, scoped `## test` commands plus smoke, and
on a `ui paths` diff `flow-guard run-verify-list <wt-n> visual` (`skills/flow/visual-verify.md`).
Fix failures and re-run; never land red. Bracket with `flow stage begin|end -command '/flow-interactive'
-stage flow.verify -request <n> <name>`; `end` always takes `-outcome completed|failed`, and both
marks must show in flowd before `ready:` (the request cannot end without them).

**4b. Review.** As `skills/flow/review-panel.md`, except `review-decide` picks `primary` + ≤1 slot
or skips, no `mutation`, and the executor fixes. `<round>` = `flow record next-round -change <name>`;
`<merge-base>` = `git -C <wt-n> merge-base HEAD origin/<base>`:

```bash
d=<wt-n>/.superpowers/sdd; mkdir -p "$d"; rm -f "$d/late-fix.diff"; { echo "# worktree: <wt-n> — merge base <merge-base>"; git -C <wt-n> -c core.quotePath=false diff --irreversible-delete <merge-base> -- . <excludes>; } >"$d/final-review.diff" || echo "DIFF-FAILED: <wt-n>"
flow-guard review-decide <abs-worktree> <round> <abs-worktree>/.superpowers/sdd/pair-judge/operator-<k>.md <wt-n>/.superpowers/sdd/final-review.diff
flow record pass -change <name> -round <round> -note 'request <n>: review skipped — <reason>'
```

Dispatch each printed `panel-<round>-<id> <pair>` as `panel-reviewer` (or record skip). Findings go
to the executor (`"fix: <findings>"`), which fixes, re-runs step 4, and reports `ready:`;
Critical/Important re-runs raisers on `panel-rerun` until clean. Reviewer failing twice:
`flow record pass … -note 'request <n>: <id> not run — <reason>'`.

**5. Land.** Delete and commit task-only captures first. On rebase conflict, resolve per **Conflict**
(`skills/flow/land.md`), re-run step 4, repeat (second push rejection → ⛔ blocked):

```bash
flow interactive land -change <name> -C <wt-n> -n <n>
```

Exit 0 prints `commit: <sha>` and `base: <sha>`.

**6. Reinstall.** `git -C <project> pull --ff-only` when main checkout is on `<base>` and clean,
then the project's reinstall commands (no `flow-guard` between pull and reinstall). Skipped pull →
⛔ blocked where step 7 applies (except main checkout off an operator-named `<base>`: step 7 reads
stack started from `<wt-n>`).

**7. UI check** (when `flow-guard check-visual-trigger <wt-n>` matches `git diff --name-only <base>..HEAD`):
begin `flow.verify -request <n>`, open the live page, reload it,
screenshot into `<changeRoot>`, read against ask (and real live data if a view default changed),
stop any step-6 worktree stack (`## stop`, then `flow-guard stop-worktree-processes <wt-n>`), and
end `completed -screenshot <path>` or `failed -reason '<defect>'` (then fix + steps 4–7).

**8. End.** Require `Red:` lines when the diff adds or changes tests. For a
self-review finding request, run `flow self-review finding-implement <id> -commit <sha>` first.

```bash
flow record request end -change <name> -n <n> -outcome landed -commit <sha> -base <base-sha>
flow record request end -change <name> -n <n> -outcome answered
flow record request end -change <name> -n <n> -outcome dropped -reason '<why>'
```

End the request the moment its landing report arrives, before granting or dispatching anything else
(the next land moves the lint stamp past this commit); do not wait to be asked. On refusal, send
refusal text to executor and re-run. Pass grant, dispatch queue head, remove
worktree (`flow-guard workspace-remove <project> <name>-r<n>`), report briefly.

## Operator-asked subagents

Step-3 executors and ad-hoc operator-requested subagents use `Role: operator-asked`, key
`operator-<k>`, `description` starting `operator-<k>`, pair from `flow-guard pair-judge operator-asked`.
Every such prompt carries `Request: <n>` naming the open request it works for. A request may live in
another repository than the session's (one session coordinates work in several repos): its worktree
is that repo's own (`<repo>-worktrees/<branch>`), it lands by that repo's own route (merge and push
of that repo, not `flow interactive land`, which lands the session's project), and it closes with
`flow record request end -C <that repo's worktree> -change <name> -n <n> -outcome landed -commit <sha> -base <base-sha>`:
`-C` names the repo, whose checkout the end checks the commit in, while the request's row stays
under the session's change.
`dispatch-tracker` records `Agent` dispatches automatically; for manual recording:

```bash
flow record dispatch begin -change <name> -role implementer -policy-role operator-asked -model <model> -effort <level> -key operator-<k> -request <n> -session-token <token>
flow record dispatch end -change <name> -key operator-<k> -session-token <token> -outcome <outcome> -agent-id <id> [-commit <sha>]
```

## Explicit stop

On an explicit stop: finish in-flight requests, drop queued ones, remove `<name>-r<n>` worktrees
with `flow-guard workspace-remove`, run **Run the self-review pass** (`skills/flow/land.md`)
bracketed by `flow stage begin|end -command '/flow-interactive' -stage flow.self-review <name>`,
then bracket cleanup by `flow stage begin|end -command '/flow-interactive' -stage flow.cleanup <name>`
(clean tree + `<name>` merged into `origin/<base>`):

```bash
flow change save -C <worktree> <name>
flow-guard stop-worktree-processes <project>-worktrees/<name>
git -C <project> worktree remove <project>-worktrees/<name>
git -C <project> branch -D <name>
git -C <project> push origin --delete <name>
flow state get <name> | jq '.state="FINISHED" | .updatedBy="/flow-interactive close" | del(.synthetic)' | flow state set <name>
```

Set the Jira description to `## Session summary` (one line per request) and move to Done. Confirm `flow state get <name>`
prints `"state":"FINISHED"`.

## Resume

Reuse session worktree (recreate from remote branch else `origin/<base>`, `mkdir -p <changeRoot>`),
mark `flow.plan`, continue numbering, and dispatch open requests to fresh executors (reusing or
recreating surviving `<name>-r<n>` worktrees with `## worktree setup`).
