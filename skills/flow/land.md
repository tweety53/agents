# Land, self-review and cleanup

Loaded by `skills/flow/SKILL.md` on a **bare** invocation at `IN_PROGRESS` (**Change name
resolution**, `skills/flow-contracts/core.md`) and by **Write `IN_PROGRESS`** (`skills/flow/verify.md`).

`flow-guard integrate-change` runs every mechanical step (its header is canonical). Every call takes
the run's `--harness` and `--session-token` when given, runs from the parent's shell outside every
worktree, and ends on `NEXT:` (exit 0) or `STOP: <kind>` (exit 1). **On a STOP read its lines, fix
the cause, re-run the same call once; where the fix is not yours (a dirty main checkout, a base
mismatch, no remote, a missing `gh`) report the lines and ask the operator.** Exit 2 is reported and
stopped on.

## Deciding which run this is

Whether the branch has reached its base decides, never a recorded field. Delete the task-only
captures (`skills/flow/visual-verify.md`) and commit that on the change branch first, then:

```bash
flow-guard integrate-change prepare <main-checkout> <name>
```

Its `NEXT:` naming `cleanup` goes to **Run 2**. Kind-specific handling: `unfinished-work` — follow
**Finish it — never a prompt** (`skills/flow/verify.md`), re-run `prepare`; `sync-conflict` —
**Conflict**, re-run `prepare`; `base-mismatch` — the answer moving worktree `<wt>` onto base `<b>`
is `git -C <wt> config branch.spectre/<name>.flowBase <b>`, `git -C <wt> rebase --onto origin/<b>
<its recorded merge base>`, `flow state add-worktree -C <canonical-worktree> <name> <wt> $(git -C
<wt> merge-base HEAD origin/<b>)`, then `prepare` again; `no-remote` — say *"this repository has no
remote, so there is nothing to push to or merge into"*; `preflight`/`base` — add the
hand-verification procedure (**Hand-verifying a guard verdict**, `skills/flow-contracts/core.md`).

**The route.** `ROUTE: <route>` is the project's `## default landing route`: take it unasked and say
so in the handoff (`Route: <route> — from this project's configured default, not asked`). Only
`ROUTE: ask` asks, once per run, reporting first any PR the branch already has:

> **How should this branch land?**
> - **Open a pull request** *(default, recommended)*
> - **Merge and push**
> - **Handle it manually**

## Run 1 — commit and land

Load `skills/flow-contracts/workspace.md` before writing the subjects.

```bash
flow-guard integrate-change commit <main-checkout> <name> <worktree>="<type>(<module>): <what the implementation does>"...
flow-guard integrate-change land <main-checkout> <name> [--route "<route>"]
```

One subject per worktree `NEXT:` names, derived from the diffstat `prepare` printed under its
`WORKTREE:` line. `sync-conflict` — **Conflict**, then `land` once more; `landing-route` — ask the
route, re-run with `--route`; `pr` — no usable `gh`: print the forge's create-PR URL, ask whether it
was opened, re-run `land` adding `--pr-url <worktree>=<url>` or `<worktree>=none`, earlier
`--pr-url` kept.

## Conflict

**Resolve it in place.** For every unmerged path read both sides, write the file that keeps the
upstream change *and* this change's intent, no marker left; `git add` it; `git -C <worktree> rebase
--continue` until done. Never `rebase --abort`, `--skip`, `-X ours`/`-X theirs`, or a resolution
dropping one side wholesale.

- A modify/delete conflict on a file this change deleted and replaced: carry the upstream edit's
  intent into the replacement (or show it needs none), keep it deleted, name it in the handoff.
- **Stop and ask** only where no honest resolution exists — any other modify/delete, a binary other
  than a visual baseline, an upstream commit removing something this change needs: leave the rebase
  as git left it, report the files and why, hand off `rebase --continue` or `--abort`.
- **A conflicted visual-baseline PNG** is recaptured, never merged: serve the synced app worktrees
  (`skills/flow/visual-verify.md`), run the owning specs through `capture` with
  `--update-snapshots=all`, `git add` the PNGs, stop a stack you started, continue. A screen file
  whose hand resolution already cost a visual fix round is restored whole (`git checkout
  <pre-rebase sha> -- <path>`) and the base's behaviour re-applied. A spec outside those failing on
  a screenshot later is a stale base baseline (**Stale snapshot baselines**, `skills/flow/verify.md`).
- **After a resolved rebase** run the whole `## lint` and `## test` lists once; a failure stops
  before landing. Recapture any recorded baseline. The handoff names every conflicted file and what
  its resolution kept.

## Run the self-review pass

After `land`, in the canonical worktree, on every route, before cleanup: write `flow self-review
bundle -C <canonical-worktree> -change <name>` to `<sr-dir>/bundle.md` and run steps 2–4 of
`skills/flow-self-review/SKILL.md` over it. The final report names the findings filed. A completed
`flow.self-review` stage skips the pass on a re-run.

```bash
flow stage end -command '/flow' -stage flow.self-review -outcome completed <name>
```

A product defect the pass met ends it `-outcome stopped` at its step 2 and the run goes into the fix
run that defect names, as `/flow <name> <the defect, one line>` would; before the later pass, `flow
stage begin -C <main-checkout> -command '/flow' -stage flow.self-review <name>`.

**Merge and push** continues into **Run 2**; **pull request** and **manual** stop and print:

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

*merged and waiting on run 2* is merge and push only; on a resumed run test whether the branch
reached the base: proven merged prints that heading, anything else *waiting on the merge*.

## Run 2 — cleanup

```bash
flow-guard integrate-change cleanup <main-checkout> <name>
```

Run it with a Bash `timeout: 600000` (it can restart flowd). `self-review-report` — run the pass
above (begin `flow.self-review` again if ended `stopped`), end it `completed`, re-run;
`change-save` — restore the named file, re-run; `worktree-cleanup` `REFUSED: … check 3` is run 1 again.

Transition the issue to Done on the `JIRA: transition <KEY> to Done` line, after the state write
(**Jira integration**, `skills/flow-contracts/core.md`).

```
## Finished

**Change:** <name>
**Worktrees:** removed | left alone — <reason>
**Remote branch:** deleted | already gone | not deleted — <reason>
**Main checkout:** fast-forwarded | already current | <the REFRESH-REFUSED line>
**Jira:** <KEY> → Done | none linked | ⚠ Jira: skipped — <reason>
```

`REMOTE-*` lines are **Remote branch:**; a `REFRESH-REFUSED` or `FLOWD-RESTART-FAILED` line goes in
verbatim, the latter with its `make` command. A completed run 2 names no next command.

**Every post-landing item is finished before the handoff prints:** the parent records the
self-review `fixed` rows for each fix commit on the base (`flow self-review findings -change
<name>` must list them), copies each vendored or sibling-repository file a finding names, and makes
every Jira transition. The handoff and final report carry no open item.
