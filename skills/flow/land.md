# Land, self-review and cleanup

Loaded by `skills/flow/SKILL.md` on a **bare** invocation at `IN_PROGRESS` — no argument, or the
change's name alone (**Change name resolution (all `/flow*` commands)**,
`skills/flow-contracts/core.md`) — and by **Write `IN_PROGRESS`** (`skills/flow/verify.md`), which
continues here in the same invocation when no open question is left.

`flow-guard integrate-change` runs every mechanical step, its header canonical for each
subcommand's steps, verdict lines and exit contract; this file carries only what the parent
decides. Every call takes the run's `--harness` and `--session-token` when given (both inferred
otherwise), is made with the parent's own shell outside every worktree in the set, relays the
guards' lines and ends on one line: `NEXT:` (exit 0) or `STOP: <kind>` (exit 1); exit 2 is usage or
an unreadable state record, reported and stopped on. A stop closes the open stage mark `stopped`;
the call that stopped is re-run once the stop is handled. **Every git step can fail, and none may
fail silently.**

## Deciding which run this is

bare `/flow` is a **two-run** command: whether the change's branch has reached its base decides,
never a recorded field. **Task-only captures are deleted** (`skills/flow/visual-verify.md`) and
committed on the change branch first. Then:

```bash
flow-guard integrate-change prepare <main-checkout> <name>
```

`prepare` resolves the worktree set (the record's `worktrees` keys, else the worktrees on
`spectre/<name>`; never a guessed path), checks each main checkout, decides run 1 or run 2 per
worktree, and on run 1 runs the unfinished-work gate, syncs a moved base and prints the route. Its
`NEXT:` naming `cleanup` — every worktree merged — goes to **Run 2**.

- **`STOP: main-checkout`** — a main checkout holds staged or dirty work, or is off its default
  branch: report every repository's lines together and stop at `IN_PROGRESS`; the operator cleans
  it and re-runs. A `DRIFT-SWITCHED:` line is relayed and asks nothing.
- **`STOP: preflight`, `STOP: base`, `STOP: base-moved`** — report the lines and
  the guard's hand-verification procedure (**Hand-verifying a guard verdict**,
  `skills/flow-contracts/core.md`) and ask the operator; an empty resolved set is never a vacuous
  pass.
- **`STOP: no-verdict`** — the unfinished-work gate could not read the plan or the findings (an
  ambiguous or unreachable canonical plan, an unreadable store); its line names the cause. Report it
  and ask the operator; it is never read as clear.
- **`STOP: base-mismatch`** — report it and ask. The answer that moves worktree `<wt>` onto base
  `<b>` is `git -C <wt> config branch.spectre/<name>.flowBase <b>`, `git -C <wt> rebase --onto
  origin/<b> <its recorded merge base>`, `flow state add-worktree -C <canonical-worktree> <name> <wt>
  $(git -C <wt> merge-base HEAD origin/<b>)`, then `prepare` again. A recorded base gone from origin
  is re-pointed the same way.
- **`STOP: no-remote`** — say exactly *"this repository has no remote, so there is nothing to push
  to or merge into"*, and offer to leave the change at `IN_PROGRESS`; nothing was pushed.
- **`STOP: unfinished-work`** — load `skills/flow/verify.md` and follow **Finish it — never a
  prompt**, then re-run `prepare`.
- **`STOP: sync-conflict`** — **Conflict** below, then re-run `prepare`. **`STOP: sync`** and
  **`STOP: rebase-lint`** (the rebased tree's `## lint` list failed or rewrote tracked files) are
  reported, the change left at `IN_PROGRESS`.

**The route.** `ROUTE: <route>` is the project's `## default landing route`: take it unasked and say
so in the handoff (`Route: <route> — from this project's configured default, not asked`). Only
`ROUTE: ask` asks, once per run, reporting first any PR the branch already has (open or
closed-unmerged); the answer is never remembered between runs:

> **How should this branch land?**
> - **Open a pull request** *(default, recommended)*
> - **Merge and push**
> - **Handle it manually**

## Run 1 — commit and land

**Load `skills/flow-contracts/workspace.md`** before writing the subjects.

```bash
flow-guard integrate-change commit <main-checkout> <name> <worktree>="<type>(<module>): <what the implementation does>"...
flow-guard integrate-change land <main-checkout> <name> [--route "<route>"]
```

`commit` folds every commit since the merge base into one implementation commit per worktree in
`## Merge order` (the `Task-Id:` trailers it squashed carried along), commits nothing under
`.superpowers/sdd/` or the change directory, and pushes each branch `--force-with-lease`. Each
subject is derived from the diffstat `prepare` printed under that `WORKTREE:` line, one per worktree
`NEXT:` names; a worktree with an empty reshaped diff takes none. `land` runs the route per worktree
in merge order and writes `IN_PROGRESS`:

- **merge and push** — fast-forwards `<base>` under the repository's landing lock
  (`<project>/.git/flow-landing.lock`, the one `flow interactive land` takes), held across the branch
  push, any re-sync and the push, with one re-sync and retry on a rejection (`land.Landing`, the
  sequence `flow interactive land` runs); a HEAD no green `## lint` list stamped runs that list first.
- **pull request** — pushes the branch and opens (or updates the recorded) PR.
- **manual** — pushes the branch only; the handoff says plainly what is left.

Its stops:

- `STOP: reshape`, `commit-two`, `push`, `sync`, `rebase-lint`, `state` — report the lines; the
  change stays at `IN_PROGRESS`. `STOP: sync-conflict` on the re-sync — **Conflict**, then `land`
  again as the one retry. `STOP: landing-route` — ask the route question, re-run with `--route`.
- **`STOP: pr`** — no usable `gh`: print the forge's create-PR URL and ask whether it was opened;
  human confirmation stands in for an API probe. Re-run `land` adding `--pr-url <worktree>=<url>`
  or `--pr-url <worktree>=none`, every earlier `--pr-url` kept; on None `prUrl` stays null and the
  handoff says what to do next.

## Conflict

**Resolve it in place, automatically.** For every path `git status` lists as unmerged, read both
sides and write the file that keeps the upstream change *and* this change's intent, no marker left;
`git add` it; `git -C <worktree> rebase --continue` until the rebase finishes; then `flow-guard
sync-onto-base --resume <worktree> <base> <sha>`, `<sha>` from the `CONFLICT:` line. Never `rebase
--abort`, `--skip`, `-X ours`/`-X theirs`, or a resolution that drops one side wholesale.

- A modify/delete conflict on a file this change deleted and replaced: carry the upstream edit's
  intent into the replacement (or show it needs nothing), keep it deleted, name it in the handoff.
- **Stop and ask** only where no honest resolution exists — any other modify/delete, a binary file
  no `RECAPTURE:` line names, an upstream commit removing something this change depends on: leave
  the rebase as git left it, report the files and why, and hand off `rebase --continue` or `--abort`.
- **A `RECAPTURE: <path>` PNG** is recaptured, never merged: serve the change's synced app worktrees
  (`skills/flow/visual-verify.md`), run only the owning specs through `capture` with
  `--update-snapshots=all`, `git add` the PNGs, stop a stack you started, continue. A screen file
  whose hand resolution already cost a visual fix round is restored whole (`git checkout
  <pre-rebase sha> -- <path>`) and the base's one behaviour re-applied on it. A spec outside those
  failing on a screenshot later is a stale base baseline: re-baselined per **Stale snapshot
  baselines** (`skills/flow/verify.md`).
- **After a resolved rebase** run the project's whole `## lint` and `## test` lists once, after the
  last round; a failure stops before landing. Recapture any recorded baseline — a pre-rebase proof is
  void. The handoff names every conflicted file and what its resolution kept; a rebase that changed
  nothing is reported as such, not omitted. On every stop-and-ask, an aside `sync-onto-base` still
  holds set aside is named in the handoff with `git stash list` as the recovery path.

No other verification gate runs before landing: a clean rebase runs only the `## lint` list.

## Run the self-review pass

After `land`, in the canonical worktree, on every route and before cleanup: write `flow self-review
bundle -C <canonical-worktree> -change <name>` to `<sr-dir>/bundle.md` (never printed or committed)
and run steps 2–4 of `skills/flow-self-review/SKILL.md` over it — read-only, filing at most three
findings, fixing nothing. The run's final report names the findings filed. A completed
`flow.self-review` stage skips the pass on a re-run. Then:

```bash
flow stage end -command '/flow' -stage flow.self-review -outcome completed <name>
```

A product defect the pass met ends it `-outcome stopped` at the end of its step 2 and the run goes
straight into the fix run that defect names (`skills/flow-self-review/SKILL.md`, step 2) and continues as
`/flow <name> <the defect, one line>` would, writing in the change directory still on disk; before the
later pass whose `completed` end follows, `flow stage begin -C <main-checkout> -command '/flow'
-stage flow.self-review <name>` with the run's harness and token.

**Merge and push** continues into **Run 2**; **pull request** and **manual** stop here and print:

````
## Branch integrated — waiting on the merge | merged and waiting on run 2

**Change:** <name>
**Route:** pull request | merged and pushed | manual
**PR:** <prUrl> | none — merged directly | none — you are handling it

<what the operator must do before the next run>

Next:
/clear
```
/flow <name>
```
````

*merged and waiting on run 2* is merge and push only; where the route is uncertain (a resumed run),
test whether the branch reached the base: proven merged is that heading, anything else *waiting on
the merge*.

## Run 2 — cleanup

```bash
flow-guard integrate-change cleanup <main-checkout> <name>
```

Run it with a Bash `timeout: 600000` — a refresh that moved `<agents repo>/stats/` restarts flowd
inside it, and a kill partway leaves it down. Run 2 commits and pushes nothing.

- **`STOP: self-review-report`** — run the pass above (begin `flow.self-review` again when it was
  ended `stopped`), end it `completed`, re-run.
- **`STOP: change-save`** — a missing `tasks.md` or `self-review-context.md`, each named: restore it
  and re-run; nothing was removed.
- **`STOP: worktree-cleanup`** — a `REFUSED:` line: every worktree is left alone; report each line.
  `REFUSED: … check 3` means the branch is not merged — this is run 1 again.
- **`STOP: state`** — report it; the change stays at `IN_PROGRESS`.

`WORKSPACE-*` failures are reported and never stop it. **Transition the issue to Done** on the
`JIRA: transition <KEY> to Done` line, after the state write (**Jira integration**, `skills/flow-contracts/core.md`).

```
## Finished

**Change:** <name>
**Worktrees:** removed | left alone — <reason>
**Remote branch:** deleted | already gone | not deleted — <reason>
**Main checkout:** fast-forwarded | already current | <the REFRESH-REFUSED line>
**Jira:** <KEY> → Done | none linked | ⚠ Jira: skipped — <reason>
```

`REMOTE-*` lines are **Remote branch:**; a `REFRESH-REFUSED` or `FLOWD-RESTART-FAILED` line goes in
verbatim, the latter with its `make` command for the operator. A completed run 2 is terminal and
names no next command.

**Every post-landing item is finished before the handoff prints — a "Not done" line is never the way
out.** The parent records the self-review `fixed` rows for every fix commit
that landed on the base (each sha read from `git log` by its subject; `flow self-review findings
-change <name>` must list them), copies each vendored or sibling-repository file the change's finding
names — in a worktree of that repository, pushed to its `main` — and makes every Jira transition. A
stop in the middle (a daemon holding a worktree, a hook refusing the main checkout) is a blocker to
clear, never a reason to print `Not done` and end the turn. **The Finished handoff and the final
report carry no open item** — nothing still open, unverified, untraced or left as the operator's
call: each is fixed, disproved with its evidence, or filed by the self-review pass.
